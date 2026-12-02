/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package router

import (
	"fmt"
	"log/slog"

	"github.com/gin-gonic/gin"
	"github.com/gobwas/ws"
	"github.com/hashicorp/yamux"

	"GADS/common/api"
	commontunnel "GADS/common/tunnel"
	"GADS/hub/auth"
	"GADS/hub/devices"
	"GADS/hub/tunnel"
)

// providerReachable reports whether the hub can talk to a provider through its tunnel.
// A variable so handlers that depend on it can be tested without a real tunnel.
var providerReachable = func(providerNickname string) bool {
	return tunnel.Providers.Reachable(providerNickname)
}

// providerControlHost returns the URL host that reaches the device's provider through
// its control tunnel - the address of every request to a device that is neither
// video nor a large transfer (see commontunnel.ClassForPath).
// The caller holds device.Mu.
func providerControlHost(device *devices.LocalHubDevice) string {
	return tunnel.HostFor(device.Device.Provider, commontunnel.ClassControl)
}

// ProviderTunnelHandler accepts a tunnel from a provider. The provider dials this
// endpoint as a WebSocket; the hub then multiplexes the connection and uses it for
// every request it makes to that provider. The handler returns when the tunnel closes.
func ProviderTunnelHandler(c *gin.Context) {
	nickname := auth.AuthenticatedProviderNickname(c)

	class := commontunnel.Class(c.Query(commontunnel.ClassQueryParam))
	if !commontunnel.IsValidClass(class) {
		api.BadRequest(c, fmt.Sprintf("Unknown tunnel class `%s`", class))
		return
	}

	// On failure the upgrader has already written the error response
	conn, handshakeReadWriter, _, err := ws.UpgradeHTTP(c.Request, c.Writer)
	if err != nil {
		slog.Warn(fmt.Sprintf("Failed to upgrade the %s tunnel connection of provider `%s` - %s", class, nickname, err))
		return
	}
	defer conn.Close()

	// The hub is the multiplexer client: it is the side that opens connections,
	// the provider accepts them and serves its HTTP API on each one
	tunnelConn := commontunnel.NewConn(conn, ws.StateServerSide, handshakeReadWriter.Reader)
	session, err := yamux.Client(tunnelConn, commontunnel.YamuxConfig(class))
	if err != nil {
		slog.Error(fmt.Sprintf("Failed to start the %s tunnel session of provider `%s` - %s", class, nickname, err))
		return
	}
	defer session.Close()

	tunnel.Providers.Register(nickname, class, session)
	// Idle pooled connections belong to the provider's previous tunnel and are dead -
	// drop them so the next request opens a fresh one instead of failing on a stale one
	proxyTransport.CloseIdleConnections()
	slog.Info(fmt.Sprintf("Provider `%s` connected its %s tunnel", nickname, class))

	<-session.CloseChan()

	if tunnel.Providers.Remove(nickname, class, session) {
		slog.Warn(fmt.Sprintf("Provider `%s` lost its %s tunnel", nickname, class))
	}
}
