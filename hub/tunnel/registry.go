/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

// Package tunnel keeps track of the tunnels providers have opened to the hub and
// lets the hub open connections to a provider through them.
package tunnel

import (
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	commontunnel "GADS/common/tunnel"
)

// hostSuffix marks a host name as a provider tunnel address. The name never
// resolves through DNS - Registry.DialContext is the only thing that understands it.
const hostSuffix = ".gads-tunnel"

// tunnelKey identifies one tunnel of one provider
type tunnelKey struct {
	nickname string
	class    commontunnel.Class
}

// Registry holds the live tunnel sessions of all connected providers.
type Registry struct {
	mutex    sync.RWMutex
	sessions map[tunnelKey]*yamux.Session
	// When each provider's control tunnel was last lost, kept until it reconnects
	controlLostAt map[string]time.Time
}

// Providers is the registry of the running hub.
var Providers = NewRegistry()

func NewRegistry() *Registry {
	return &Registry{
		sessions:      make(map[tunnelKey]*yamux.Session),
		controlLostAt: make(map[string]time.Time),
	}
}

// ReconnectGracePeriod is how long a provider that lost its control tunnel is still
// treated as reachable. A provider reconnects within a second or two after a network
// blip; without the grace period every blip would mark all of its devices offline and
// throw away their running automation sessions, which survive on the provider.
const ReconnectGracePeriod = 5 * time.Second

// Reachable reports whether the hub can currently talk to the provider, or could a
// moment ago and should expect it back: its control tunnel is up, or was lost less
// than ReconnectGracePeriod ago. A provider that never connected is not reachable.
func (r *Registry) Reachable(nickname string) bool {
	r.mutex.RLock()
	defer r.mutex.RUnlock()

	session, ok := r.sessions[tunnelKey{nickname: nickname, class: commontunnel.ClassControl}]
	if ok && !session.IsClosed() {
		return true
	}
	lostAt, wasConnected := r.controlLostAt[nickname]
	return wasConnected && time.Since(lostAt) < ReconnectGracePeriod
}

// Register makes session the tunnel of the given class for the provider. A session
// already registered for it is closed - the provider reconnected, so the old one
// is either dead or about to be.
func (r *Registry) Register(nickname string, class commontunnel.Class, session *yamux.Session) {
	key := tunnelKey{nickname: nickname, class: class}

	r.mutex.Lock()
	previousSession := r.sessions[key]
	r.sessions[key] = session
	if class == commontunnel.ClassControl {
		delete(r.controlLostAt, nickname)
	}
	r.mutex.Unlock()

	if previousSession != nil {
		previousSession.Close()
	}
}

// Remove forgets the tunnel if session is still the registered one, and reports
// whether it was. A session that was already replaced by a newer one is left alone,
// so a late cleanup of the old connection cannot drop the provider's fresh tunnel.
func (r *Registry) Remove(nickname string, class commontunnel.Class, session *yamux.Session) bool {
	key := tunnelKey{nickname: nickname, class: class}

	r.mutex.Lock()
	defer r.mutex.Unlock()
	if r.sessions[key] != session {
		return false
	}
	delete(r.sessions, key)
	if class == commontunnel.ClassControl {
		r.controlLostAt[nickname] = time.Now()
	}
	return true
}

// Connected reports whether the provider currently has a control tunnel - the one
// everything except video depends on.
func (r *Registry) Connected(nickname string) bool {
	r.mutex.RLock()
	defer r.mutex.RUnlock()
	session, ok := r.sessions[tunnelKey{nickname: nickname, class: commontunnel.ClassControl}]
	return ok && !session.IsClosed()
}

// Dial opens a new connection to the provider through its tunnel of the given class.
func (r *Registry) Dial(nickname string, class commontunnel.Class) (net.Conn, error) {
	r.mutex.RLock()
	session, ok := r.sessions[tunnelKey{nickname: nickname, class: class}]
	r.mutex.RUnlock()
	if !ok {
		return nil, fmt.Errorf("provider `%s` is not connected to the hub (no %s tunnel)", nickname, class)
	}

	conn, err := session.Open()
	if err != nil {
		return nil, fmt.Errorf("failed to open a connection through the %s tunnel of provider `%s` - %w", class, nickname, err)
	}
	return conn, nil
}

// HostFor returns the host (with port) that addresses a provider's tunnel of the
// given class in a URL. The hub's HTTP clients are pointed at it and DialContext
// turns it back into a tunnel connection.
//
// The nickname is hex encoded because it is free text and a URL host is not. The
// class is part of the host on purpose: http.Transport pools idle connections per
// host, and connections of different tunnels must never be handed out for each other.
func HostFor(nickname string, class commontunnel.Class) string {
	return hex.EncodeToString([]byte(nickname)) + "." + string(class) + hostSuffix + ":80"
}

// parseHost reverses HostFor.
func parseHost(address string) (nickname string, class commontunnel.Class, err error) {
	host, _, splitErr := net.SplitHostPort(address)
	if splitErr != nil {
		host = address
	}

	encoded, isTunnelHost := strings.CutSuffix(host, hostSuffix)
	if !isTunnelHost {
		return "", "", fmt.Errorf("`%s` is not a provider tunnel address", address)
	}

	encodedNickname, className, hasClass := strings.Cut(encoded, ".")
	if !hasClass || !commontunnel.IsValidClass(commontunnel.Class(className)) {
		return "", "", fmt.Errorf("`%s` is not a valid provider tunnel address", address)
	}

	nicknameBytes, decodeErr := hex.DecodeString(encodedNickname)
	if decodeErr != nil {
		return "", "", fmt.Errorf("`%s` is not a valid provider tunnel address - %w", address, decodeErr)
	}
	return string(nicknameBytes), commontunnel.Class(className), nil
}

// DialContext opens a connection to the provider tunnel addressed by a HostFor
// address. It has the signature http.Transport.DialContext and ws.Dialer.NetDial
// expect. The hub only ever dials providers through here, so any other address is
// refused - nothing in the hub should be reaching a provider over the network.
func (r *Registry) DialContext(_ context.Context, _ string, address string) (net.Conn, error) {
	nickname, class, err := parseHost(address)
	if err != nil {
		return nil, err
	}
	return r.Dial(nickname, class)
}
