package hid

import (
	"fmt"
	"time"

	"github.com/danielpaulus/go-ios/ios"
	"github.com/danielpaulus/go-ios/ios/golog"
)

// IndigoServiceName is the RemoteXPC service for generic HID events. Only the
// hardware-button path is implemented; unlike touch/keyboard it needs no media
// stream.
const IndigoServiceName = "com.apple.coredevice.hid.indigo"

// buttonFeatureIdentifier tags every IndigoButtonEvent.
const buttonFeatureIdentifier = "com.apple.coredevice.feature.remote.hid.button"

// flushDelay is held after the final fire-and-forget report before the channel
// is closed, so the connection FIN doesn't race the last enqueued body and drop
// it.
const flushDelay = 100 * time.Millisecond

// xpcConn is the subset of *xpc.Connection used by this package, extracted so
// the HID logic can be exercised with a fake in unit tests. ReceiveOnServerClientStream
// is used by the reply-expecting UniversalHIDService calls (createService).
type xpcConn interface {
	Send(data map[string]interface{}, flags ...uint32) error
	ReceiveOnServerClientStream() (map[string]interface{}, error)
	Close() error
}

// Indigo is a connection to the IndigoHIDService for hardware-button input. It
// is not safe for concurrent use.
type Indigo struct {
	conn   xpcConn
	device ios.DeviceEntry
}

// NewIndigo connects to the IndigoHIDService on the device. Requires a running
// tunnel (iOS 17+).
func NewIndigo(device ios.DeviceEntry) (*Indigo, error) {
	conn, err := ios.ConnectToXpcServiceTunnelIface(device, IndigoServiceName)
	if err != nil {
		return nil, fmt.Errorf("NewIndigo: failed to connect to indigo hid service: %w", err)
	}
	return &Indigo{conn: conn, device: device}, nil
}

// Close closes the underlying connection.
func (i *Indigo) Close() error {
	return i.conn.Close()
}

// SendButton dispatches a single IndigoButtonEvent: a state change for one
// HID usage. It is fire-and-forget (no reply). state is one of ButtonStateDown,
// ButtonStateUp or ButtonStateCanceled. The page/code/state values
// are sent as XPC uint64 — passing them as Go uint64 makes the encoder emit the
// required width.
func (i *Indigo) SendButton(page, code, state uint64) error {
	req := map[string]interface{}{
		"messageType": "IndigoButtonEvent",
		"payload": map[string]interface{}{
			"state":     state,
			"usagePage": page,
			"usageCode": code,
		},
		"featureIdentifier": buttonFeatureIdentifier,
	}
	golog.Debug("sending indigo button event", "module", logModule,
		"udid", i.device.Properties.SerialNumber,
		"usagePage", page, "usageCode", code, "state", state)
	if err := i.conn.Send(req); err != nil {
		return fmt.Errorf("SendButton: failed to send button event: %w", err)
	}
	return nil
}

// Press presses then releases a button: DOWN, hold, UP, then a short flush
// delay before the caller closes the connection so the UP report isn't dropped.
func (i *Indigo) Press(page, code uint64, hold time.Duration) error {
	if err := i.SendButton(page, code, ButtonStateDown); err != nil {
		return err
	}
	time.Sleep(hold)
	if err := i.SendButton(page, code, ButtonStateUp); err != nil {
		return err
	}
	time.Sleep(flushDelay)
	return nil
}

// PressNamed presses a named hardware button (see NamedButtons) using its
// recommended hold duration.
func (i *Indigo) PressNamed(name string) error {
	b, ok := NamedButtons[name]
	if !ok {
		return fmt.Errorf("PressNamed: unknown button %q (known: %v)", name, ButtonNames())
	}
	return i.Press(b.Page, b.Code, b.Hold)
}
