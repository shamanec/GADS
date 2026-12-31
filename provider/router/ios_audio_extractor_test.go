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
	"GADS/common/models"
	"GADS/provider/logger"
	"encoding/binary"
	"net"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// writeIOSAudioMessage writes one message in the broadcast extension's audio framing.
// It runs on the fake server goroutine, so it reports with Errorf rather than Fatalf.
func writeIOSAudioMessage(t *testing.T, conn net.Conn, pts uint64, payload []byte) {
	t.Helper()
	header := make([]byte, iosAudioHeaderSize)
	binary.BigEndian.PutUint32(header[0:4], uint32(len(payload)))
	binary.BigEndian.PutUint64(header[4:12], pts)
	if _, err := conn.Write(append(header, payload...)); err != nil {
		t.Errorf("write audio message: %v", err)
	}
}

func TestPCMAudioExtractorIOSEncodesWholeFramesAndSkipsOthers(t *testing.T) {
	originalLogger := logger.ProviderLogger
	testLogger, err := logger.CreateCustomLogger(filepath.Join(t.TempDir(), "provider.log"), "test-provider")
	if err != nil {
		t.Fatalf("create logger: %v", err)
	}
	logger.ProviderLogger = testLogger
	t.Cleanup(func() { logger.ProviderLogger = originalLogger })

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		writeIOSAudioMessage(t, conn, 1000, make([]byte, iosAudioFrameBytes))
		// Not a whole Opus frame: skipped without breaking the framing
		writeIOSAudioMessage(t, conn, 1500, make([]byte, 100))
		writeIOSAudioMessage(t, conn, 21000, make([]byte, iosAudioFrameBytes))
	}()

	port := listener.Addr().(*net.TCPAddr).Port
	device := &models.DBDevice{UDID: "test-udid", AudioPort: strconv.Itoa(port)}
	extractor, err := NewPCMAudioExtractorIOS(device)
	if err != nil {
		t.Fatalf("NewPCMAudioExtractorIOS: %v", err)
	}
	defer extractor.Close()

	var timestamps []int64
	timeout := time.After(5 * time.Second)
	for {
		select {
		case frame, open := <-extractor.GetAudioChannel():
			if !open {
				if len(timestamps) != 2 || timestamps[0] != 1000 || timestamps[1] != 21000 {
					t.Fatalf("got frames with PTS %v, want [1000 21000]", timestamps)
				}
				return
			}
			if len(frame.Data) == 0 {
				t.Fatal("got an empty Opus frame")
			}
			timestamps = append(timestamps, frame.PTS)
		case <-timeout:
			t.Fatalf("extractor did not finish, got PTS %v", timestamps)
		}
	}
}
