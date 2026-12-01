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
	"io"
	"net"
	"sync"

	"github.com/hashicorp/yamux"

	commontunnel "GADS/common/tunnel"
	"GADS/hub/tunnel"
)

// fakeProviderNicknames remembers which fake provider addresses already have a tunnel
var fakeProviderNicknames sync.Map

// fakeProviderFor returns the nickname of a provider whose tunnel leads to the fake
// provider server listening on address (host:port), connecting that tunnel on first
// use. Tests give the nickname to a device so that the hub - which only reaches
// providers through tunnels - ends up talking to the fake server.
//
// The address does not have to be reachable: requests to a provider behind an
// address nothing listens on fail the same way requests to a dead provider do.
func fakeProviderFor(address string) string {
	nickname := "fake-provider@" + address
	if _, alreadyConnected := fakeProviderNicknames.LoadOrStore(address, nickname); !alreadyConnected {
		connectFakeProvider(nickname, address)
	}
	return nickname
}

// connectFakeProvider registers real tunnels for the provider nickname, with the
// provider end relaying every connection the hub opens to the TCP server on address.
// The tunnels stay up for the rest of the test binary's run.
func connectFakeProvider(nickname, address string) {
	for _, class := range commontunnel.Classes {
		hubEnd, providerEnd := net.Pipe()

		// Same roles as in production: the provider serves, the hub opens connections
		providerSession, err := yamux.Server(providerEnd, commontunnel.YamuxConfig(class))
		if err != nil {
			panic(err)
		}
		hubSession, err := yamux.Client(hubEnd, commontunnel.YamuxConfig(class))
		if err != nil {
			panic(err)
		}

		go relayTunnelConnections(providerSession, address)
		tunnel.Providers.Register(nickname, class, hubSession)
	}
}

// relayTunnelConnections plays the provider side of a tunnel: each connection the hub
// opens is piped to a new TCP connection to address.
func relayTunnelConnections(providerSession *yamux.Session, address string) {
	for {
		tunnelConn, err := providerSession.Accept()
		if err != nil {
			return
		}
		go func() {
			defer tunnelConn.Close()
			serverConn, err := net.Dial("tcp", address)
			if err != nil {
				// Nothing listens there - closing the connection is what the hub sees
				return
			}
			defer serverConn.Close()

			go io.Copy(serverConn, tunnelConn)
			io.Copy(tunnelConn, serverConn)
		}()
	}
}
