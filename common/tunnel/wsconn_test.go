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
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
	"github.com/hashicorp/yamux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dialWebSocketPair returns both ends of a real WebSocket connection: the raw client
// connection (with whatever the handshake left buffered) and the server side wrapped
// in a Conn.
func dialWebSocketPair(t *testing.T) (clientConn net.Conn, serverConn *Conn) {
	t.Helper()

	serverConns := make(chan *Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, handshakeReadWriter, _, err := ws.UpgradeHTTP(r, w)
		if err != nil {
			return
		}
		serverConns <- NewConn(conn, ws.StateServerSide, handshakeReadWriter.Reader)
	}))
	t.Cleanup(server.Close)

	conn, handshakeReader, _, err := ws.Dial(context.Background(), "ws"+strings.TrimPrefix(server.URL, "http"))
	require.NoError(t, err)
	require.Nil(t, handshakeReader, "the test server sends nothing before the client does")
	t.Cleanup(func() { conn.Close() })

	select {
	case serverConn = <-serverConns:
	case <-time.After(5 * time.Second):
		t.Fatal("server never upgraded the connection")
	}
	t.Cleanup(func() { serverConn.Close() })
	return conn, serverConn
}

func randomBytes(t *testing.T, size int) []byte {
	t.Helper()
	data := make([]byte, size)
	_, err := rand.Read(data)
	require.NoError(t, err)
	return data
}

func TestConnCarriesAByteStreamAcrossMessageBoundaries(t *testing.T) {
	rawClient, serverConn := dialWebSocketPair(t)
	clientConn := NewConn(rawClient, ws.StateClientSide, nil)

	// Larger than any buffer involved, so it spans many reads and several writes
	payload := randomBytes(t, 3*1024*1024)

	go func() {
		// Written in uneven pieces - the reader must not depend on how the writer chunked the data
		for offset := 0; offset < len(payload); {
			chunkSize := min(70_000+offset%9_999, len(payload)-offset)
			if _, err := clientConn.Write(payload[offset : offset+chunkSize]); err != nil {
				return
			}
			offset += chunkSize
		}
	}()

	received := make([]byte, len(payload))
	_, err := io.ReadFull(serverConn, received)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(payload, received), "the bytes must arrive unchanged and in order")
}

func TestConnDoesNotModifyTheWritersBuffer(t *testing.T) {
	rawClient, serverConn := dialWebSocketPair(t)
	clientConn := NewConn(rawClient, ws.StateClientSide, nil)

	// Client frames are masked - that must happen on a copy, the caller keeps using its buffer
	payload := randomBytes(t, 4096)
	original := bytes.Clone(payload)

	go clientConn.Write(payload)

	received := make([]byte, len(payload))
	_, err := io.ReadFull(serverConn, received)
	require.NoError(t, err)
	assert.Equal(t, original, payload)
	assert.Equal(t, original, received)
}

func TestConnAnswersPingsAndSkipsNonBinaryMessages(t *testing.T) {
	rawClient, serverConn := dialWebSocketPair(t)

	// What a proxy or a foreign client could put on the wire between data messages
	require.NoError(t, wsutil.WriteClientBinary(rawClient, []byte("first ")))
	require.NoError(t, wsutil.WriteClientMessage(rawClient, ws.OpPing, []byte("are you there")))
	require.NoError(t, wsutil.WriteClientText(rawClient, []byte("not tunnel data")))
	require.NoError(t, wsutil.WriteClientBinary(rawClient, []byte("second")))

	received := make([]byte, len("first second"))
	_, err := io.ReadFull(serverConn, received)
	require.NoError(t, err)
	assert.Equal(t, "first second", string(received), "only binary payload is tunnel data")

	// The ping was answered with a pong carrying the same payload
	rawClient.SetReadDeadline(time.Now().Add(5 * time.Second))
	frame, err := ws.ReadFrame(rawClient)
	require.NoError(t, err)
	assert.Equal(t, ws.OpPong, frame.Header.OpCode)
	assert.Equal(t, "are you there", string(frame.Payload))
}

func TestConnReadFailsWhenPeerCloses(t *testing.T) {
	rawClient, serverConn := dialWebSocketPair(t)

	require.NoError(t, wsutil.WriteClientMessage(rawClient, ws.OpClose, ws.NewCloseFrameBody(ws.StatusNormalClosure, "")))

	serverConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err := serverConn.Read(make([]byte, 16))
	assert.Error(t, err, "a close frame ends the stream")
}

// TestYamuxOverConn is the combination the tunnel actually runs: a multiplexer on
// top of the WebSocket adapter, with several connections in flight at once.
func TestYamuxOverConn(t *testing.T) {
	rawClient, serverConn := dialWebSocketPair(t)
	clientConn := NewConn(rawClient, ws.StateClientSide, nil)

	// Same roles as in production: the dialing side (provider) accepts connections
	providerSession, err := yamux.Server(clientConn, YamuxConfig(ClassControl))
	require.NoError(t, err)
	defer providerSession.Close()
	hubSession, err := yamux.Client(serverConn, YamuxConfig(ClassControl))
	require.NoError(t, err)
	defer hubSession.Close()

	// The provider echoes whatever it receives on each connection
	go func() {
		for {
			stream, err := providerSession.Accept()
			if err != nil {
				return
			}
			go func() {
				defer stream.Close()
				io.Copy(stream, stream)
			}()
		}
	}()

	const concurrentStreams = 8
	results := make(chan error, concurrentStreams)
	for streamNumber := range concurrentStreams {
		go func() {
			stream, err := hubSession.Open()
			if err != nil {
				results <- err
				return
			}
			defer stream.Close()

			payload := randomBytes(t, 200_000+streamNumber*31_337)
			go stream.Write(payload)

			echoed := make([]byte, len(payload))
			if _, err := io.ReadFull(stream, echoed); err != nil {
				results <- err
				return
			}
			if !bytes.Equal(payload, echoed) {
				results <- assert.AnError
				return
			}
			results <- nil
		}()
	}

	for range concurrentStreams {
		select {
		case err := <-results:
			require.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Fatal("streams did not finish")
		}
	}
}

func TestClassForPath(t *testing.T) {
	tests := []struct {
		path string
		want Class
	}{
		{path: "/android-stream-mjpeg", want: ClassStream},
		{path: "/ios-stream-mjpeg", want: ClassStream},
		{path: "/android-stream", want: ClassStream},
		{path: "/ios-stream", want: ClassStream},
		// WebRTC signalling is a short conversation, the media itself never touches the hub
		{path: "/android-webrtc", want: ClassControl},
		{path: "/ios-webrtc-broadcast", want: ClassControl},
		{path: "/update-stream-settings", want: ClassControl},
		{path: "/tap", want: ClassControl},
		{path: "/appium/session", want: ClassControl},
		{path: "/adb-tunnel", want: ClassBulk},
		{path: "/files/push", want: ClassBulk},
		{path: "/files/pull", want: ClassBulk},
		// Listing and deleting files are short requests
		{path: "/files", want: ClassControl},
		{path: "/files/delete", want: ClassControl},
		{path: "/installStoredApp", want: ClassControl},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			assert.Equal(t, test.want, ClassForPath(test.path))
		})
	}
}
