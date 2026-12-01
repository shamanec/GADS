/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

// Package tunnel connects the provider to the hub. The provider dials the hub - never
// the other way around - and serves its HTTP API over the connections the hub then
// opens through that tunnel. A provider can therefore sit behind NAT or a firewall
// with no inbound ports open, as long as it can reach the hub.
package tunnel

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gobwas/ws"
	"github.com/hashicorp/yamux"

	"GADS/common/constants"
	commontunnel "GADS/common/tunnel"
)

const (
	// dialTimeout bounds connecting and completing the WebSocket handshake with the hub
	dialTimeout = 15 * time.Second
	// The wait between reconnect attempts starts at minReconnectDelay and doubles
	// after every failed attempt up to maxReconnectDelay
	minReconnectDelay = 1 * time.Second
	maxReconnectDelay = 30 * time.Second
	// stableTunnelDuration is how long a tunnel has to stay up for the next reconnect
	// to start from minReconnectDelay again. Without it a tunnel that connects but is
	// dropped right away (wrong secret after a rotation, a misbehaving proxy) would be
	// retried in a tight loop.
	stableTunnelDuration = time.Minute
)

// Logger is what the tunnel client reports connection state through.
type Logger interface {
	LogInfof(eventName string, format string, args ...any)
	LogWarnf(eventName string, format string, args ...any)
}

// Client keeps the tunnels of one provider to the hub open.
type Client struct {
	hubAddress string
	nickname   string
	secret     string
	// Serves the provider HTTP API on connections the hub opens through a tunnel
	handler http.Handler
	logger  Logger
}

func NewClient(hubAddress, nickname, secret string, handler http.Handler, logger Logger) *Client {
	return &Client{
		hubAddress: strings.TrimSuffix(hubAddress, "/"),
		nickname:   nickname,
		secret:     secret,
		handler:    handler,
		logger:     logger,
	}
}

// Run opens one tunnel per class and keeps each of them connected until ctx is
// cancelled, reconnecting whenever one drops. It blocks until then.
func (c *Client) Run(ctx context.Context) {
	done := make(chan struct{})
	for _, class := range commontunnel.Classes {
		go func() {
			c.keepConnected(ctx, class)
			done <- struct{}{}
		}()
	}
	for range commontunnel.Classes {
		<-done
	}
}

// keepConnected runs one tunnel, reconnecting with a growing delay after each failure.
func (c *Client) keepConnected(ctx context.Context, class commontunnel.Class) {
	reconnectDelay := minReconnectDelay

	for ctx.Err() == nil {
		connectedAt := time.Now()
		err := c.serveTunnel(ctx, class)
		if ctx.Err() != nil {
			return
		}

		if time.Since(connectedAt) >= stableTunnelDuration {
			reconnectDelay = minReconnectDelay
		}
		// Spread reconnects out so providers that lost the hub at the same moment
		// (a hub restart) do not all come back in the same instant
		jitteredDelay := reconnectDelay/2 + rand.N(reconnectDelay/2+1)
		c.logger.LogWarnf("hub_tunnel", "The %s tunnel to the hub is down, reconnecting in %v - %s", class, jitteredDelay.Round(time.Millisecond), err)

		select {
		case <-ctx.Done():
			return
		case <-time.After(jitteredDelay):
		}
		reconnectDelay = min(reconnectDelay*2, maxReconnectDelay)
	}
}

// tunnelURL builds the hub tunnel endpoint URL for a class, following the scheme of
// the hub address: an https hub is dialed over wss, an http one over ws.
func tunnelURL(hubAddress string, class commontunnel.Class) (string, error) {
	hubURL, err := url.Parse(hubAddress)
	if err != nil {
		return "", fmt.Errorf("invalid hub address `%s` - %w", hubAddress, err)
	}

	switch hubURL.Scheme {
	case "https":
		hubURL.Scheme = "wss"
	case "http":
		hubURL.Scheme = "ws"
	default:
		return "", fmt.Errorf("hub address `%s` must start with http:// or https://", hubAddress)
	}

	hubURL.Path = strings.TrimSuffix(hubURL.Path, "/") + commontunnel.EndpointPath
	query := url.Values{}
	query.Set(commontunnel.ClassQueryParam, string(class))
	hubURL.RawQuery = query.Encode()
	return hubURL.String(), nil
}

// serveTunnel dials the hub, serves the provider API over the tunnel and returns
// when the tunnel is gone. The returned error says why.
func (c *Client) serveTunnel(ctx context.Context, class commontunnel.Class) error {
	endpoint, err := tunnelURL(c.hubAddress, class)
	if err != nil {
		return err
	}

	dialer := ws.Dialer{
		Header: ws.HandshakeHeaderHTTP(http.Header{
			"Authorization":                  []string{"Bearer " + c.secret},
			constants.ProviderNicknameHeader: []string{c.nickname},
		}),
	}
	// The dialer only enforces its own Timeout on the handshake when given a background
	// context, so the limit for connect plus handshake is put on the context instead.
	// It stops applying to the connection once Dial returns.
	dialCtx, cancelDial := context.WithTimeout(ctx, dialTimeout)
	conn, handshakeReader, _, err := dialer.Dial(dialCtx, endpoint)
	cancelDial()
	if err != nil {
		return fmt.Errorf("failed to connect to the hub - %w", err)
	}
	defer conn.Close()

	// The provider is the multiplexer server: the hub opens connections through the
	// tunnel and the provider accepts each one as if it were an incoming TCP connection
	tunnelConn := commontunnel.NewConn(conn, ws.StateClientSide, handshakeReader)
	session, err := yamux.Server(tunnelConn, commontunnel.YamuxConfig(class))
	if err != nil {
		return fmt.Errorf("failed to start the tunnel session - %w", err)
	}
	defer session.Close()

	// Stop serving when the provider shuts down
	stopWatching := context.AfterFunc(ctx, func() { session.Close() })
	defer stopWatching()

	c.logger.LogInfof("hub_tunnel", "The %s tunnel to the hub is connected", class)

	// The session is a net.Listener - the regular HTTP server handles every
	// connection the hub opens, WebSocket upgrades included
	server := &http.Server{Handler: c.handler}
	err = server.Serve(session)
	// Connections the hub opened are useless once the tunnel is gone
	server.Close()
	return fmt.Errorf("tunnel closed - %w", err)
}
