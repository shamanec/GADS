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

// Package ax reads the accessibility tree of an iOS device: the elements VoiceOver
// would stop on, with their labels, values, identifiers and frames. It does not need
// WebDriverAgent or any app on the device.
//
// The tree comes from the remoteAXService of the device, reached through the tunnel.
// Devices offer that service from iOS 26 - see Available.
//
// How the device behaves (measured by iphone-cli on iOS 27, confirmed on iOS 26.5):
//   - One request asks for a dump of the whole screen. The answer comes in two passes:
//     the initial one about 1 second after the request on a still screen (longer while
//     something animates), the additional one about half a second later.
//   - That first second is a quiet period every new request restarts. Requests sent
//     faster than that never get an answer, so a read sends one request and waits.
//   - Some apps make the device send dumps nobody asked for. Those lag behind what
//     triggered them and carry nothing that ties them to a request.
package ax

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/danielpaulus/go-ios/ios"
)

const (
	serviceName = "com.apple.accessibility.axAuditDaemon.remoteAXService"

	// defaultMinAnswerDelay is the soonest the device answers a request. An initial
	// dump that arrives earlier was sent unasked or answers an older request, and may
	// show the screen as it was before the request.
	defaultMinAnswerDelay = 700 * time.Millisecond
	// defaultAdditionalPassTimeout is how long a read waits for the additional pass
	// once the initial one is in.
	defaultAdditionalPassTimeout = 2 * time.Second
	// defaultReadTimeout bounds a read whose context has no deadline. The initial pass
	// can take several seconds while the screen animates.
	defaultReadTimeout = 10 * time.Second
	// defaultIdleTimeout is how long the connection is kept after the last read. While
	// it is open the device keeps its accessibility machinery running for us.
	defaultIdleTimeout = 30 * time.Second
	// maxEmptyAnswers is how many empty dumps in a row a read accepts before giving up.
	maxEmptyAnswers = 3
)

var (
	// ErrUnavailable is returned when the device does not offer the accessibility
	// tree service.
	ErrUnavailable = errors.New("the device does not offer the accessibility tree service, it needs iOS 26 or newer with a developer disk image mounted")
	// ErrEmptyTree is returned when the device keeps answering with a dump that has
	// no elements, which it does while the screen is animating.
	ErrEmptyTree = errors.New("the device returned an accessibility tree without elements")
	// ErrClosed is returned by a read on a closed Reader.
	ErrClosed = errors.New("the accessibility reader is closed")

	// errSessionLost marks a failure of the connection, as opposed to the device
	// answering something unusable.
	errSessionLost = errors.New("accessibility connection lost")
)

// Available reports whether the device offers the accessibility tree service. It is
// decided by what the device advertises and not by its version number, because the
// first iOS version that has the service is not known exactly.
func Available(device ios.DeviceEntry) bool {
	return device.SupportsRsd() && device.Rsd.GetPort(serviceName) != 0
}

// ReadOptions controls a single read.
type ReadOptions struct {
	// Fast returns after the initial pass of the device instead of waiting for the
	// additional one. That saves about half a second and loses the identifiers.
	Fast bool
	// IncludeOffscreen keeps the elements that lie outside the screen.
	IncludeOffscreen bool
	// Raw attaches every numbered attribute the device sent to each element.
	Raw bool
}

// Reader reads the accessibility tree of one device. It opens its connection on the
// first read, keeps it for the reads that follow and closes it after a while without
// any. Reads are serialized: the device restarts its quiet period on every request, so
// concurrent requests would only delay each other.
//
// A Reader is bound to the go-ios device entry it was created with, and so to the
// tunnel of that entry.
type Reader struct {
	device ios.DeviceEntry
	// dial opens the connection to the service, replaced in tests.
	dial func() (ios.DeviceConnectionInterface, error)

	minAnswerDelay        time.Duration
	additionalPassTimeout time.Duration
	idleTimeout           time.Duration

	mutex     sync.Mutex
	session   *session
	idleTimer *time.Timer
	lastRead  time.Time
	closed    bool
}

// NewReader creates the reader of a device. It is cheap and does not touch the device.
func NewReader(device ios.DeviceEntry) *Reader {
	reader := &Reader{
		device:                device,
		minAnswerDelay:        defaultMinAnswerDelay,
		additionalPassTimeout: defaultAdditionalPassTimeout,
		idleTimeout:           defaultIdleTimeout,
	}
	reader.dial = func() (ios.DeviceConnectionInterface, error) {
		if !Available(reader.device) {
			return nil, ErrUnavailable
		}
		return ios.ConnectToServiceTunnelIface(reader.device, serviceName)
	}
	return reader
}

// Read asks the device for its accessibility tree and returns it as a Screen. It takes
// a bit over a second on a still screen. When ctx has no deadline a default one applies.
func (r *Reader) Read(ctx context.Context, options ReadOptions) (*Screen, error) {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	if r.closed {
		return nil, ErrClosed
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultReadTimeout)
		defer cancel()
	}

	connectionReused := r.session != nil
	dump, complete, err := r.readDump(ctx, options.Fast)
	// A kept connection can have died since the last read (the device dropped it, the
	// tunnel was restarted). That says nothing about the device, so try a new one.
	if errors.Is(err, errSessionLost) && connectionReused && ctx.Err() == nil {
		dump, complete, err = r.readDump(ctx, options.Fast)
	}
	r.lastRead = time.Now()
	r.scheduleIdleClose()
	if err != nil {
		return nil, err
	}

	screen := buildScreen(dump, buildOptions{includeOffscreen: options.IncludeOffscreen, raw: options.Raw})
	screen.Complete = complete
	return screen, nil
}

// Close closes the connection to the device. The Reader cannot be used afterwards.
func (r *Reader) Close() error {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	r.closed = true
	if r.idleTimer != nil {
		r.idleTimer.Stop()
	}
	r.dropSession()
	return nil
}

// readDump performs one request on the session, opening it when needed. The second
// return value says whether the additional pass is merged into the dump.
// The caller holds mutex.
func (r *Reader) readDump(ctx context.Context, fast bool) (*treeDump, bool, error) {
	if r.session == nil {
		conn, err := r.dial()
		if err != nil {
			if errors.Is(err, ErrUnavailable) {
				return nil, false, err
			}
			return nil, false, fmt.Errorf("failed to connect to the accessibility service - %w", err)
		}
		r.session = newSession(conn)
	}
	activeSession := r.session

	// lastParseError remembers a payload the parser gave up on, to explain a timeout.
	var lastParseError error

	for range maxEmptyAnswers {
		// Whatever arrived before this request describes an older screen.
		activeSession.discardArrivals()
		requestedAt := time.Now()
		if err := activeSession.request(); err != nil {
			r.dropSession()
			return nil, false, fmt.Errorf("%w - %w", errSessionLost, err)
		}

		var initial *treeDump
		var additionalPassDeadline <-chan time.Time
		answeredEmpty := false

		for !answeredEmpty {
			select {
			case arrived := <-activeSession.arrivals:
				if arrived.err != nil {
					lastParseError = arrived.err
					continue
				}
				switch arrived.dump.kind {
				case dumpInitial:
					if arrived.at.Before(requestedAt.Add(r.minAnswerDelay)) {
						continue
					}
					if arrived.dump.isEmpty() {
						// The answer of an animating screen. Ask again, unless a
						// usable answer is already in hand.
						answeredEmpty = initial == nil
						continue
					}
					if fast {
						return arrived.dump, false, nil
					}
					// A later initial pass replaces an earlier one: the screen changed
					// and the additional pass that follows belongs to the newer one.
					initial = arrived.dump
					additionalPassDeadline = time.After(r.additionalPassTimeout)
				case dumpAdditional:
					// The additional pass belongs to the initial one only when it
					// describes the same elements.
					if initial != nil && initial.sameElements(arrived.dump) {
						initial.absorb(arrived.dump)
						return initial, true, nil
					}
				}
			case <-additionalPassDeadline:
				return initial, false, nil
			case <-activeSession.dead:
				r.dropSession()
				return nil, false, fmt.Errorf("%w - %w", errSessionLost, activeSession.deadErr)
			case <-ctx.Done():
				if initial != nil {
					return initial, false, nil
				}
				if lastParseError != nil {
					return nil, false, fmt.Errorf("no usable accessibility tree arrived in time, the last payload was not understood - %w", lastParseError)
				}
				return nil, false, fmt.Errorf("no accessibility tree arrived in time - %w", ctx.Err())
			}
		}
	}
	return nil, false, ErrEmptyTree
}

// dropSession closes and forgets the session. The caller holds mutex.
func (r *Reader) dropSession() {
	if r.session != nil {
		r.session.close()
		r.session = nil
	}
}

// scheduleIdleClose arranges for the connection to be closed when no read follows
// within the idle timeout. The caller holds mutex.
func (r *Reader) scheduleIdleClose() {
	if r.idleTimer != nil {
		r.idleTimer.Stop()
	}
	r.idleTimer = time.AfterFunc(r.idleTimeout, func() {
		r.mutex.Lock()
		defer r.mutex.Unlock()
		// A read that started while the timer fired has moved lastRead forward.
		if time.Since(r.lastRead) >= r.idleTimeout {
			r.dropSession()
		}
	})
}
