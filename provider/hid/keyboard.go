package hid

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// keyLeftShift is the HID usage for Left-Shift, added to the held set for
// characters that require it on a US layout.
const keyLeftShift = 0xE1

// Per-character typing delays: hold the key briefly, then release and
// pause before the next character so the device's keyboard stack registers each
// keystroke.
const (
	charDelay  = 40 * time.Millisecond
	interDelay = 20 * time.Millisecond
)

// modifierSettle is the gap after pressing modifiers alone before the key is
// added. The device latches modifier state on its own report; sending a modifier
// and the key in the same report leaves the modifier unapplied (e.g. Shift+5
// types "5", Cmd+A types "a"), so modifiers are asserted first.
const modifierSettle = 15 * time.Millisecond

// keyHold is how long a named key / chord stays pressed before release. A touch
// longer than charDelay so modifiers in a chord are reliably seen together.
const keyHold = 60 * time.Millisecond

// namedKeys maps friendly names to HID keyboard usages for keys that
// have no printable character. "delete"/"backspace" map to Backspace (0x2A),
// which is the delete-backward users want on iOS.
var namedKeys = map[string]byte{
	"enter": 0x28, "return": 0x28,
	"tab":       0x2B,
	"backspace": 0x2A, "delete": 0x2A, "del": 0x2A, "bksp": 0x2A,
	"esc": 0x29, "escape": 0x29,
	"space":    0x2C,
	"up":       0x52,
	"down":     0x51,
	"left":     0x50,
	"right":    0x4F,
	"capslock": 0x39,
	"f1":       0x3A, "f2": 0x3B, "f3": 0x3C, "f4": 0x3D, "f5": 0x3E, "f6": 0x3F,
	"f7": 0x40, "f8": 0x41, "f9": 0x42, "f10": 0x43, "f11": 0x44, "f12": 0x45,
}

// modifierKeys maps modifier names to their HID usages (left-hand variants).
var modifierKeys = map[string]byte{
	"cmd": 0xE3, "command": 0xE3, "gui": 0xE3, "win": 0xE3, "meta": 0xE3, "super": 0xE3,
	"ctrl": 0xE0, "control": 0xE0,
	"alt": 0xE2, "option": 0xE2, "opt": 0xE2,
	"shift": 0xE1,
}

// ParseChord parses a key chord like "enter", "cmd+a", "cmd+shift+v" or "0x2a"
// into the set of HID usages to hold simultaneously (modifiers first, then the
// key). The final token is the key — a named key, a single printable character,
// or a raw "0x.." usage; preceding tokens are modifiers. A character that needs
// Shift on a US layout (e.g. "?") adds Shift automatically.
func ParseChord(chord string) ([]byte, error) {
	parts := strings.Split(chord, "+")
	last := strings.TrimSpace(parts[len(parts)-1])
	if last == "" {
		return nil, fmt.Errorf("empty key chord %q", chord)
	}

	var usages []byte
	for _, p := range parts[:len(parts)-1] {
		m, ok := modifierKeys[strings.ToLower(strings.TrimSpace(p))]
		if !ok {
			return nil, fmt.Errorf("unknown modifier %q in %q", strings.TrimSpace(p), chord)
		}
		usages = append(usages, m)
	}

	usage, shift, err := resolveKeyToken(last)
	if err != nil {
		return nil, fmt.Errorf("%w (in %q)", err, chord)
	}
	if shift && !containsByte(usages, keyLeftShift) {
		usages = append(usages, keyLeftShift)
	}
	return append(usages, usage), nil
}

// resolveKeyToken resolves the key part of a chord to a usage, reporting whether
// it implies Shift.
func resolveKeyToken(tok string) (usage byte, shift bool, err error) {
	if u, ok := namedKeys[strings.ToLower(tok)]; ok {
		return u, false, nil
	}
	if len(tok) > 2 && (tok[:2] == "0x" || tok[:2] == "0X") {
		v, e := strconv.ParseUint(tok[2:], 16, 8)
		if e != nil {
			return 0, false, fmt.Errorf("invalid hex usage %q", tok)
		}
		return byte(v), false, nil
	}
	if r := []rune(tok); len(r) == 1 {
		if k, ok := asciiToHID[r[0]]; ok {
			return k.usage, k.shift, nil
		}
	}
	return 0, false, fmt.Errorf("unknown key %q", tok)
}

func containsByte(s []byte, b byte) bool {
	for _, v := range s {
		if v == b {
			return true
		}
	}
	return false
}

// PressKeys presses a single named key or chord (e.g. Backspace, or Cmd+V):
// modifiers are asserted first, then the key is added, held, and everything
// released. Registers the keyboard surface on first use. Must be called within
// an open Session.
func (s *Session) PressKeys(usages ...byte) error {
	if err := s.ensureKeyboard(); err != nil {
		return fmt.Errorf("PressKeys: failed to register keyboard: %w", err)
	}
	if err := s.pressUsages(usages, keyHold); err != nil {
		return fmt.Errorf("PressKeys: %w", err)
	}
	return nil
}

// pressUsages presses a set of usages with the modifier latched first: it sends
// a report with just the modifiers, settles, then a report with modifiers + the
// remaining keys, holds, and finally releases everything. Sending a modifier and
// key in one report leaves the modifier unapplied on this device.
func (s *Session) pressUsages(usages []byte, hold time.Duration) error {
	mods, keys := splitModifiers(usages)
	if len(mods) > 0 && len(keys) > 0 {
		if err := s.hid.SendKeyboard(s.keyboardID, mods...); err != nil {
			return err
		}
		time.Sleep(modifierSettle)
	}
	if err := s.hid.SendKeyboard(s.keyboardID, usages...); err != nil {
		return err
	}
	time.Sleep(hold)
	return s.hid.SendKeyboard(s.keyboardID) // release all
}

// splitModifiers partitions usages into modifier usages (0xE0–0xE7) and the rest.
func splitModifiers(usages []byte) (mods, keys []byte) {
	for _, u := range usages {
		if u >= 0xE0 && u <= 0xE7 {
			mods = append(mods, u)
		} else {
			keys = append(keys, u)
		}
	}
	return mods, keys
}

// keyboardReportDescriptor is the Generic-Desktop Keyboard HID descriptor sent
// when registering the virtual keyboard. Its only job is to mark the surface as
// a keyboard (so iOS hides the on-screen software keyboard); the bitmap reports
// we actually send diverge from it, which dtuhidd tolerates. Standard
// Generic-Desktop Keyboard descriptor; copy verbatim.
var keyboardReportDescriptor = []byte{
	0x05, 0x01, // Usage Page (Generic Desktop)
	0x09, 0x06, // Usage (Keyboard)
	0xA1, 0x01, // Collection (Application)
	0x05, 0x07, // Usage Page (Keyboard)
	0x19, 0xE0, 0x29, 0xE7, // Usage Min/Max -> 8 modifier keys
	0x15, 0x00, 0x25, 0x01,
	0x95, 0x08, 0x75, 0x01, 0x81, 0x02, // 8-bit modifier byte
	0x95, 0x01, 0x75, 0x08, 0x81, 0x01, // 8-bit reserved
	0x05, 0x07, 0x19, 0x00, 0x29, 0xFF,
	0x15, 0x00, 0x26, 0xFF, 0x00,
	0x95, 0x06, 0x75, 0x08, 0x81, 0x00, // 6-key array
	0x05, 0x08, 0x19, 0x01, 0x29, 0x05,
	0x15, 0x00, 0x25, 0x01,
	0x95, 0x05, 0x75, 0x01, 0x91, 0x02, // LED output
	0x95, 0x01, 0x75, 0x03, 0x91, 0x01, // 3 padding bits
	0xC0,
}

// keyStroke is the physical key (HID usage) plus whether Shift is held to
// produce a character.
type keyStroke struct {
	usage byte
	shift bool
}

// asciiToHID maps a printable US-ASCII character to the key that produces it.
// HID reports carry physical-key usages mapped through the device's active
// layout, so only printable US-ASCII is reachable; arbitrary Unicode must go
// through the pasteboard instead.
var asciiToHID = buildASCIIMap()

func buildASCIIMap() map[rune]keyStroke {
	m := make(map[rune]keyStroke)
	for i, ch := range "abcdefghijklmnopqrstuvwxyz" {
		u := byte(0x04 + i)
		m[ch] = keyStroke{u, false}
		m[unicode.ToUpper(ch)] = keyStroke{u, true}
	}
	for i, ch := range "1234567890" {
		m[ch] = keyStroke{byte(0x1E + i), false}
	}
	// Shifted number-row symbols share the digit usages.
	for i, ch := range "!@#$%^&*()" {
		m[ch] = keyStroke{byte(0x1E + i), true}
	}
	// Punctuation and whitespace; the shifted member of each pair sets shift.
	for _, p := range []struct {
		ch    rune
		usage byte
		shift bool
	}{
		{' ', 0x2C, false}, {'\t', 0x2B, false}, {'\n', 0x28, false},
		{'-', 0x2D, false}, {'_', 0x2D, true},
		{'=', 0x2E, false}, {'+', 0x2E, true},
		{'[', 0x2F, false}, {'{', 0x2F, true},
		{']', 0x30, false}, {'}', 0x30, true},
		{'\\', 0x31, false}, {'|', 0x31, true},
		{';', 0x33, false}, {':', 0x33, true},
		{'\'', 0x34, false}, {'"', 0x34, true},
		{'`', 0x35, false}, {'~', 0x35, true},
		{',', 0x36, false}, {'<', 0x36, true},
		{'.', 0x37, false}, {'>', 0x37, true},
		{'/', 0x38, false}, {'?', 0x38, true},
	} {
		m[p.ch] = keyStroke{p.usage, p.shift}
	}
	return m
}

// ensureKeyboard registers the virtual keyboard surface once per session,
// caching the service id it gets back.
func (s *Session) ensureKeyboard() error {
	if s.keyboardID != 0 {
		return nil
	}
	id, err := s.hid.CreateKeyboardService()
	if err != nil {
		return err
	}
	s.keyboardID = id
	return nil
}

// Type types printable US-ASCII text via the virtual keyboard,
// registering the keyboard surface on first use. Each character is a press (key,
// plus Shift when needed) followed by a release. Returns an error on the first
// character that can't be produced on a US layout — use the pasteboard for
// arbitrary Unicode. Must be called within an open Session.
func (s *Session) Type(text string) error {
	if err := s.ensureKeyboard(); err != nil {
		return fmt.Errorf("Type: failed to register keyboard: %w", err)
	}
	for _, r := range text {
		k, ok := asciiToHID[r]
		if !ok {
			return fmt.Errorf("Type: cannot type %q: only printable US-ASCII is supported; use `ios pasteboard` for Unicode text", string(r))
		}
		usages := []byte{k.usage}
		if k.shift {
			usages = []byte{keyLeftShift, k.usage}
		}
		if err := s.pressUsages(usages, charDelay); err != nil {
			return fmt.Errorf("Type: %w", err)
		}
		time.Sleep(interDelay)
	}
	return nil
}
