/*
 * This file is part of GADS.
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package router

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"GADS/provider/devices"
)

// serveBroadcastMJPEG registers an iOS device whose broadcast MJPEG port is served by
// handler, and removes it again when the test ends. Its H.264 port answers with a
// byte, so the broadcast counts as running and is not restarted.
func serveBroadcastMJPEG(t *testing.T, udid string, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	_, mjpegPort, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatalf("could not read the test server port - %s", err)
	}
	devices.DevManager.Set(udid, &devices.IOSDevice{BroadcastMJPEGPort: mjpegPort, StreamPort: serveRunningH264Stream(t)})
	t.Cleanup(func() { devices.DevManager.Delete(udid) })
}

// serveRunningH264Stream stands in for the H.264 port of a running broadcast: it
// sends one byte to every connection. It returns the port.
func serveRunningH264Stream(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("could not listen for the H.264 stream - %s", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Write([]byte{0})
			conn.Close()
		}
	}()
	_, h264Port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("could not read the H.264 stream port - %s", err)
	}
	return h264Port
}

func TestOpenBroadcastMJPEGStreamReadsTheFrames(t *testing.T) {
	frames := []string{"first-jpeg", "second-jpeg"}
	serveBroadcastMJPEG(t, "IOS-MJPEG", func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/screen" {
			http.NotFound(writer, request)
			return
		}
		writer.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=gadsframe")
		for _, frame := range frames {
			fmt.Fprintf(writer, "--gadsframe\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n%s\r\n", len(frame), frame)
		}
		fmt.Fprint(writer, "--gadsframe--\r\n")
	})

	stream, _, err := openBroadcastMJPEGStream(context.Background(), "IOS-MJPEG")
	if err != nil {
		t.Fatalf("openBroadcastMJPEGStream() failed - %s", err)
	}
	defer stream.Close()
	for _, wantFrame := range frames {
		frame, err := stream.nextFrame()
		if err != nil {
			t.Fatalf("nextFrame() failed - %s", err)
		}
		if string(frame) != wantFrame {
			t.Fatalf("nextFrame() = %q, want %q", frame, wantFrame)
		}
	}
}

func TestOpenBroadcastMJPEGStreamReportsRefusals(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		wantStatus int
	}{
		{"too many viewers", http.StatusServiceUnavailable, http.StatusServiceUnavailable},
		{"options not accepted", http.StatusBadRequest, http.StatusBadGateway},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			serveBroadcastMJPEG(t, "IOS-REFUSED", func(writer http.ResponseWriter, request *http.Request) {
				http.Error(writer, "refused by the extension", test.status)
			})

			_, errorStatus, err := openBroadcastMJPEGStream(context.Background(), "IOS-REFUSED")
			if err == nil {
				t.Fatal("openBroadcastMJPEGStream() succeeded, want an error")
			}
			if errorStatus != test.wantStatus {
				t.Fatalf("status = %d, want %d", errorStatus, test.wantStatus)
			}
			if !strings.Contains(err.Error(), "refused by the extension") {
				t.Fatalf("error %q does not carry the extension's message", err)
			}
		})
	}
}

func TestOpenBroadcastMJPEGStreamNeedsAnIOSDevice(t *testing.T) {
	devices.DevManager.Set("ANDROID-DEVICE", &devices.AndroidDevice{})
	t.Cleanup(func() { devices.DevManager.Delete("ANDROID-DEVICE") })

	if _, errorStatus, err := openBroadcastMJPEGStream(context.Background(), "ANDROID-DEVICE"); err == nil || errorStatus != http.StatusBadRequest {
		t.Fatalf("got status %d and error %v, want 400 and an error", errorStatus, err)
	}
	if _, errorStatus, err := openBroadcastMJPEGStream(context.Background(), "MISSING"); err == nil || errorStatus != http.StatusNotFound {
		t.Fatalf("got status %d and error %v, want 404 and an error", errorStatus, err)
	}
}
