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
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/yamux"
)

// Class separates tunnel traffic by its nature. A provider keeps one tunnel per
// class so heavy continuous traffic cannot hold up short request/response traffic
// that shares the same TCP connection.
type Class string

const (
	// ClassControl carries device control, Appium and WebRTC signalling
	ClassControl Class = "control"
	// ClassStream carries the continuous device video streams
	ClassStream Class = "stream"
	// ClassBulk carries large transfers - files to and from a device and the ADB
	// tunnel - so a transfer cannot make taps or Appium commands wait behind it
	ClassBulk Class = "bulk"
)

// Classes lists every tunnel a provider opens to the hub.
var Classes = []Class{ClassControl, ClassStream, ClassBulk}

const (
	// EndpointPath is the hub endpoint a provider dials its tunnels to
	EndpointPath = "/provider-tunnel"
	// ClassQueryParam names the query parameter telling the hub which tunnel is being opened
	ClassQueryParam = "class"

	// keepAliveInterval is how often each side pings the other over an idle tunnel.
	// It doubles as traffic that keeps reverse proxies and NAT mappings from timing
	// out the connection, so it has to stay well below their usual 60s idle limit.
	keepAliveInterval = 10 * time.Second
	// connectionWriteTimeout is how long a write to the tunnel (a keep-alive ping
	// included) may block before the tunnel is declared dead and closed
	connectionWriteTimeout = 10 * time.Second
	// largeWindowSize is the receive window of video streams and bulk transfers - larger
	// than the yamux default so a burst of data does not stall waiting for window updates
	largeWindowSize = 1024 * 1024
)

// IsValidClass reports whether class is one a provider is expected to open.
func IsValidClass(class Class) bool {
	return slices.Contains(Classes, class)
}

// streamPathSuffixes are the provider endpoints that produce continuous video
var streamPathSuffixes = []string{
	"/android-stream",
	"/android-stream-mjpeg",
	"/ios-stream",
	"/ios-stream-mjpeg",
}

// bulkPathSuffixes are the provider endpoints that can move a large amount of data
var bulkPathSuffixes = []string{
	"/files/push",
	"/files/pull",
	"/adb-tunnel",
}

// ClassForPath picks the tunnel a request to the given provider path travels through.
func ClassForPath(path string) Class {
	for _, suffix := range streamPathSuffixes {
		if strings.HasSuffix(path, suffix) {
			return ClassStream
		}
	}
	for _, suffix := range bulkPathSuffixes {
		if strings.HasSuffix(path, suffix) {
			return ClassBulk
		}
	}
	return ClassControl
}

// yamuxLogger receives the internal messages of the multiplexer - they are the only
// place the reason for a dropped tunnel (failed keep-alive, write timeout) shows up
var yamuxLogger = log.New(os.Stderr, "provider-tunnel: ", log.LstdFlags)

// YamuxConfig returns the multiplexer settings for a tunnel of the given class.
// Both ends of a tunnel must use it.
func YamuxConfig(class Class) *yamux.Config {
	config := yamux.DefaultConfig()
	config.EnableKeepAlive = true
	config.KeepAliveInterval = keepAliveInterval
	config.ConnectionWriteTimeout = connectionWriteTimeout
	// Exactly one of LogOutput and Logger may be set
	config.LogOutput = nil
	config.Logger = yamuxLogger
	if class == ClassStream || class == ClassBulk {
		config.MaxStreamWindowSize = largeWindowSize
	}
	return config
}
