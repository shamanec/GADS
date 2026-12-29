package hid

import (
	"fmt"
	"time"

	"github.com/danielpaulus/go-ios/ios"
	"github.com/danielpaulus/go-ios/ios/golog"
	"github.com/danielpaulus/go-ios/ios/xpc"
)

// UniversalServiceName is the RemoteXPC service that drives the device's
// registered HID surfaces (touch, keyboard). On the iOS versions this path
// supports (18+, see hidControlUsable in provider/devices) reports are dispatched as real input without
// any surface authentication.
const UniversalServiceName = "com.apple.coredevice.hid.universalhidservice"

// universalFeatureIdentifier tags every UniversalHIDService message.
const universalFeatureIdentifier = "com.apple.coredevice.feature.remote.universalhidservice"

// Universal is a connection to the UniversalHIDService. It is not safe for
// concurrent use.
type Universal struct {
	conn   xpcConn
	device ios.DeviceEntry
}

// NewUniversal connects to the UniversalHIDService on the device. Requires a
// running tunnel (iOS 17+). Use OpenSession rather than calling this directly
// for touch input.
func NewUniversal(device ios.DeviceEntry) (*Universal, error) {
	conn, err := ios.ConnectToXpcServiceTunnelIface(device, UniversalServiceName)
	if err != nil {
		return nil, fmt.Errorf("NewUniversal: failed to connect to universal hid service: %w", err)
	}
	return &Universal{conn: conn, device: device}, nil
}

// Close closes the underlying connection.
func (u *Universal) Close() error {
	return u.conn.Close()
}

// SendReport delivers a raw HID report to one of the device's HID surfaces,
// addressed by its _ServiceID. Fire-and-forget. The report's layout
// is surface-specific; the first byte is the HID report ID.
func (u *Universal) SendReport(serviceID uint64, report []byte) error {
	req := map[string]interface{}{
		"featureIdentifier": universalFeatureIdentifier,
		"messageType":       "Request",
		"payload": map[string]interface{}{
			"send": map[string]interface{}{
				"_0": report,
				"_1": serviceID,
			},
		},
	}
	golog.Debug("sending hid report", "module", logModule, "udid", u.device.Properties.SerialNumber,
		"serviceID", serviceID, "reportID", report[0], "len", len(report))
	if err := u.conn.Send(req); err != nil {
		return fmt.Errorf("SendReport: failed to send report: %w", err)
	}
	return nil
}

// SendTouchscreen sends a single mainTouchscreen sample. state is
// stateContact or stateRelease; x/y are normalized 0..65535 across the display.
func (u *Universal) SendTouchscreen(state byte, x, y uint16, serviceID uint64) error {
	return u.SendReport(serviceID, buildTouchscreenReport(state, x, y))
}

// SendTouchscreenFlags is SendTouchscreen with the report's trailing flags field
// set — see TouchEdgeOrigin.
func (u *Universal) SendTouchscreenFlags(state byte, x, y uint16, serviceID uint64, flags uint16) error {
	return u.SendReport(serviceID, buildTouchscreenFlagsReportTS(state, x, y, timestamp48(), flags))
}

// SendMultitouch sends a single mainTouchscreen sample carrying several fingers.
// Every finger that is down must be in each sample - see Contact.
func (u *Universal) SendMultitouch(contacts []Contact, serviceID uint64) error {
	report, err := buildMultitouchReportTS(contacts, timestamp48())
	if err != nil {
		return fmt.Errorf("SendMultitouch: %w", err)
	}
	return u.SendReport(serviceID, report)
}

// ResetGestureState tells dtuhidd to drop whatever in-flight gesture state it
// is holding for a surface. Xcode's device hub sends one per surface at the end
// of every interaction; without it the recognizers stay armed after the last
// contact lifts, and the device visibly stutters against real finger input for
// several seconds afterwards. Fire-and-forget, like SendReport.
func (u *Universal) ResetGestureState(serviceID uint64) error {
	req := map[string]interface{}{
		"featureIdentifier": universalFeatureIdentifier,
		"messageType":       "Request",
		"payload": map[string]interface{}{
			"resetGestureState": map[string]interface{}{"_0": serviceID},
		},
	}
	golog.Debug("resetting hid gesture state", "module", logModule,
		"udid", u.device.Properties.SerialNumber, "serviceID", serviceID)
	if err := u.conn.Send(req); err != nil {
		return fmt.Errorf("ResetGestureState: failed to send: %w", err)
	}
	return nil
}

// SendDigitizer sends a single gesture/pointer sample to the given
// surface. x/y are signed pointer coordinates.
func (u *Universal) SendDigitizer(x, y int32, serviceID uint64) error {
	return u.SendReport(serviceID, buildDigitizerReport(x, y))
}

// SendKeyboard sends a single virtual-keyboard report carrying the full set of
// currently-held usages. Call with no usages to release all keys.
func (u *Universal) SendKeyboard(serviceID uint64, usages ...byte) error {
	return u.SendReport(serviceID, buildKeyboardReport(usages))
}

// Default identity for the host-registered virtual keyboard. The
// service id's high bit-32 marks it as session-specific, matching the macOS
// Universal Control convention.
const (
	keyboardServiceID uint64 = 0x100002001
	keyboardVendorID  int64  = 0x05AC // Apple Inc. USB vendor ID
	keyboardProductID int64  = 0x0250
	keyboardProduct          = "go-ios virtual keyboard"
	keyboardMaker            = "go-ios"
)

// requestTimeout bounds reply-expecting UniversalHIDService calls.
const requestTimeout = 10 * time.Second

// CreateKeyboardService registers a host-side virtual keyboard with dtuhidd and
// returns the _ServiceID to address reports to. Every leaf in the storage block
// is wrapped in a one-key Swift-Codable type envelope, with the exact
// int64/uint64 widths the decoder requires.
func (u *Universal) CreateKeyboardService() (uint64, error) {
	const (
		usage     = int64(6) // Keyboard
		usagePage = int64(1) // Generic Desktop
	)

	// _CoreDevice_codablePropertyStorage: every value is {<type-tag>: <value>}.
	storage := map[string]interface{}{
		"Manufacturer":     map[string]interface{}{"string": keyboardMaker},
		"Product":          map[string]interface{}{"string": keyboardProduct},
		"ProductID":        map[string]interface{}{"int": keyboardProductID},
		"VendorID":         map[string]interface{}{"int": keyboardVendorID},
		"PrimaryUsage":     map[string]interface{}{"int": usage},
		"PrimaryUsagePage": map[string]interface{}{"int": usagePage},
		"DeviceUsagePairs": map[string]interface{}{"array": []interface{}{
			map[string]interface{}{"dictionary": map[string]interface{}{
				"DeviceUsage":     map[string]interface{}{"int": usage},
				"DeviceUsagePage": map[string]interface{}{"int": usagePage},
			}},
		}},
		"Transport":                      map[string]interface{}{"string": "USB"},
		"ReportDescriptor":               map[string]interface{}{"data": keyboardReportDescriptor},
		"UniversalControlVirtualService": map[string]interface{}{"bool": true},
		"_ServiceID":                     map[string]interface{}{"uint": keyboardServiceID},
	}

	req := map[string]interface{}{
		"featureIdentifier": universalFeatureIdentifier,
		"messageType":       "Request",
		"payload": map[string]interface{}{
			"createService": map[string]interface{}{
				"_0": map[string]interface{}{
					"DeviceUsagePairs": []interface{}{
						map[string]interface{}{"DeviceUsage": usage, "DeviceUsagePage": usagePage},
					},
					"PrimaryUsage":                       uint64(6),
					"PrimaryUsagePage":                   uint64(1),
					"Product":                            keyboardProduct,
					"ProductID":                          keyboardProductID,
					"VendorID":                           keyboardVendorID,
					"_CoreDevice_codablePropertyStorage": storage,
					"_ServiceID":                         keyboardServiceID,
				},
			},
		},
	}

	golog.Debug("registering virtual keyboard", "module", logModule, "udid", u.device.Properties.SerialNumber, "serviceID", keyboardServiceID)
	reply, err := u.sendReceive(req)
	if err != nil {
		return 0, fmt.Errorf("CreateKeyboardService: %w", err)
	}
	if id, ok := asUint64(reply["serviceID"]); ok {
		return id, nil
	}
	return keyboardServiceID, nil
}

// asUint64 reads a value the XPC decoder may have produced as uint64 or int64.
func asUint64(v interface{}) (uint64, bool) {
	switch n := v.(type) {
	case uint64:
		return n, true
	case int64:
		return uint64(n), true
	default:
		return 0, false
	}
}

// sendReceive sends a request expecting a reply, skipping empty control frames
// and bounding the wait. Mirrors the pasteboard client: a wedged daemon never
// replies and the blocking read can't be cancelled, so on timeout the connection
// is closed to unblock the reader goroutine.
func (u *Universal) sendReceive(request map[string]interface{}) (map[string]interface{}, error) {
	if err := u.conn.Send(request, xpc.HeartbeatRequestFlag); err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}

	type result struct {
		reply map[string]interface{}
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		for {
			reply, err := u.conn.ReceiveOnServerClientStream()
			if err != nil {
				ch <- result{nil, err}
				return
			}
			if len(reply) == 0 {
				continue
			}
			ch <- result{reply, nil}
			return
		}
	}()

	timer := time.NewTimer(requestTimeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.reply, r.err
	case <-timer.C:
		_ = u.conn.Close()
		return nil, fmt.Errorf("timed out after %s waiting for the universal hid service; it may be wedged - reboot the device", requestTimeout)
	}
}
