/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

// Package tunnel holds what the hub and the provider share to run the provider
// tunnel: a provider dials a WebSocket to the hub and both sides multiplex it with
// yamux, so the hub can open as many independent connections to the provider as it
// needs without ever dialing the provider itself.
package tunnel

import (
	"bufio"
	"io"
	"net"
	"sync"
	"time"

	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
)

// writeBufferSize is large enough for a full yamux frame header plus a typical
// payload chunk, so one Write normally becomes one write to the network
const writeBufferSize = 64 * 1024

// Conn presents a WebSocket connection as a plain byte stream. yamux needs an
// ordered byte stream and knows nothing about WebSocket messages: every Write is
// sent as one binary message and Read hands out the payload of incoming binary
// messages back to back, ignoring message boundaries.
//
// Like the yamux session on top of it, a Conn supports one concurrent reader and
// any number of concurrent writers.
type Conn struct {
	conn  net.Conn
	state ws.State

	reader *wsutil.Reader
	// True while the payload of a data message is being handed out by Read
	readingMessage bool
	controlHandler wsutil.FrameHandlerFunc

	// Guards the write side - data frames come from yamux while ping replies
	// are written from the reading goroutine
	writeMutex sync.Mutex
	writer     *bufio.Writer
}

// NewConn wraps an established WebSocket connection. state tells which side of the
// connection this is (ws.StateClientSide for the dialing provider, ws.StateServerSide
// for the hub) since clients must mask the frames they send.
//
// handshakeReader is the buffered reader the WebSocket handshake read conn through,
// when the handshake returned one. It may already hold the first frames of the peer,
// so reading must continue through it and not from conn directly, or those bytes are
// lost. Pass nil when the handshake left nothing buffered.
func NewConn(conn net.Conn, state ws.State, handshakeReader *bufio.Reader) *Conn {
	var source io.Reader = conn
	if handshakeReader != nil {
		source = handshakeReader
	}

	c := &Conn{
		conn:   conn,
		state:  state,
		writer: bufio.NewWriterSize(conn, writeBufferSize),
	}
	// Answers pings and close frames on the same connection, under the write lock
	c.controlHandler = wsutil.ControlFrameHandler(lockedFrameWriter{c}, state)
	c.reader = &wsutil.Reader{
		Source: source,
		State:  state,
		// Control frames may arrive between the fragments of a data message
		OnIntermediate: c.controlHandler,
	}
	return c
}

// lockedFrameWriter lets the control frame handler write complete frames to the
// connection without interleaving with data frames.
type lockedFrameWriter struct {
	c *Conn
}

func (w lockedFrameWriter) Write(p []byte) (int, error) {
	w.c.writeMutex.Lock()
	defer w.c.writeMutex.Unlock()
	n, err := w.c.writer.Write(p)
	if err != nil {
		return n, err
	}
	return n, w.c.writer.Flush()
}

// Read returns payload bytes of incoming binary messages. Control frames are
// answered and skipped. A close frame from the peer ends the stream with an error.
func (c *Conn) Read(p []byte) (int, error) {
	for {
		if !c.readingMessage {
			header, err := c.reader.NextFrame()
			if err != nil {
				return 0, err
			}
			if header.OpCode.IsControl() {
				// Returns an error for a close frame, which ends the stream
				if err := c.controlHandler(header, c.reader); err != nil {
					return 0, err
				}
				continue
			}
			if header.OpCode != ws.OpBinary {
				// Nothing sends text over the tunnel - skip it instead of feeding it to yamux
				if err := c.reader.Discard(); err != nil {
					return 0, err
				}
				continue
			}
			c.readingMessage = true
		}

		n, err := c.reader.Read(p)
		if err == io.EOF {
			// End of this message, not of the stream - the next Read moves on to the next message
			c.readingMessage = false
			if n > 0 {
				return n, nil
			}
			continue
		}
		if n > 0 || err != nil {
			return n, err
		}
		// An empty read with no error (an intermediate control frame was handled) - try again
	}
}

// Write sends p as one binary WebSocket message.
func (c *Conn) Write(p []byte) (int, error) {
	c.writeMutex.Lock()
	defer c.writeMutex.Unlock()

	// Masks a copy of p on the client side, so the caller's buffer is never modified
	if err := wsutil.WriteMessage(c.writer, c.state, ws.OpBinary, p); err != nil {
		return 0, err
	}
	if err := c.writer.Flush(); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *Conn) Close() error                       { return c.conn.Close() }
func (c *Conn) LocalAddr() net.Addr                { return c.conn.LocalAddr() }
func (c *Conn) RemoteAddr() net.Addr               { return c.conn.RemoteAddr() }
func (c *Conn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *Conn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }
