/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

// Package pasteboard reads and writes the general pasteboard (clipboard) of iOS 17.4+
// devices through the com.apple.coredevice.pasteboardservice RemoteXPC service.
//
// It replaces go-ios's pasteboard package, which pulls the pasteboard with the
// `allResolved` data policy: that asks the device to resolve every representation of
// every item in one reply, and for content copied in other apps (Notes, Safari) the
// service stops answering for a long time.
//
// Copied content is mostly promised: the source app hands over a representation only
// when it is asked for. Only the primary (first) type of an item comes back at once;
// asking the device for any other one - with the allResolved or thresholdData policies,
// or a RESOLVE afterwards (devicectl itself took about 64 seconds) - leaves the service
// without an answer for a minute or more, during which it answers nothing else.
//
// So a read is a single PULL with the `promiseSecondary` policy, which inlines only the
// primary type of each item. That is the plain text for Notes and typed text, but not
// for Safari, which lists rich content first: when the text comes back as a promise
// the read fails at once instead of stalling the service.
//
// The protocol is not documented. Command verbs and field names come from the macOS
// CoreDeviceUtilities framework. The layout of each frame received is logged (never
// the clipboard contents) so a device that answers differently can be diagnosed from
// the device log.
package pasteboard

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/danielpaulus/go-ios/ios"
	"github.com/danielpaulus/go-ios/ios/xpc"
)

// ServiceName is the RemoteXPC service name of the device pasteboard.
const ServiceName = "com.apple.coredevice.pasteboardservice"

// GeneralPasteboard is the name of the general (default) pasteboard.
const GeneralPasteboard = "general"

// Command verbs understood by the service and the replies they get.
const (
	commandPull      = "PULL"
	commandPullReply = "PULL_REPLY"
	commandSet       = "SET"
	commandSetReply  = "SET_REPLY"
)

// dataPolicyPromiseSecondary is the PULL data policy used for reads: it inlines only
// the first (primary) type of each item and promises the rest. devicectl names the
// policies threshold-data, all-resolved, all-promised, match-source and
// promise-secondary; every one of them except promise-secondary left the service
// without an answer for a minute or more on content copied in Notes or Safari.
const dataPolicyPromiseSecondary = "promiseSecondary"

// Uniform Type Identifiers of plain text, in order of preference. Text is written
// under all of them and read from the first one an item offers.
const (
	UTIUTF8PlainText = "public.utf8-plain-text"
	UTIPlainText     = "public.plain-text"
	UTIText          = "public.text"
)

var textUTIs = []string{UTIUTF8PlainText, UTIPlainText, UTIText}

// ErrTextOnlyPromised is returned when the pasteboard has text but the device
// returned it only as a promise, which is not resolved (see the package doc).
var ErrTextOnlyPromised = errors.New("the device returned the clipboard text only as a promise from the app it was copied in")

// requestTimeout bounds the wait for a reply. A service that does not answer in time
// is assumed to be stuck and the connection is closed.
const requestTimeout = 20 * time.Second

// maxFrameSummaryLength bounds the size of a logged frame layout.
const maxFrameSummaryLength = 1500

// xpcConn is the subset of *xpc.Connection used by the client, extracted so the
// protocol logic can be tested with a fake connection.
type xpcConn interface {
	Send(data map[string]interface{}, flags ...uint32) error
	ReceiveOnServerClientStream() (map[string]interface{}, error)
	Close() error
}

// Logf receives the diagnostic messages of the client. It may be nil.
type Logf func(format string, args ...any)

// receivedFrame is one message read from the device, or the error that ended reading.
type receivedFrame struct {
	body map[string]interface{}
	err  error
}

// Client is a connection to the pasteboard service of one device. It is not safe for
// concurrent use. After any error it should be closed and a new one created, because
// a late reply to the failed request may still arrive on the connection.
type Client struct {
	conn    xpcConn
	timeout time.Duration
	logf    Logf

	// frames carries every message the device sends, read by a single goroutine so a
	// request can wait for its reply with a timeout and skip unrelated messages.
	frames    chan receivedFrame
	closed    chan struct{}
	closeOnce sync.Once
}

// New connects to the pasteboard service of the device. Requires a running tunnel.
func New(device ios.DeviceEntry, logf Logf) (*Client, error) {
	conn, err := ios.ConnectToXpcServiceTunnelIface(device, ServiceName)
	if err != nil {
		return nil, fmt.Errorf("connect to the pasteboard service: %w", err)
	}
	return newClient(conn, requestTimeout, logf), nil
}

func newClient(conn xpcConn, timeout time.Duration, logf Logf) *Client {
	client := &Client{
		conn:    conn,
		timeout: timeout,
		logf:    logf,
		frames:  make(chan receivedFrame, 16),
		closed:  make(chan struct{}),
	}
	go client.readFrames()
	return client
}

// readFrames forwards every message of the device to the frames channel until the
// connection fails or the client is closed.
func (c *Client) readFrames() {
	for {
		body, err := c.conn.ReceiveOnServerClientStream()
		select {
		case c.frames <- receivedFrame{body: body, err: err}:
		case <-c.closed:
			return
		}
		if err != nil {
			return
		}
	}
}

// Close closes the connection. Safe to call multiple times.
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.closed)
		err = c.conn.Close()
	})
	return err
}

func (c *Client) log(format string, args ...any) {
	if c.logf != nil {
		c.logf(format, args...)
	}
}

// SetText replaces the general pasteboard with a single plain-text item.
func (c *Client) SetText(text string) error {
	payload := []byte(text)
	itemData := make(map[string]interface{}, len(textUTIs))
	itemTypes := make([]interface{}, len(textUTIs))
	for index, uti := range textUTIs {
		itemData[uti] = map[string]interface{}{"data": payload}
		itemTypes[index] = uti
	}
	request := map[string]interface{}{
		"command":        commandSet,
		"pasteboardName": GeneralPasteboard,
		"items": []interface{}{
			map[string]interface{}{"types": itemTypes, "data": itemData},
		},
		"sourceMetadata": nil,
	}
	if _, err := c.request(request, commandSetReply); err != nil {
		return fmt.Errorf("set pasteboard: %w", err)
	}
	return nil
}

// GetText reads the plain text of the general pasteboard. hasText is false when no
// item of the pasteboard offers a plain-text representation (an image for example),
// which is not an error. ErrTextOnlyPromised is returned when there is text but the
// device did not inline it.
func (c *Client) GetText() (text string, hasText bool, err error) {
	pullReply, err := c.pull(dataPolicyPromiseSecondary, map[string]interface{}{})
	if err != nil {
		return "", false, fmt.Errorf("pull pasteboard: %w", err)
	}

	textUTI, inlineText, found := findText(snapshotOf(pullReply))
	if !found {
		return "", false, nil
	}
	if inlineText == nil {
		return "", false, fmt.Errorf("%w (%s)", ErrTextOnlyPromised, textUTI)
	}
	return string(inlineText), true, nil
}

// pull requests a snapshot of the general pasteboard with the given data policy.
func (c *Client) pull(dataPolicy string, policyParameters map[string]interface{}) (map[string]interface{}, error) {
	pullRequest := map[string]interface{}{
		"command":        commandPull,
		"pasteboardName": GeneralPasteboard,
		"dataPolicy":     map[string]interface{}{dataPolicy: policyParameters},
	}
	return c.request(pullRequest, commandPullReply)
}

// request sends a message that expects a reply and waits for the frame carrying the
// expected command. Empty frames and messages of other commands are skipped.
func (c *Client) request(message map[string]interface{}, expectedCommand string) (map[string]interface{}, error) {
	sentCommand, _ := message["command"].(string)
	c.log("pasteboard: sending %s, waiting for %s", sentCommand, expectedCommand)
	if err := c.conn.Send(message, xpc.HeartbeatRequestFlag); err != nil {
		return nil, fmt.Errorf("send %s: %w", sentCommand, err)
	}

	timer := time.NewTimer(c.timeout)
	defer timer.Stop()
	for {
		select {
		case frame := <-c.frames:
			if frame.err != nil {
				return nil, fmt.Errorf("receive reply to %s: %w", sentCommand, frame.err)
			}
			if len(frame.body) == 0 {
				continue
			}
			c.log("pasteboard: received %s", summarizeFrame(frame.body))
			if err := serviceError(frame.body); err != nil {
				return nil, err
			}
			if receivedCommand, _ := frame.body["command"].(string); receivedCommand == expectedCommand {
				return frame.body, nil
			}
		case <-c.closed:
			return nil, errors.New("connection closed")
		case <-timer.C:
			// Close so a late reply cannot be picked up by a later request.
			_ = c.Close()
			return nil, fmt.Errorf("no %s from the pasteboard service within %s", expectedCommand, c.timeout)
		}
	}
}

// ServiceError is a failure the pasteboard service reported in an error frame, as
// opposed to a transport failure or a timeout.
type ServiceError struct {
	Domain      string
	Code        interface{}
	Description string
}

func (e *ServiceError) Error() string {
	return fmt.Sprintf("pasteboard service error: %s (domain %s, code %v)", e.Description, e.Domain, e.Code)
}

// serviceError converts an error frame into a *ServiceError. The service reports
// failures as {"error": {"code": ..., "domain": ..., "userInfo": ...}} instead of a reply.
func serviceError(frame map[string]interface{}) error {
	errorDict, ok := frame["error"].(map[string]interface{})
	if !ok {
		return nil
	}
	domain, _ := errorDict["domain"].(string)
	description := ""
	if userInfo, ok := errorDict["userInfo"].(map[string]interface{}); ok {
		if localized, ok := userInfo["NSLocalizedDescription"].(string); ok {
			description = localized
		} else if debug, ok := userInfo["NSDebugDescription"].(string); ok {
			description = debug
		}
	}
	return &ServiceError{Domain: domain, Code: errorDict["code"], Description: description}
}

// snapshotOf returns the pasteboard snapshot of a PULL_REPLY, which lives under the
// "pasteboard" key.
func snapshotOf(pullReply map[string]interface{}) map[string]interface{} {
	if snapshot, ok := pullReply["pasteboard"].(map[string]interface{}); ok {
		return snapshot
	}
	return pullReply
}

// findText returns the plain-text type of the first item of the snapshot that offers
// one, and its bytes when the snapshot carries them inline (nil when promised).
func findText(snapshot map[string]interface{}) (textUTI string, inlineText []byte, found bool) {
	items, _ := snapshot["items"].([]interface{})
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]interface{})
		if !ok {
			continue
		}
		itemData, _ := item["data"].(map[string]interface{})
		offeredTypes := itemTypes(item, itemData)
		for _, uti := range textUTIs {
			if !offeredTypes[uti] {
				continue
			}
			if bytes, ok := itemDataBytes(itemData[uti], 0); ok {
				return uti, bytes, true
			}
			return uti, nil, true
		}
	}
	return "", nil, false
}

// itemTypes returns the set of type identifiers an item offers: its "types" list,
// and the keys of its data map in case the list is missing.
func itemTypes(item map[string]interface{}, itemData map[string]interface{}) map[string]bool {
	offeredTypes := map[string]bool{}
	if typeList, ok := item["types"].([]interface{}); ok {
		for _, rawType := range typeList {
			if uti, ok := rawType.(string); ok {
				offeredTypes[uti] = true
			}
		}
	}
	for uti := range itemData {
		offeredTypes[uti] = true
	}
	return offeredTypes
}

// itemDataBytes extracts the bytes of one representation. Inline data comes as
// {"data": <bytes>}, a promised representation as an empty dict. Nested dicts are
// searched too in case a state wrapper is added. Returns false for a promise.
func itemDataBytes(value interface{}, depth int) ([]byte, bool) {
	if depth > 3 {
		return nil, false
	}
	switch typed := value.(type) {
	case []byte:
		return typed, true
	case map[string]interface{}:
		if bytes, ok := typed["data"].([]byte); ok {
			return bytes, true
		}
		for _, key := range sortedKeys(typed) {
			if bytes, ok := itemDataBytes(typed[key], depth+1); ok {
				return bytes, true
			}
		}
	}
	return nil, false
}

// summarizeFrame describes the layout of a frame for the log: keys, value types,
// list lengths and byte sizes. Byte payloads, and strings under a "data" key, are
// never included because they are clipboard contents.
func summarizeFrame(frame map[string]interface{}) string {
	var builder strings.Builder
	summarizeValue(&builder, frame, "", 0)
	summary := builder.String()
	if len(summary) > maxFrameSummaryLength {
		summary = summary[:maxFrameSummaryLength] + "..."
	}
	return summary
}

func summarizeValue(builder *strings.Builder, value interface{}, key string, depth int) {
	if depth > 6 {
		builder.WriteString("…")
		return
	}
	switch typed := value.(type) {
	case nil:
		builder.WriteString("null")
	case []byte:
		fmt.Fprintf(builder, "bytes(%d)", len(typed))
	case string:
		if key == "data" || len(typed) > 80 {
			fmt.Fprintf(builder, "string(%d)", len(typed))
		} else {
			fmt.Fprintf(builder, "%q", typed)
		}
	case map[string]interface{}:
		builder.WriteString("{")
		for index, childKey := range sortedKeys(typed) {
			if index > 0 {
				builder.WriteString(", ")
			}
			builder.WriteString(childKey)
			builder.WriteString(": ")
			summarizeValue(builder, typed[childKey], childKey, depth+1)
		}
		builder.WriteString("}")
	case []interface{}:
		builder.WriteString("[")
		for index, element := range typed {
			if index > 0 {
				builder.WriteString(", ")
			}
			summarizeValue(builder, element, key, depth+1)
		}
		builder.WriteString("]")
	default:
		fmt.Fprintf(builder, "%v", typed)
	}
}

func sortedKeys(dict map[string]interface{}) []string {
	keys := make([]string, 0, len(dict))
	for key := range dict {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
