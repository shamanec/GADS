/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 *
 * The accessibility tree protocol and its parsing are ported from iphone-cli
 * (https://github.com/HyunSeob/iphone-cli), Copyright (c) 2026 HyunSeob, MIT License.
 */

package ax

import (
	"bufio"
	"fmt"
	"sync"
	"time"

	"github.com/danielpaulus/go-ios/ios"
	dtx "github.com/danielpaulus/go-ios/ios/dtx_codec"
	"github.com/danielpaulus/go-ios/ios/nskeyedarchiver"
)

const (
	// requestSelector asks the device for a dump of the whole screen. It is a method
	// call on the global DTX channel that gets no reply - the dump arrives as pushes.
	requestSelector = "clientNeedsAccessibility:"
	// pushSelector is the method the device calls to deliver dumps, notifications and
	// answers alike.
	pushSelector = "processDataFromRemoteDevice:"

	// globalChannelCode is the DTX channel that exists without being requested.
	globalChannelCode = 0
	// arrivalsBuffer is how many parsed pushes are kept for a reader. Only the newest
	// matter, so the oldest is dropped when it is full.
	arrivalsBuffer = 16
)

// arrival is one tree dump the device pushed, or the reason its payload was not understood.
type arrival struct {
	dump *treeDump
	err  error
	at   time.Time
}

// session is one DTX connection to the accessibility service.
//
// The messages are read here directly with the go-ios codec instead of going through
// its dtx.Connection: that one drops fragmented method calls arriving on the global
// channel, and a tree dump of a busy screen is large enough to be fragmented.
type session struct {
	conn ios.DeviceConnectionInterface
	// arrivals carries the tree dumps the device pushes, parsed.
	arrivals chan arrival
	// dead is closed when the connection stops being read, deadErr says why.
	dead    chan struct{}
	deadErr error

	closeOnce         sync.Once
	messageIdentifier int
}

func newSession(conn ios.DeviceConnectionInterface) *session {
	openedSession := &session{
		conn:     conn,
		arrivals: make(chan arrival, arrivalsBuffer),
		dead:     make(chan struct{}),
	}
	go openedSession.readLoop()
	return openedSession
}

func (s *session) close() {
	s.closeOnce.Do(func() { _ = s.conn.Close() })
}

// request sends the one call that makes the device dump the screen.
func (s *session) request() error {
	selectorBytes, err := nskeyedarchiver.ArchiveBin(requestSelector)
	if err != nil {
		return fmt.Errorf("failed to archive the request selector - %w", err)
	}
	arguments := dtx.NewPrimitiveDictionary()
	arguments.AddNsKeyedArchivedObject(true)

	s.messageIdentifier++
	expectsReply := false
	messageBytes, err := dtx.Encode(s.messageIdentifier, 0, globalChannelCode, expectsReply, dtx.Methodinvocation, selectorBytes, arguments)
	if err != nil {
		return fmt.Errorf("failed to encode the request - %w", err)
	}
	return s.conn.Send(messageBytes)
}

// discardArrivals empties the arrivals that were not picked up.
func (s *session) discardArrivals() {
	for {
		select {
		case <-s.arrivals:
		default:
			return
		}
	}
}

// readLoop reads the messages of the device until the connection ends, reassembles
// the fragmented ones, acknowledges those that expect it and hands the tree dumps on.
func (s *session) readLoop() {
	s.deadErr = s.readMessages()
	close(s.dead)
	s.close()
}

func (s *session) readMessages() error {
	reader := bufio.NewReader(s.conn.Reader())
	// A fragmented message arrives as a header-only first fragment followed by the
	// fragments with the data, all sharing the message identifier.
	fragmentDecoders := map[int]*dtx.FragmentDecoder{}

	for {
		message, err := dtx.ReadMessage(reader)
		if err != nil {
			return err
		}

		if message.IsFragment() {
			if message.IsFirstFragment() {
				fragmentDecoders[message.Identifier] = dtx.NewFragmentDecoder(message)
				continue
			}
			fragmentDecoder, known := fragmentDecoders[message.Identifier]
			if !known || !fragmentDecoder.AddFragment(message) || !fragmentDecoder.HasFinished() {
				continue
			}
			delete(fragmentDecoders, message.Identifier)
			assembledBytes := fragmentDecoder.Extract()
			if assembledBytes == nil {
				return fmt.Errorf("fragmented message %d has an invalid length", message.Identifier)
			}
			message, _, err = dtx.DecodeNonBlocking(assembledBytes)
			if err != nil {
				return fmt.Errorf("failed to decode a reassembled message - %w", err)
			}
		}

		// The device stops sending when a message that expects a reply gets none.
		if message.ExpectsReply {
			if err := s.conn.Send(dtx.BuildAckMessage(message)); err != nil {
				return fmt.Errorf("failed to acknowledge a message - %w", err)
			}
		}

		if len(message.Payload) == 0 || message.Payload[0] != pushSelector {
			continue
		}
		arrivedAt := time.Now()
		arguments := message.Auxiliary.GetArguments()
		if len(arguments) == 0 {
			continue
		}
		payloadBytes, isBytes := arguments[0].([]byte)
		if !isBytes {
			continue
		}

		dump, err := parsePayload(payloadBytes)
		switch {
		case err != nil:
			s.deliver(arrival{err: fmt.Errorf("payload of %d bytes - %w", len(payloadBytes), err), at: arrivedAt})
		case dump != nil:
			s.deliver(arrival{dump: dump, at: arrivedAt})
		}
	}
}

// deliver hands an arrival to the reader without ever blocking the read loop: when
// nobody picked up the earlier ones, the oldest makes room.
func (s *session) deliver(arrived arrival) {
	for {
		select {
		case s.arrivals <- arrived:
			return
		default:
		}
		select {
		case <-s.arrivals:
		default:
		}
	}
}
