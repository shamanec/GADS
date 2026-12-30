package hid

import (
	"encoding/binary"
	"fmt"
	"time"
)

// HID report IDs and touchscreen states.
const (
	touchscreenReportID = 0x09
	digitizerReportID   = 0x13
	keyboardReportID    = 0x01

	stateContact byte = 0xC2 // a touch sample is in contact at this position
	stateRelease byte = 0x02 // lift the contact
)

// Known static HID surface _ServiceIDs.
const (
	surfaceMainTouchscreen uint64 = 257  // 0x101 — true digitizer, 58-byte report
	surfaceGesture         uint64 = 1281 // 0x501 — trackpad-style pointer, 19-byte report
)

// monoStart anchors the report timestamp to a monotonic clock reading.
var monoStart = time.Now()

// machTicksPerNanosecond expresses the report clock. Reports carry a
// mach_absolute_time-style counter, which on every device this path supports
// runs at 24MHz (the mach timebase is 125/3, i.e. ns = ticks*125/3). Sending
// nanoseconds instead — as this code used to — inflates every inter-sample
// delta by ~41.7x, so a drag iOS should read as a flick reads as a crawl and
// the recognizer computes no velocity from it. Deltas are all that matter, so a
// session-relative counter at the right *rate* is sufficient; it does not have
// to agree with the device's absolute uptime.
const (
	machTicksNumerator   = 3
	machTicksDenominator = 125
)

// timestamp48 returns a 48-bit monotonic timestamp in report clock ticks.
func timestamp48() uint64 {
	ns := uint64(time.Since(monoStart).Nanoseconds())
	return (ns * machTicksNumerator / machTicksDenominator) & ((1 << 48) - 1)
}

// Normalize converts a pixel (or point) coordinate within a screen of the given
// size to the 16-bit normalized touch space (0..65535) the touchscreen surface
// expects. Because it's a ratio, the screen size can be given in
// pixels or in logical points (e.g. 375x667) as long as the coordinate uses the
// same space. The result is rounded and clamped to the screen bounds.
func Normalize(px, screen int) uint16 {
	if screen <= 0 {
		return 0
	}
	if px < 0 {
		px = 0
	}
	if px > screen {
		px = screen
	}
	return uint16((px*65535 + screen/2) / screen)
}

// putUint48LE writes the low 48 bits of v as 6 little-endian bytes into dst.
func putUint48LE(dst []byte, v uint64) {
	_ = dst[5] // bounds check hint
	dst[0] = byte(v)
	dst[1] = byte(v >> 8)
	dst[2] = byte(v >> 16)
	dst[3] = byte(v >> 24)
	dst[4] = byte(v >> 32)
	dst[5] = byte(v >> 40)
}

// ScreenEdge names the screen edge an edge-origin contact stream began on. The
// values are those of UIRectEdge.
type ScreenEdge byte

const (
	EdgeTop    ScreenEdge = 1 << 0
	EdgeLeft   ScreenEdge = 1 << 1
	EdgeBottom ScreenEdge = 1 << 2
	EdgeRight  ScreenEdge = 1 << 3
)

// touchEdgeOriginMarker is the low byte of the flags of an edge-origin contact.
const touchEdgeOriginMarker = 0x20

// TouchEdgeFlags returns the flags field of a contact stream that began on the
// given screen edge. Without them SpringBoard's system-shell gestures (Control
// Center, Notification Center) do not commit, which is why an edge pull could be
// seen starting and then snapping back.
//
// Xcode's device hub sets 0x0420 — and only it — on the reports of a
// mirror-window drag that starts at y=65535, and leaves the field zero for
// ordinary touches in the same session (decoded from a capture on iOS 27). The
// high byte, 0x04, is UIRectEdgeBottom, so it is read as the edge and the low
// byte as the edge-origin marker. Verified on an iPhone 11: a pull from the top
// edge sent with the bottom value does not even start, sent with the top value
// (0x0120) it opens Control Center.
func TouchEdgeFlags(edge ScreenEdge) uint16 {
	return uint16(edge)<<8 | touchEdgeOriginMarker
}

// buildTouchscreenReport builds a 58-byte mainTouchscreen report (report ID
// 0x09) at the given normalized coordinates with a fresh timestamp.
// state is stateContact or stateRelease.
func buildTouchscreenReport(state byte, x, y uint16) []byte {
	return buildTouchscreenReportTS(state, x, y, timestamp48())
}

// buildTouchscreenReportTS is buildTouchscreenReport with an explicit timestamp,
// for deterministic testing.
func buildTouchscreenReportTS(state byte, x, y uint16, ts uint64) []byte {
	return buildTouchscreenFlagsReportTS(state, x, y, ts, 0)
}

// buildTouchscreenFlagsReportTS is buildTouchscreenReportTS with the trailing
// flags field set — see TouchEdgeFlags.
//
// Two field positions here come from a capture of Xcode's device hub rather
// than from the earlier reverse-engineering, which had both a byte late: the
// timestamp occupies bytes 45-50 (byte 44 is a pad that is always zero), and
// the flags sit at bytes 53-54. Writing the timestamp at 44 shifts it a byte
// down, so the device reads it divided by 256 and sees a gesture 256x quicker
// than it was.
func buildTouchscreenFlagsReportTS(state byte, x, y uint16, ts uint64, flags uint16) []byte {
	r := make([]byte, 58)
	r[0] = touchscreenReportID
	r[1] = 0x01
	r[2] = 0x05
	r[3] = state
	binary.LittleEndian.PutUint16(r[4:], x)
	binary.LittleEndian.PutUint16(r[6:], y)
	// r[8:40] reserved (32 zero bytes)
	r[40] = 0x02 // constant block [0x02,0,0,0]
	// r[44] pad
	putUint48LE(r[45:], ts)
	// r[51:53] reserved
	binary.LittleEndian.PutUint16(r[53:], flags)
	// r[55:58] reserved
	return r
}

// The touchscreen report has room for several fingers at once: byte 1 says how many
// contacts the report carries, byte 2 how many it can carry, and from byte 3 each
// contact takes 5 bytes - a state byte, then x and y. The one-finger reports above are
// the same layout with a single contact in the first slot.
const (
	touchscreenMaxContacts    = 5
	touchscreenContactsOffset = 3
	touchscreenContactSize    = 5
	// contactTouchingBits are set in the state byte of a contact that is down. The low
	// bits of the state byte are the identity of the finger.
	contactTouchingBits byte = 0xC0
)

// Contact is one finger in a multi-finger touchscreen report.
type Contact struct {
	// Identity tells the fingers of a gesture apart, 0..4. A finger keeps its identity
	// from the frame it goes down in to the frame that lifts it.
	Identity byte
	// Touching is false in the one frame that lifts the finger.
	Touching bool
	// X and Y are normalized 0..65535 across the display.
	X, Y uint16
}

// buildMultitouchReportTS builds a mainTouchscreen report carrying several contacts.
// Every finger that is down must be in each frame. To lift a finger it is included
// once more with Touching false and the identity its active frames used.
func buildMultitouchReportTS(contacts []Contact, ts uint64) ([]byte, error) {
	if len(contacts) == 0 || len(contacts) > touchscreenMaxContacts {
		return nil, fmt.Errorf("a touchscreen report carries 1 to %d contacts, got %d", touchscreenMaxContacts, len(contacts))
	}
	usedIdentities := [touchscreenMaxContacts]bool{}
	for _, contact := range contacts {
		if contact.Identity >= touchscreenMaxContacts {
			return nil, fmt.Errorf("contact identity %d is out of range, the highest is %d", contact.Identity, touchscreenMaxContacts-1)
		}
		if usedIdentities[contact.Identity] {
			return nil, fmt.Errorf("contact identity %d is used twice in one report", contact.Identity)
		}
		usedIdentities[contact.Identity] = true
	}

	// The single-contact builder writes the parts every touchscreen report shares:
	// the constant block and the timestamp. Its contact is overwritten below.
	r := buildTouchscreenFlagsReportTS(0, 0, 0, ts, 0)
	r[1] = byte(len(contacts))
	r[2] = touchscreenMaxContacts
	for slot, contact := range contacts {
		state := contact.Identity
		if contact.Touching {
			state |= contactTouchingBits
		}
		offset := touchscreenContactsOffset + slot*touchscreenContactSize
		r[offset] = state
		binary.LittleEndian.PutUint16(r[offset+1:], contact.X)
		binary.LittleEndian.PutUint16(r[offset+3:], contact.Y)
	}
	return r, nil
}

// buildDigitizerReport builds a 19-byte gesture/pointer report (report ID 0x13)
// at the given signed pointer coordinates with a fresh timestamp.
func buildDigitizerReport(x, y int32) []byte {
	return buildDigitizerReportTS(x, y, timestamp48())
}

// buildDigitizerReportTS is buildDigitizerReport with an explicit timestamp, for
// deterministic testing.
func buildDigitizerReportTS(x, y int32, ts uint64) []byte {
	r := make([]byte, 19)
	r[0] = digitizerReportID
	binary.LittleEndian.PutUint32(r[1:], uint32(x))
	binary.LittleEndian.PutUint32(r[5:], uint32(y))
	// r[9:11] reserved (2 zero bytes)
	putUint48LE(r[11:], ts)
	// r[17:19] reserved (2 zero bytes)
	return r
}

// buildKeyboardReport builds a 39-byte virtual-keyboard report (report ID 0x01)
// from the full set of currently-held HID keyboard usages, with a fresh
// timestamp. The report is stateful/delta-less: every report carries
// all held keys, so an empty set releases everything. Usages ≥ 240 are dropped.
func buildKeyboardReport(usages []byte) []byte {
	return buildKeyboardReportTS(usages, timestamp48())
}

// buildKeyboardReportTS is buildKeyboardReport with an explicit timestamp, for
// deterministic testing.
func buildKeyboardReportTS(usages []byte, ts uint64) []byte {
	r := make([]byte, 39)
	r[0] = keyboardReportID
	for _, u := range usages {
		if u < 240 {
			r[1+int(u)/8] |= 1 << (u % 8)
		}
	}
	putUint48LE(r[31:], ts)
	// r[37:39] reserved (2 zero bytes)
	return r
}
