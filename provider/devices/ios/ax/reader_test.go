/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package ax

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielpaulus/go-ios/ios"
	dtx "github.com/danielpaulus/go-ios/ios/dtx_codec"
	"github.com/danielpaulus/go-ios/ios/nskeyedarchiver"
)

const (
	// The timings of the reader, shortened so the tests do not wait like a device does.
	testMinAnswerDelay        = 40 * time.Millisecond
	testAdditionalPassTimeout = 150 * time.Millisecond
	// A delay after which a fake device answer counts as an answer.
	testAnswerDelay = 2 * testMinAnswerDelay
)

// fakeDevice plays the device side of the accessibility service over an in-memory
// connection. For every request of the reader it runs onRequest, which answers by
// calling the push methods.
type fakeDevice struct {
	t          *testing.T
	onRequest  func(device *fakeDevice, connectionNumber, requestNumber int)
	writeMutex sync.Mutex
	conn       net.Conn

	connections  atomic.Int32
	requests     atomic.Int32
	acknowledged atomic.Int32
}

// dial is the dial function of a Reader under test: every call is a new connection.
func (f *fakeDevice) dial() (ios.DeviceConnectionInterface, error) {
	readerSide, deviceSide := net.Pipe()
	connectionNumber := int(f.connections.Add(1))
	f.writeMutex.Lock()
	f.conn = deviceSide
	f.writeMutex.Unlock()
	go f.serve(deviceSide, connectionNumber)
	f.t.Cleanup(func() { _ = deviceSide.Close() })
	return ios.NewDeviceConnectionWithRWC(readerSide), nil
}

func (f *fakeDevice) serve(conn net.Conn, connectionNumber int) {
	reader := bufio.NewReader(conn)
	for {
		message, err := dtx.ReadMessage(reader)
		if err != nil {
			return
		}
		// The acknowledgements of the pushes arrive here as well.
		if len(message.Payload) == 0 || message.Payload[0] != requestSelector {
			f.acknowledged.Add(1)
			continue
		}
		requestNumber := int(f.requests.Add(1))
		go f.onRequest(f, connectionNumber, requestNumber)
	}
}

func (f *fakeDevice) pushMessage(payload []byte) []byte {
	selectorBytes, err := nskeyedarchiver.ArchiveBin(pushSelector)
	if err != nil {
		f.t.Errorf("failed to archive the push selector - %s", err)
	}
	arguments := dtx.NewPrimitiveDictionary()
	arguments.AddBytes(payload)
	expectsReply := true
	messageBytes, err := dtx.Encode(1000, 0, globalChannelCode, expectsReply, dtx.Methodinvocation, selectorBytes, arguments)
	if err != nil {
		f.t.Errorf("failed to encode a push - %s", err)
	}
	return messageBytes
}

func (f *fakeDevice) write(messageBytes []byte) {
	f.writeMutex.Lock()
	defer f.writeMutex.Unlock()
	// The write fails when the reader has closed the connection, which some tests do.
	_, _ = f.conn.Write(messageBytes)
}

// push sends a tree dump after the given delay.
func (f *fakeDevice) push(delay time.Duration, treeDumpType string, elements []testElement) {
	time.Sleep(delay)
	f.write(f.pushMessage(treeDumpPayload(f.t, treeDumpType, elements)))
}

// pushFragmented sends a tree dump split over several DTX fragments, the way the
// device sends a message that is too large for one.
func (f *fakeDevice) pushFragmented(delay time.Duration, treeDumpType string, elements []testElement) {
	time.Sleep(delay)
	messageBytes := f.pushMessage(treeDumpPayload(f.t, treeDumpType, elements))
	header, body := messageBytes[:32], messageBytes[32:]
	bodyChunks := [][]byte{body[:len(body)/2], body[len(body)/2:]}
	// The first fragment is only a header announcing the total length, the others
	// are a header each followed by a part of the body.
	fragmentCount := uint16(len(bodyChunks) + 1)
	fragmentHeader := func(fragmentIndex uint16, length int) []byte {
		fragment := append([]byte{}, header...)
		binary.LittleEndian.PutUint16(fragment[8:], fragmentIndex)
		binary.LittleEndian.PutUint16(fragment[10:], fragmentCount)
		binary.LittleEndian.PutUint32(fragment[12:], uint32(length))
		return fragment
	}
	fragmented := fragmentHeader(0, len(body))
	for chunkIndex, bodyChunk := range bodyChunks {
		fragmented = append(fragmented, fragmentHeader(uint16(chunkIndex+1), len(bodyChunk))...)
		fragmented = append(fragmented, bodyChunk...)
	}
	f.write(fragmented)
}

func newTestReader(t *testing.T, onRequest func(device *fakeDevice, connectionNumber, requestNumber int)) (*Reader, *fakeDevice) {
	device := &fakeDevice{t: t, onRequest: onRequest}
	reader := NewReader(ios.DeviceEntry{})
	reader.dial = device.dial
	reader.minAnswerDelay = testMinAnswerDelay
	reader.additionalPassTimeout = testAdditionalPassTimeout
	t.Cleanup(func() { _ = reader.Close() })
	return reader, device
}

func TestReadMergesBothPasses(t *testing.T) {
	reader, device := newTestReader(t, func(device *fakeDevice, _, _ int) {
		device.push(testAnswerDelay, treeDumpTypeInitial, settingsElements(false))
		device.push(10*time.Millisecond, treeDumpTypeAdditional, settingsElements(true))
	})

	screen, err := reader.Read(context.Background(), ReadOptions{})
	if err != nil {
		t.Fatalf("read failed - %s", err)
	}
	if !screen.Complete {
		t.Errorf("the reading is not marked complete although the additional pass arrived")
	}
	if identifier := elementByLabel(t, screen, "Airplane Mode").Identifier; identifier != "com.apple.settings.airplaneMode" {
		t.Errorf("identifier = %q, the additional pass was not merged", identifier)
	}
	// The pushes expect a reply and the device stops sending when it gets none.
	if device.acknowledged.Load() != 2 {
		t.Errorf("%d pushes were acknowledged, want 2", device.acknowledged.Load())
	}
}

func TestFastReadReturnsAfterTheInitialPass(t *testing.T) {
	reader, _ := newTestReader(t, func(device *fakeDevice, _, _ int) {
		device.push(testAnswerDelay, treeDumpTypeInitial, settingsElements(false))
		// The additional pass never comes, a fast read must not wait for it.
	})

	startedAt := time.Now()
	screen, err := reader.Read(context.Background(), ReadOptions{Fast: true})
	if err != nil {
		t.Fatalf("read failed - %s", err)
	}
	if screen.Complete {
		t.Errorf("a fast reading is marked complete")
	}
	if elapsed := time.Since(startedAt); elapsed >= testAnswerDelay+testAdditionalPassTimeout {
		t.Errorf("the fast read took %s, it waited for the additional pass", elapsed)
	}
}

func TestReadReturnsTheInitialPassWhenTheAdditionalOneIsMissing(t *testing.T) {
	reader, _ := newTestReader(t, func(device *fakeDevice, _, _ int) {
		device.push(testAnswerDelay, treeDumpTypeInitial, settingsElements(false))
		// An additional pass of another screen must not be merged.
		device.push(10*time.Millisecond, treeDumpTypeAdditional, settingsElements(true)[:3])
	})

	screen, err := reader.Read(context.Background(), ReadOptions{})
	if err != nil {
		t.Fatalf("read failed - %s", err)
	}
	if screen.Complete {
		t.Errorf("the reading is marked complete without a matching additional pass")
	}
	if identifier := elementByLabel(t, screen, "Airplane Mode").Identifier; identifier != "" {
		t.Errorf("identifier = %q, an additional pass of another screen was merged", identifier)
	}
}

func TestReadIgnoresDumpsThatArriveTooSoon(t *testing.T) {
	staleElements := settingsElements(false)
	staleElements[2].label = "Stale Row"

	reader, _ := newTestReader(t, func(device *fakeDevice, _, _ int) {
		// A dump right after the request was sent unasked or answers an older
		// request: it can show the screen as it was before.
		device.push(0, treeDumpTypeInitial, staleElements)
		device.push(testAnswerDelay, treeDumpTypeInitial, settingsElements(false))
	})

	screen, err := reader.Read(context.Background(), ReadOptions{Fast: true})
	if err != nil {
		t.Fatalf("read failed - %s", err)
	}
	for _, label := range elementLabels(screen) {
		if label == "Stale Row" {
			t.Errorf("a dump that arrived before the device could have answered was used")
		}
	}
}

func TestReadAsksAgainAfterAnEmptyAnswer(t *testing.T) {
	reader, device := newTestReader(t, func(device *fakeDevice, _, requestNumber int) {
		if requestNumber == 1 {
			// What an animating screen answers.
			device.push(testAnswerDelay, treeDumpTypeInitial, nil)
			return
		}
		device.push(testAnswerDelay, treeDumpTypeInitial, settingsElements(false))
	})

	screen, err := reader.Read(context.Background(), ReadOptions{Fast: true})
	if err != nil {
		t.Fatalf("read failed - %s", err)
	}
	if len(screen.Elements) == 0 || device.requests.Load() != 2 {
		t.Errorf("got %d elements after %d requests, want a tree after 2", len(screen.Elements), device.requests.Load())
	}
}

func TestReadGivesUpWhenTheTreeStaysEmpty(t *testing.T) {
	reader, device := newTestReader(t, func(device *fakeDevice, _, _ int) {
		device.push(testAnswerDelay, treeDumpTypeInitial, nil)
	})

	_, err := reader.Read(context.Background(), ReadOptions{})
	if !errors.Is(err, ErrEmptyTree) {
		t.Errorf("err = %v, want ErrEmptyTree", err)
	}
	if device.requests.Load() != maxEmptyAnswers {
		t.Errorf("%d requests were sent, want %d", device.requests.Load(), maxEmptyAnswers)
	}
}

func TestReadReassemblesFragmentedDumps(t *testing.T) {
	reader, _ := newTestReader(t, func(device *fakeDevice, _, _ int) {
		device.pushFragmented(testAnswerDelay, treeDumpTypeInitial, settingsElements(false))
	})

	screen, err := reader.Read(context.Background(), ReadOptions{Fast: true})
	if err != nil {
		t.Fatalf("read failed - %s", err)
	}
	if len(screen.Elements) != 5 {
		t.Errorf("got %d elements from a fragmented dump, want 5", len(screen.Elements))
	}
}

func TestReadReusesTheConnectionAndReplacesADeadOne(t *testing.T) {
	reader, device := newTestReader(t, func(device *fakeDevice, connectionNumber, requestNumber int) {
		// The third request is the first after the reader's connection was killed,
		// the device has dropped it: nothing is answered on the first connection.
		if connectionNumber == 1 && requestNumber == 3 {
			return
		}
		device.push(testAnswerDelay, treeDumpTypeInitial, settingsElements(false))
	})

	for range 2 {
		if _, err := reader.Read(context.Background(), ReadOptions{Fast: true}); err != nil {
			t.Fatalf("read failed - %s", err)
		}
	}
	if device.connections.Load() != 1 {
		t.Fatalf("%d connections for two reads, want the first one to be reused", device.connections.Load())
	}

	// The device drops the connection between two reads.
	device.writeMutex.Lock()
	_ = device.conn.Close()
	device.writeMutex.Unlock()

	if _, err := reader.Read(context.Background(), ReadOptions{Fast: true}); err != nil {
		t.Fatalf("read after the connection was dropped failed - %s", err)
	}
	if device.connections.Load() != 2 {
		t.Errorf("%d connections, want a second one after the first was dropped", device.connections.Load())
	}
}

func TestReadTimesOutWhenTheDeviceStaysSilent(t *testing.T) {
	reader, _ := newTestReader(t, func(*fakeDevice, int, int) {})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := reader.Read(ctx, ReadOptions{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want a deadline error", err)
	}
}

func TestReadOnADeviceWithoutTheService(t *testing.T) {
	// A device entry without an RSD provider: no tunnel, or an iOS that predates RSD.
	reader := NewReader(ios.DeviceEntry{})
	if Available(reader.device) {
		t.Fatalf("a device without RSD is reported as having the service")
	}
	if _, err := reader.Read(context.Background(), ReadOptions{}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

func TestReadAfterClose(t *testing.T) {
	reader, _ := newTestReader(t, func(*fakeDevice, int, int) {})
	_ = reader.Close()
	if _, err := reader.Read(context.Background(), ReadOptions{}); !errors.Is(err, ErrClosed) {
		t.Errorf("err = %v, want ErrClosed", err)
	}
}
