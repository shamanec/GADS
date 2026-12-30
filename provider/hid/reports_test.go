package hid

import (
	"bytes"
	"testing"
)

// TestBuildTouchscreenReport pins the 58-byte mainTouchscreen layout
// byte-for-byte: report id, constants, state, little-endian X/Y, the constant
// block, the pad byte, the 6-byte little-endian timestamp at offset 45, the
// flags field at 53, and the reserved zero runs. The timestamp and flags
// offsets come from a capture of Xcode's device hub — see
// buildTouchscreenFlagsReportTS.
func TestBuildTouchscreenReport(t *testing.T) {
	// ts = 0x123456789A -> 6-byte LE: 9A 78 56 34 12 00
	got := buildTouchscreenReportTS(stateContact, 0x1234, 0xABCD, 0x123456789A)

	want := []byte{
		0x09, 0x01, 0x05, 0xC2, // report id, constants, state=CONTACT
		0x34, 0x12, // X = 0x1234 LE
		0xCD, 0xAB, // Y = 0xABCD LE
		0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // 32 reserved
		0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
		0x02, 0x00, 0x00, 0x00, // constant block
		0x00,                               // pad
		0x9A, 0x78, 0x56, 0x34, 0x12, 0x00, // timestamp LE (bytes 45-50)
		0, 0, // reserved
		0x00, 0x00, // flags LE (bytes 53-54), unset
		0, 0, 0, // reserved
	}

	if len(got) != 58 {
		t.Fatalf("report length = %d, want 58", len(got))
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("touchscreen report mismatch:\n got=%x\nwant=%x", got, want)
	}
}

// TestBuildTouchscreenEdgeReport pins the flags field: an edge-origin contact
// differs from an ordinary one only in bytes 53-54.
func TestBuildTouchscreenEdgeReport(t *testing.T) {
	plain := buildTouchscreenReportTS(stateContact, 0x1234, 0xFFFF, 0x123456789A)
	// The bottom edge value is the one captured from Xcode's device hub
	edge := buildTouchscreenFlagsReportTS(stateContact, 0x1234, 0xFFFF, 0x123456789A, TouchEdgeFlags(EdgeBottom))

	if edge[53] != 0x20 || edge[54] != 0x04 {
		t.Fatalf("edge flags = %02x %02x, want 20 04", edge[53], edge[54])
	}
	plain[53], plain[54] = edge[53], edge[54]
	if !bytes.Equal(plain, edge) {
		t.Fatalf("edge report differs outside the flags field:\n got=%x\nwant=%x", edge, plain)
	}
}

// TestTouchEdgeFlags pins the edge in the high byte and the marker in the low one.
func TestTouchEdgeFlags(t *testing.T) {
	tests := []struct {
		edge ScreenEdge
		want uint16
	}{
		{EdgeTop, 0x0120},
		{EdgeLeft, 0x0220},
		{EdgeBottom, 0x0420},
		{EdgeRight, 0x0820},
	}
	for _, test := range tests {
		if got := TouchEdgeFlags(test.edge); got != test.want {
			t.Fatalf("TouchEdgeFlags(%d) = %#04x, want %#04x", test.edge, got, test.want)
		}
	}
}

// TestBuildDigitizerReport pins the 19-byte gesture/pointer layout:
// report id, little-endian signed int32 X/Y, the reserved zero pair, the 6-byte
// little-endian timestamp, and the trailing reserved pair.
func TestBuildDigitizerReport(t *testing.T) {
	// ts = 0x123456789A -> 6-byte LE: 9A 78 56 34 12 00
	got := buildDigitizerReportTS(0x12345678, -2, 0x123456789A)

	want := []byte{
		0x13,                   // report id
		0x78, 0x56, 0x34, 0x12, // X = 0x12345678 LE
		0xFE, 0xFF, 0xFF, 0xFF, // Y = -2 (int32 LE)
		0x00, 0x00, // reserved
		0x9A, 0x78, 0x56, 0x34, 0x12, 0x00, // timestamp LE
		0x00, 0x00, // reserved
	}

	if len(got) != 19 {
		t.Fatalf("report length = %d, want 19", len(got))
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("digitizer report mismatch:\n got=%x\nwant=%x", got, want)
	}
}

// TestBuildKeyboardReport pins the 39-byte keyboard layout: report
// id, the 240-bit usage bitmap (bit u%8 of byte 1+u/8), the 6-byte LE timestamp,
// and the trailing reserved pair. Holds 'a' (0x04) and Left-Shift (0xE1).
func TestBuildKeyboardReport(t *testing.T) {
	got := buildKeyboardReportTS([]byte{0x04, keyLeftShift}, 0x123456789A)

	want := make([]byte, 39)
	want[0] = 0x01
	want[1] = 0x10  // usage 0x04 -> byte 1, bit 4
	want[29] = 0x02 // usage 0xE1 (225) -> byte 1+28=29, bit 1
	want[31], want[32], want[33], want[34], want[35], want[36] = 0x9A, 0x78, 0x56, 0x34, 0x12, 0x00

	if len(got) != 39 {
		t.Fatalf("report length = %d, want 39", len(got))
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("keyboard report mismatch:\n got=%x\nwant=%x", got, want)
	}
}

func TestASCIIMap(t *testing.T) {
	cases := []struct {
		ch    rune
		usage byte
		shift bool
	}{
		{'a', 0x04, false},
		{'A', 0x04, true},
		{'z', 0x1D, false},
		{'1', 0x1E, false},
		{'!', 0x1E, true},
		{')', 0x27, true},
		{' ', 0x2C, false},
		{'\n', 0x28, false},
		{'?', 0x38, true},
		{'_', 0x2D, true},
	}
	for _, c := range cases {
		k, ok := asciiToHID[c.ch]
		if !ok {
			t.Errorf("asciiToHID[%q] missing", string(c.ch))
			continue
		}
		if k.usage != c.usage || k.shift != c.shift {
			t.Errorf("asciiToHID[%q] = {%#x, %v}, want {%#x, %v}", string(c.ch), k.usage, k.shift, c.usage, c.shift)
		}
	}
	if _, ok := asciiToHID['é']; ok {
		t.Errorf("asciiToHID should not contain non-ASCII 'é'")
	}
}

func TestParseChord(t *testing.T) {
	ok := []struct {
		chord string
		want  []byte
	}{
		{"enter", []byte{0x28}},
		{"return", []byte{0x28}},
		{"backspace", []byte{0x2A}},
		{"delete", []byte{0x2A}},
		{"esc", []byte{0x29}},
		{"up", []byte{0x52}},
		{"f5", []byte{0x3E}},
		{"cmd+a", []byte{0xE3, 0x04}},
		{"cmd+v", []byte{0xE3, 0x19}},
		{"cmd+shift+a", []byte{0xE3, 0xE1, 0x04}},
		{"cmd+?", []byte{0xE3, keyLeftShift, 0x38}}, // '?' implies shift
		{"0x2a", []byte{0x2A}},
		{"CMD+A", []byte{0xE3, keyLeftShift, 0x04}}, // 'A' implies shift
	}
	for _, c := range ok {
		got, err := ParseChord(c.chord)
		if err != nil {
			t.Errorf("ParseChord(%q) error: %v", c.chord, err)
			continue
		}
		if !bytes.Equal(got, c.want) {
			t.Errorf("ParseChord(%q) = %#x, want %#x", c.chord, got, c.want)
		}
	}

	for _, bad := range []string{"", "frobnicate", "cmd+nope", "ctrl+", "hyper+a"} {
		if _, err := ParseChord(bad); err == nil {
			t.Errorf("ParseChord(%q) expected error, got nil", bad)
		}
	}
}

func TestNormalize(t *testing.T) {
	cases := []struct {
		px, screen int
		want       uint16
	}{
		{0, 375, 0},        // left/top edge
		{375, 375, 65535},  // right/bottom edge
		{187, 375, 32680},  // ~center of a 375pt-wide screen (rounded)
		{333, 667, 32718},  // ~center of a 667pt-tall screen (rounded)
		{-10, 375, 0},      // clamped below
		{1000, 375, 65535}, // clamped above
		{100, 0, 0},        // guard against zero screen
	}
	for _, c := range cases {
		if got := Normalize(c.px, c.screen); got != c.want {
			t.Errorf("Normalize(%d, %d) = %d, want %d", c.px, c.screen, got, c.want)
		}
	}
}

func TestBuildTouchscreenReportReleaseState(t *testing.T) {
	got := buildTouchscreenReportTS(stateRelease, 0, 0, 0)
	if got[3] != 0x02 {
		t.Fatalf("release state byte = %#x, want 0x02", got[3])
	}
}
