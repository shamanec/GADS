package hid

import (
	"time"

	"github.com/danielpaulus/go-ios/ios"
)

// Session is a touch/keyboard session: a UniversalHIDService connection to send
// HID reports through. Open it, send gestures, then Close it.
//
// Requires a running tunnel (iOS 17+). It works over both kernel and userspace
// tunnels, since the reports travel over RemoteXPC.
type Session struct {
	hid        *Universal
	device     ios.DeviceEntry
	keyboardID uint64 // 0 until the virtual keyboard is registered (see Type)
}

// OpenSession opens a UniversalHIDService connection for touch/keyboard input.
// The caller must Close the returned Session. Batch multiple gestures in one
// Session rather than opening one per gesture.
func OpenSession(device ios.DeviceEntry) (*Session, error) {
	u, err := NewUniversal(device)
	if err != nil {
		return nil, err
	}
	return &Session{hid: u, device: device}, nil
}

// Close flushes the last report and closes the HID connection. A short flush
// delay before closing keeps the connection FIN from racing the final
// fire-and-forget report.
func (s *Session) Close() error {
	time.Sleep(flushDelay)
	return s.hid.Close()
}
