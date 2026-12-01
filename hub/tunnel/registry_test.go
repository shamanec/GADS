/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package tunnel

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	commontunnel "GADS/common/tunnel"
)

// newSessionPair returns the hub end and the provider end of an in-memory tunnel.
func newSessionPair(t *testing.T) (hubSession, providerSession *yamux.Session) {
	t.Helper()
	hubEnd, providerEnd := net.Pipe()

	providerSession, err := yamux.Server(providerEnd, commontunnel.YamuxConfig(commontunnel.ClassControl))
	require.NoError(t, err)
	hubSession, err = yamux.Client(hubEnd, commontunnel.YamuxConfig(commontunnel.ClassControl))
	require.NoError(t, err)

	t.Cleanup(func() {
		hubSession.Close()
		providerSession.Close()
	})
	return hubSession, providerSession
}

func TestHostForRoundTrip(t *testing.T) {
	// Nicknames are free text entered by an admin
	nicknames := []string{"Provider1", "my provider", "провайдър-1", "a.b.c", "with:colon", "UPPER_lower"}

	for _, nickname := range nicknames {
		for _, class := range commontunnel.Classes {
			host := HostFor(nickname, class)
			parsedNickname, parsedClass, err := parseHost(host)
			require.NoError(t, err, "host %q", host)
			assert.Equal(t, nickname, parsedNickname)
			assert.Equal(t, class, parsedClass)
		}
	}
}

func TestHostForSeparatesTunnelClasses(t *testing.T) {
	// http.Transport pools connections per host - the two tunnels of one provider
	// and the tunnels of different providers must never share a pool
	assert.NotEqual(t, HostFor("p1", commontunnel.ClassControl), HostFor("p1", commontunnel.ClassStream))
	assert.NotEqual(t, HostFor("p1", commontunnel.ClassControl), HostFor("p2", commontunnel.ClassControl))
}

func TestDialContextRefusesNonTunnelAddresses(t *testing.T) {
	registry := NewRegistry()

	// The hub must never open a plain network connection to something claiming to be a provider
	for _, address := range []string{"192.168.1.5:10001", "localhost:8080", "example.com:80", "zz.control.gads-tunnel:80", "7031.video.gads-tunnel:80"} {
		_, err := registry.DialContext(context.Background(), "tcp", address)
		assert.Error(t, err, "address %q", address)
	}
}

func TestDialOpensConnectionThroughRegisteredTunnel(t *testing.T) {
	registry := NewRegistry()
	hubSession, providerSession := newSessionPair(t)

	_, err := registry.DialContext(context.Background(), "tcp", HostFor("p1", commontunnel.ClassControl))
	assert.ErrorContains(t, err, "not connected", "a provider without a tunnel cannot be dialed")

	registry.Register("p1", commontunnel.ClassControl, hubSession)

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := providerSession.Accept()
		if err == nil {
			accepted <- conn
		}
	}()

	hubConn, err := registry.DialContext(context.Background(), "tcp", HostFor("p1", commontunnel.ClassControl))
	require.NoError(t, err)
	defer hubConn.Close()

	_, err = hubConn.Write([]byte("ping"))
	require.NoError(t, err)

	select {
	case providerConn := <-accepted:
		defer providerConn.Close()
		received := make([]byte, 4)
		_, err := providerConn.Read(received)
		require.NoError(t, err)
		assert.Equal(t, "ping", string(received))
	case <-time.After(5 * time.Second):
		t.Fatal("the provider never saw the connection")
	}

	// The stream tunnel of the same provider was never opened
	_, err = registry.DialContext(context.Background(), "tcp", HostFor("p1", commontunnel.ClassStream))
	assert.Error(t, err)
}

func TestRegisterReplacesAndClosesPreviousTunnel(t *testing.T) {
	registry := NewRegistry()
	firstSession, _ := newSessionPair(t)
	secondSession, _ := newSessionPair(t)

	registry.Register("p1", commontunnel.ClassControl, firstSession)
	registry.Register("p1", commontunnel.ClassControl, secondSession)

	assert.True(t, firstSession.IsClosed(), "the tunnel a reconnect replaced is closed")
	assert.False(t, secondSession.IsClosed())
	assert.True(t, registry.Connected("p1"))

	// The handler of the first connection cleans up after the reconnect already happened -
	// that must not drop the provider's new tunnel
	assert.False(t, registry.Remove("p1", commontunnel.ClassControl, firstSession))
	assert.True(t, registry.Connected("p1"))
	assert.True(t, registry.Reachable("p1"))

	assert.True(t, registry.Remove("p1", commontunnel.ClassControl, secondSession))
	assert.False(t, registry.Connected("p1"))
}

func TestReachableCoversAShortTunnelLoss(t *testing.T) {
	registry := NewRegistry()
	hubSession, _ := newSessionPair(t)

	assert.False(t, registry.Reachable("p1"), "a provider that never connected is not reachable")

	registry.Register("p1", commontunnel.ClassControl, hubSession)
	assert.True(t, registry.Reachable("p1"))

	registry.Remove("p1", commontunnel.ClassControl, hubSession)
	assert.False(t, registry.Connected("p1"))
	assert.True(t, registry.Reachable("p1"), "right after losing the tunnel the provider is expected back")

	// Pretend the tunnel was lost longer ago than the grace period
	registry.mutex.Lock()
	registry.controlLostAt["p1"] = time.Now().Add(-ReconnectGracePeriod - time.Second)
	registry.mutex.Unlock()
	assert.False(t, registry.Reachable("p1"))

	// Reconnecting makes it reachable again
	reconnectedSession, _ := newSessionPair(t)
	registry.Register("p1", commontunnel.ClassControl, reconnectedSession)
	assert.True(t, registry.Reachable("p1"))
}

func TestStreamTunnelDoesNotMakeProviderReachable(t *testing.T) {
	registry := NewRegistry()
	hubSession, _ := newSessionPair(t)

	// Only video goes through the stream tunnel - without the control tunnel nothing else works
	registry.Register("p1", commontunnel.ClassStream, hubSession)
	assert.False(t, registry.Connected("p1"))
	assert.False(t, registry.Reachable("p1"))
}
