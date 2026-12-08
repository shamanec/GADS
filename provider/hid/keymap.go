package hid

import (
	"sort"
	"time"
)

// Button event states for an IndigoButtonEvent. The device reads a
// DOWN followed (after a hold) by an UP as a press.
const (
	ButtonStateDown     uint64 = 1
	ButtonStateUp       uint64 = 2
	ButtonStateCanceled uint64 = 3
)

// HID usage pages.
const usagePageConsumer uint64 = 0x0C

// NamedButton describes a hardware button: its HID usage page/code and the
// recommended hold duration. iOS distinguishes a tap from a hold by how long
// the usage stays asserted, so a near-zero hold reads as bounce noise and only
// tap-class buttons fire.
type NamedButton struct {
	Page uint64
	Code uint64
	Hold time.Duration
}

// NamedButtons maps friendly button names to their HID usage and hold time.
// lock and siri are held long enough to trigger sleep / start listening
// respectively.
var NamedButtons = map[string]NamedButton{
	"home":        {usagePageConsumer, 0x40, 50 * time.Millisecond},   // Consumer Menu
	"lock":        {usagePageConsumer, 0x30, 500 * time.Millisecond},  // Consumer Power
	"volume-up":   {usagePageConsumer, 0xE9, 50 * time.Millisecond},   // Consumer Volume Increment
	"volume-down": {usagePageConsumer, 0xEA, 50 * time.Millisecond},   // Consumer Volume Decrement
	"mute":        {usagePageConsumer, 0xE2, 50 * time.Millisecond},   // Consumer Mute
	"siri":        {usagePageConsumer, 0xCF, 1000 * time.Millisecond}, // Consumer Voice Command
}

// ButtonNames returns the known named-button names, sorted for stable CLI help.
func ButtonNames() []string {
	names := make([]string, 0, len(NamedButtons))
	for name := range NamedButtons {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
