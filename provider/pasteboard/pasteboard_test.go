/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package pasteboard

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeConn answers each sent request with the frames its respond function returns.
// ReceiveOnServerClientStream blocks until a frame is queued or the connection closes.
type fakeConn struct {
	respond func(request map[string]interface{}) []map[string]interface{}

	mutex     sync.Mutex
	requests  []map[string]interface{}
	queue     chan map[string]interface{}
	closed    chan struct{}
	closeOnce sync.Once
}

func newFakeConn(respond func(request map[string]interface{}) []map[string]interface{}) *fakeConn {
	return &fakeConn{
		respond: respond,
		queue:   make(chan map[string]interface{}, 32),
		closed:  make(chan struct{}),
	}
}

func (f *fakeConn) Send(data map[string]interface{}, _ ...uint32) error {
	f.mutex.Lock()
	f.requests = append(f.requests, data)
	f.mutex.Unlock()
	for _, frame := range f.respond(data) {
		f.queue <- frame
	}
	return nil
}

func (f *fakeConn) ReceiveOnServerClientStream() (map[string]interface{}, error) {
	select {
	case frame := <-f.queue:
		return frame, nil
	case <-f.closed:
		return nil, errors.New("connection closed")
	}
}

func (f *fakeConn) Close() error {
	f.closeOnce.Do(func() { close(f.closed) })
	return nil
}

func (f *fakeConn) isClosed() bool {
	select {
	case <-f.closed:
		return true
	default:
		return false
	}
}

func (f *fakeConn) sentCommands() []string {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	commands := make([]string, len(f.requests))
	for index, request := range f.requests {
		commands[index], _ = request["command"].(string)
	}
	return commands
}

// pullReply builds a PULL_REPLY whose single item offers the given types, with
// inline data for the types present in inlineData.
func pullReply(types []string, inlineData map[string][]byte) map[string]interface{} {
	itemTypes := make([]interface{}, len(types))
	itemData := map[string]interface{}{}
	for index, uti := range types {
		itemTypes[index] = uti
		if bytes, ok := inlineData[uti]; ok {
			itemData[uti] = map[string]interface{}{"data": bytes}
		} else {
			itemData[uti] = map[string]interface{}{"promised": map[string]interface{}{}}
		}
	}
	return map[string]interface{}{
		"command": commandPullReply,
		"pasteboard": map[string]interface{}{
			"metadata": map[string]interface{}{"changeCount": int64(7), "nonce": "D86C00AC", "pasteboardName": GeneralPasteboard},
			"items": []interface{}{
				map[string]interface{}{"types": itemTypes, "data": itemData},
			},
		},
	}
}

func TestGetTextReadsInlinePrimaryText(t *testing.T) {
	const cyrillicText = "Привет, мир"
	conn := newFakeConn(func(request map[string]interface{}) []map[string]interface{} {
		return []map[string]interface{}{
			{}, // empty control frame, must be skipped
			{"command": "AUTONOTIFY", "enable": true}, // unrelated message, must be skipped
			// Notes-like item: the plain text is the primary type, inlined by promiseSecondary.
			pullReply([]string{UTIUTF8PlainText, "com.apple.notes.richtext", "public.html"},
				map[string][]byte{UTIUTF8PlainText: []byte(cyrillicText)}),
		}
	})
	client := newClient(conn, time.Second, nil)
	defer client.Close()

	text, hasText, err := client.GetText()
	if err != nil || !hasText || text != cyrillicText {
		t.Fatalf("GetText = (%q, %v, %v), want (%q, true, nil)", text, hasText, err, cyrillicText)
	}
	if got := strings.Join(conn.sentCommands(), ","); got != "PULL" {
		t.Fatalf("sent commands %s, want only PULL", got)
	}
	pullPolicy, _ := conn.requests[0]["dataPolicy"].(map[string]interface{})
	if _, ok := pullPolicy[dataPolicyPromiseSecondary]; !ok || len(pullPolicy) != 1 {
		t.Fatalf("PULL data policy %v, want only %s", pullPolicy, dataPolicyPromiseSecondary)
	}
}

func TestGetTextFailsFastWhenTextIsOnlyPromised(t *testing.T) {
	conn := newFakeConn(func(request map[string]interface{}) []map[string]interface{} {
		// Safari-like item: rich content is primary and inline, the text is promised.
		return []map[string]interface{}{
			pullReply([]string{"iOS rich content paste pasteboard type", "public.html", UTIUTF8PlainText},
				map[string][]byte{"iOS rich content paste pasteboard type": []byte("token")}),
		}
	})
	client := newClient(conn, time.Second, nil)
	defer client.Close()

	_, hasText, err := client.GetText()
	if !errors.Is(err, ErrTextOnlyPromised) || hasText {
		t.Fatalf("GetText = (hasText %v, err %v), want ErrTextOnlyPromised", hasText, err)
	}
	if got := strings.Join(conn.sentCommands(), ","); got != "PULL" {
		t.Fatalf("sent commands %s, want only PULL - a promise must not be resolved", got)
	}
}

func TestGetTextWithoutTextItem(t *testing.T) {
	conn := newFakeConn(func(request map[string]interface{}) []map[string]interface{} {
		return []map[string]interface{}{pullReply([]string{"public.png"}, nil)}
	})
	client := newClient(conn, time.Second, nil)
	defer client.Close()

	text, hasText, err := client.GetText()
	if err != nil || hasText || text != "" {
		t.Fatalf("GetText = (%q, %v, %v), want (\"\", false, nil)", text, hasText, err)
	}
}

func TestGetTextReturnsServiceError(t *testing.T) {
	conn := newFakeConn(func(request map[string]interface{}) []map[string]interface{} {
		return []map[string]interface{}{{
			"error": map[string]interface{}{
				"domain":   "com.apple.dt.CoreDeviceError",
				"code":     int64(-1),
				"userInfo": map[string]interface{}{"NSLocalizedDescription": "Unknown pasteboard command"},
			},
		}}
	})
	client := newClient(conn, time.Second, nil)
	defer client.Close()

	_, _, err := client.GetText()
	if err == nil || !strings.Contains(err.Error(), "Unknown pasteboard command") {
		t.Fatalf("GetText error = %v, want the service error", err)
	}
}

func TestRequestTimeoutClosesTheConnection(t *testing.T) {
	conn := newFakeConn(func(request map[string]interface{}) []map[string]interface{} { return nil })
	client := newClient(conn, 50*time.Millisecond, nil)
	defer client.Close()

	_, _, err := client.GetText()
	if err == nil || !strings.Contains(err.Error(), "no PULL_REPLY") {
		t.Fatalf("GetText error = %v, want a timeout", err)
	}
	if !conn.isClosed() {
		t.Fatal("the connection was not closed after the timeout")
	}
}

func TestSetTextPublishesPlainTextTypes(t *testing.T) {
	conn := newFakeConn(func(request map[string]interface{}) []map[string]interface{} {
		return []map[string]interface{}{{"command": commandSetReply}}
	})
	client := newClient(conn, time.Second, nil)
	defer client.Close()

	if err := client.SetText("ё"); err != nil {
		t.Fatalf("SetText: %v", err)
	}
	items, _ := conn.requests[0]["items"].([]interface{})
	if len(items) != 1 {
		t.Fatalf("SET carries %d items, want 1", len(items))
	}
	itemData, _ := items[0].(map[string]interface{})["data"].(map[string]interface{})
	for _, uti := range textUTIs {
		datum, _ := itemData[uti].(map[string]interface{})
		if bytes, _ := datum["data"].([]byte); string(bytes) != "ё" {
			t.Fatalf("SET data for %s = %q, want \"ё\"", uti, bytes)
		}
	}
}

func TestSummarizeFrameHidesContents(t *testing.T) {
	summary := summarizeFrame(map[string]interface{}{
		"command": commandPullReply,
		"data":    map[string]interface{}{"data": []byte("secret password")},
		"note":    map[string]interface{}{"data": "secret string"},
	})
	if strings.Contains(summary, "secret") {
		t.Fatalf("summary leaks clipboard contents: %s", summary)
	}
	if !strings.Contains(summary, "bytes(15)") || !strings.Contains(summary, `"PULL_REPLY"`) {
		t.Fatalf("summary misses the frame layout: %s", summary)
	}
}
