/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package devices

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"GADS/common/models"
	"GADS/provider/devices/ios/ax"
	"GADS/provider/hid"
	"GADS/provider/logger"

	"github.com/Masterminds/semver"
	"github.com/danielpaulus/go-ios/ios"
)

// hidMinimumIOSMajor is the lowest iOS major version that actually delivers CoreDevice
// HID input. Below it the device drops button events silently and kills the touch
// service on any request, so a device there would report success and do nothing.
const hidMinimumIOSMajor = 18

// hidControlUsable reports whether a device can be driven over CoreDevice HID and,
// when it cannot, the reason. The configured interaction method is a request, not a
// verdict: HID needs iOS 18+ and the RemoteXPC tunnel, so a device asking for it can
// still end up on WebDriverAgent.
func hidControlUsable(interactionMethod string, osVersion *semver.Version, supportsRSD bool) (usable bool, unusableReason string) {
	switch {
	case interactionMethod != models.InteractionMethodHID:
		return false, "HID is not the selected interaction method"
	case osVersion == nil:
		return false, "the device iOS version is unknown"
	case osVersion.Major() < hidMinimumIOSMajor:
		return false, fmt.Sprintf("HID needs iOS %d or newer", hidMinimumIOSMajor)
	case !supportsRSD:
		return false, "the device has no RemoteXPC tunnel"
	default:
		return true, ""
	}
}

// UsesHIDControl reports whether remote control actions for this device go through
// CoreDevice HID instead of WebDriverAgent. A device that runs without WebDriverAgent -
// HID selected on a provider without Appium servers, or no WebDriverAgent to install -
// has no other way of being controlled.
func (d *IOSDevice) UsesHIDControl() bool {
	if !d.UsesWebDriverAgent() {
		return true
	}
	usable, _ := hidControlUsable(d.DBDevice.InteractionMethod, d.SemVer, d.GoIOSDeviceEntry.SupportsRsd())
	return usable
}

// NormalizeHIDCoordinates converts a point on the device screen, in the same coordinate
// space as the registered screen width and height, to the 0..65535 touch space the HID
// touchscreen expects.
func (d *IOSDevice) NormalizeHIDCoordinates(x, y float64) (normalizedX, normalizedY uint16, err error) {
	screenWidth, screenHeight, err := d.HIDScreenSize()
	if err != nil {
		return 0, 0, err
	}
	return hid.Normalize(int(math.Round(x)), screenWidth), hid.Normalize(int(math.Round(y)), screenHeight), nil
}

// HIDScreenSize returns the registered screen width and height of the device, the
// coordinate space HID touches are given in.
func (d *IOSDevice) HIDScreenSize() (screenWidth, screenHeight int, err error) {
	screenWidth, err = strconv.Atoi(strings.TrimSpace(d.DBDevice.ScreenWidth))
	if err != nil || screenWidth <= 0 {
		return 0, 0, fmt.Errorf("device `%s` has no valid screen width (%q) to place a HID touch with", d.GetUDID(), d.DBDevice.ScreenWidth)
	}
	screenHeight, err = strconv.Atoi(strings.TrimSpace(d.DBDevice.ScreenHeight))
	if err != nil || screenHeight <= 0 {
		return 0, 0, fmt.Errorf("device `%s` has no valid screen height (%q) to place a HID touch with", d.GetUDID(), d.DBDevice.ScreenHeight)
	}
	return screenWidth, screenHeight, nil
}

// logInteractionMethod reports, once per setup run, when a device configured for HID
// stays on WebDriverAgent - otherwise nothing would tell the admin the setting was ignored.
func (d *IOSDevice) logInteractionMethod() {
	if !d.UsesWebDriverAgent() {
		if d.DBDevice.InteractionMethod != models.InteractionMethodHID {
			// WebDriverAgent was asked for but the provider has none to install
			logger.ProviderLogger.LogWarnf("ios_device_setup", "Device `%s` is configured for WebDriverAgent remote control but will use CoreDevice HID - no WebDriverAgent IPA and bundle ID are assigned to the provider", d.GetUDID())
			return
		}
		logger.ProviderLogger.LogInfof("ios_device_setup", "Device `%s` runs without WebDriverAgent and uses CoreDevice HID for remote control actions", d.GetUDID())
		return
	}
	if d.DBDevice.InteractionMethod != models.InteractionMethodHID {
		return
	}
	usable, unusableReason := hidControlUsable(d.DBDevice.InteractionMethod, d.SemVer, d.GoIOSDeviceEntry.SupportsRsd())
	if usable {
		logger.ProviderLogger.LogInfof("ios_device_setup", "Device `%s` uses CoreDevice HID for remote control actions", d.GetUDID())
		return
	}
	logger.ProviderLogger.LogWarnf("ios_device_setup", "Device `%s` is configured for HID remote control but will use WebDriverAgent - %s", d.GetUDID(), unusableReason)
}

// HIDController returns the lazily created HID controller of the device.
// Creating it is cheap and never touches the device - connections open on first use.
func (d *IOSDevice) HIDController() *IOSHIDController {
	d.controllersMutex.Lock()
	defer d.controllersMutex.Unlock()
	if d.hidController == nil {
		d.hidController = NewIOSHIDController(d.GoIOSDeviceEntry, d.pasteboardControllerLocked())
	}
	return d.hidController
}

// PasteboardController returns the lazily created pasteboard controller of the device.
func (d *IOSDevice) PasteboardController() *IOSPasteboardController {
	d.controllersMutex.Lock()
	defer d.controllersMutex.Unlock()
	return d.pasteboardControllerLocked()
}

// pasteboardControllerLocked returns the pasteboard controller, creating it when needed.
// The caller holds controllersMutex.
func (d *IOSDevice) pasteboardControllerLocked() *IOSPasteboardController {
	if d.pasteboardController == nil {
		d.pasteboardController = NewIOSPasteboardController(d.GoIOSDeviceEntry)
	}
	return d.pasteboardController
}

// AXReader returns the lazily created accessibility tree reader of the device.
// Creating it is cheap and never touches the device - it connects on the first read.
// Whether the device can be read at all is answered by AXTreeAvailable.
func (d *IOSDevice) AXReader() *ax.Reader {
	d.controllersMutex.Lock()
	defer d.controllersMutex.Unlock()
	if d.axReader == nil {
		d.axReader = ax.NewReader(d.GoIOSDeviceEntry)
	}
	return d.axReader
}

// AXTreeAvailable reports whether the device offers its accessibility tree, which
// devices do from iOS 26 once the tunnel is up and the developer disk image is mounted.
func (d *IOSDevice) AXTreeAvailable() bool {
	return ax.Available(d.GoIOSDeviceEntry)
}

// closeControllers closes the HID, pasteboard and accessibility connections and drops
// the controllers. They are bound to the go-ios device entry of the current setup run
// (and its tunnel), so the next run has to create new ones.
func (d *IOSDevice) closeControllers() {
	d.controllersMutex.Lock()
	defer d.controllersMutex.Unlock()
	if d.axReader != nil {
		_ = d.axReader.Close()
		d.axReader = nil
	}
	if d.hidController != nil {
		_ = d.hidController.Close()
		d.hidController = nil
	}
	if d.pasteboardController != nil {
		_ = d.pasteboardController.Close()
		d.pasteboardController = nil
	}
}

// IOSHIDController drives the remote control interactions of a single iOS device over
// CoreDevice HID instead of WebDriverAgent. It lazily opens a UniversalHIDService
// touch/keyboard session and an IndigoHIDService button connection on first use and
// keeps them alive for reuse.
//
// The HID session and the Indigo connection are not safe for concurrent use, so every
// operation is serialized under mutex. A connection that errors is dropped and
// transparently reopened on the next call.
type IOSHIDController struct {
	device ios.DeviceEntry

	// pasteboard carries the text the keyboard cannot type (see Type). It is shared
	// with the device rather than owned - the device closes it.
	pasteboard *IOSPasteboardController

	mutex   sync.Mutex
	session *hid.Session
	indigo  *hid.Indigo
}

// NewIOSHIDController creates a controller for the given go-ios device entry.
// Connections are opened lazily, so this never touches the device.
func NewIOSHIDController(device ios.DeviceEntry, pasteboard *IOSPasteboardController) *IOSHIDController {
	return &IOSHIDController{device: device, pasteboard: pasteboard}
}

// Close tears down any open HID connections. Safe to call multiple times.
func (c *IOSHIDController) Close() error {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	var firstErr error
	if c.session != nil {
		if err := c.session.Close(); err != nil {
			firstErr = err
		}
		c.session = nil
	}
	if c.indigo != nil {
		if err := c.indigo.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		c.indigo = nil
	}
	return firstErr
}

// withSession runs action against the touch/keyboard session, opening it when needed
// and dropping it on error so the next call opens a fresh one.
func (c *IOSHIDController) withSession(action func(*hid.Session) error) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.session == nil {
		session, err := hid.OpenSession(c.device)
		if err != nil {
			return fmt.Errorf("open HID session: %w", err)
		}
		c.session = session
	}
	if err := action(c.session); err != nil {
		_ = c.session.Close()
		c.session = nil
		return err
	}
	return nil
}

// withIndigo runs action against the hardware button connection, opening it when
// needed and dropping it on error so the next call opens a fresh one.
func (c *IOSHIDController) withIndigo(action func(*hid.Indigo) error) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.indigo == nil {
		indigo, err := hid.NewIndigo(c.device)
		if err != nil {
			return fmt.Errorf("open Indigo HID service: %w", err)
		}
		c.indigo = indigo
	}
	if err := action(c.indigo); err != nil {
		_ = c.indigo.Close()
		c.indigo = nil
		return err
	}
	return nil
}

// Tap taps once at the normalized coordinates (0..65535 across the display).
func (c *IOSHIDController) Tap(x, y uint16) error {
	return c.withSession(func(session *hid.Session) error { return session.Tap(x, y) })
}

// DoubleTap taps twice in quick succession at the normalized coordinates.
func (c *IOSHIDController) DoubleTap(x, y uint16) error {
	return c.withSession(func(session *hid.Session) error { return session.DoubleTap(x, y) })
}

// TouchAndHold presses and holds at the normalized coordinates for holdDuration.
func (c *IOSHIDController) TouchAndHold(x, y uint16, holdDuration time.Duration) error {
	return c.withSession(func(session *hid.Session) error { return session.TouchAndHold(x, y, holdDuration) })
}

// Pinch plays a planned two-finger pinch or rotation - see hid.PlanPinch.
func (c *IOSHIDController) Pinch(plan *hid.PinchPlan) error {
	return c.withSession(func(session *hid.Session) error { return session.Pinch(plan) })
}

// Swipe timing for the HID path
const (
	// DefaultHIDSwipeDuration is used when the caller sends no duration. Over a real
	// touch surface a long drag reads as a slow nudge, a human flick is closer to 200ms.
	DefaultHIDSwipeDuration = 200 * time.Millisecond
	// hidDragSampleInterval keeps contact samples near the ~60Hz touch rate of the
	// device. Sampling faster only adds tunnel writes that iOS coalesces away.
	hidDragSampleInterval = 16 * time.Millisecond
	// hidMinimumDragSteps keeps a fast flick from collapsing into too few samples for
	// iOS to estimate a velocity from.
	hidMinimumDragSteps = 5
)

// hidDragSteps returns how many contact samples a drag of the given duration is
// interpolated into - roughly one per device touch frame, clamped at both ends.
func hidDragSteps(duration time.Duration) int {
	steps := int(duration / hidDragSampleInterval)
	return min(max(steps, hidMinimumDragSteps), hid.DefaultDragSteps)
}

// Swipe performs a real finger drag from the start to the end normalized coordinates
// over the given duration. A duration of zero or less selects DefaultHIDSwipeDuration.
func (c *IOSHIDController) Swipe(startX, startY, endX, endY uint16, duration time.Duration) error {
	if duration <= 0 {
		duration = DefaultHIDSwipeDuration
	}
	return c.withSession(func(session *hid.Session) error {
		return session.Drag(startX, startY, endX, endY, hidDragSteps(duration), duration)
	})
}

// HID keyboard usages pressed as keys rather than typed as characters
const (
	hidKeyBackspace   byte = 0x2A // delete-backward on iOS
	hidKeyLeftCommand byte = 0xE3 // the modifier in Cmd+V
	hidKeyV           byte = 0x19
)

// hidPasteChord is the system paste shortcut, which iOS honours from the virtual
// keyboard exactly as from a hardware one.
var hidPasteChord = []byte{hidKeyLeftCommand, hidKeyV}

// hidMaximumTypedCharacters is the longest run still typed key by key instead of pasted.
// Typing produces real key events but costs ~60ms per character while holding the
// device interaction lock, pasting is two round trips whatever the length.
// 48 characters is ~3 seconds of typing.
const hidMaximumTypedCharacters = 48

// Type reproduces text on the device through the HID keyboard, by whichever route each
// part of it needs: printable US-ASCII is typed, a "\b" is a Backspace press, and
// anything the keyboard cannot produce (or anything long enough that typing it would
// block the device) goes on the pasteboard and is pasted with Cmd+V.
//
// The whole string runs under one session lock, so another interaction cannot land
// between two parts of it.
func (c *IOSHIDController) Type(text string) error {
	return c.withSession(func(session *hid.Session) error {
		for _, operation := range hidTypeOperations(text) {
			var err error
			switch operation.kind {
			case hidTypeOperationBackspace:
				err = session.PressKeys(hidKeyBackspace)
			case hidTypeOperationPaste:
				err = c.paste(session, operation.text)
			default:
				err = session.Type(operation.text)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// paste puts text on the device general pasteboard and presses Cmd+V. The previous
// pasteboard content is deliberately not saved and restored: reading it back first is
// a race against whatever else is happening on the device.
//
// The caller holds mutex (it runs inside withSession). The pasteboard controller takes
// its own lock and never calls back in here, so the two cannot deadlock.
func (c *IOSHIDController) paste(session *hid.Session, text string) error {
	if c.pasteboard == nil {
		return fmt.Errorf("this text needs the device pasteboard, which this device has no connection to")
	}
	if err := c.pasteboard.SetText(text); err != nil {
		return fmt.Errorf("set device pasteboard: %w", err)
	}
	return session.PressKeys(hidPasteChord...)
}

// hidTypeOperationKind is the route one part of a typed string takes to the device.
type hidTypeOperationKind uint8

const (
	hidTypeOperationType      hidTypeOperationKind = iota // characters the HID keyboard can produce
	hidTypeOperationPaste                                 // characters it cannot produce, or too many to type
	hidTypeOperationBackspace                             // a Backspace key press
)

// hidTypeOperation is one step of a typed string.
type hidTypeOperation struct {
	kind hidTypeOperationKind
	text string // the characters to type or paste, empty for a backspace
}

// hidTypeOperations splits text into the steps that reproduce it in order. Empty runs
// are dropped, so consecutive "\b" characters are consecutive Backspace presses.
// A run is routed whole: a single emoji in a sentence pastes the whole sentence.
func hidTypeOperations(text string) []hidTypeOperation {
	var operations []hidTypeOperation
	for text != "" {
		run, rest, foundBackspace := strings.Cut(text, "\b")
		if run != "" {
			operations = append(operations, hidTypeOperation{kind: hidRunKind(run), text: run})
		}
		if foundBackspace {
			operations = append(operations, hidTypeOperation{kind: hidTypeOperationBackspace})
		}
		text = rest
	}
	return operations
}

// hidRunKind picks the route for one run of characters: the keyboard where it can
// carry them in a reasonable time, the pasteboard where it cannot.
func hidRunKind(run string) hidTypeOperationKind {
	if !hidTypable(run) || utf8.RuneCountInString(run) > hidMaximumTypedCharacters {
		return hidTypeOperationPaste
	}
	return hidTypeOperationType
}

// hidTypable reports whether text is entirely reachable through the HID virtual
// keyboard: printable US-ASCII plus tab and newline (Return), which have a key of
// their own. Anything else (Unicode, emoji) has to be pasted.
func hidTypable(text string) bool {
	for _, character := range text {
		if character == '\t' || character == '\n' {
			continue
		}
		if character < 0x20 || character > 0x7E {
			return false
		}
	}
	return true
}

// PressButton presses a named hardware button (see hid.NamedButtons, e.g. "home",
// "lock", "volume-up") through the Indigo service.
func (c *IOSHIDController) PressButton(buttonName string) error {
	return c.withIndigo(func(indigo *hid.Indigo) error { return indigo.PressNamed(buttonName) })
}

// App switcher double-press timing: each Home tap is held only a few milliseconds
// with ~100ms between the two presses, well within the iOS double-press window.
const (
	hidAppSwitcherTapHold = 10 * time.Millisecond
	hidAppSwitcherGap     = 100 * time.Millisecond
)

// AppSwitcher opens the iOS app switcher by double-pressing Home through the Indigo
// service. The bottom-edge swipe is a system gesture that injected touch reports
// cannot reach, a Home double-press opens the switcher on every device.
func (c *IOSHIDController) AppSwitcher() error {
	homeButton := hid.NamedButtons["home"]
	return c.withIndigo(func(indigo *hid.Indigo) error {
		pressHome := func() error {
			if err := indigo.SendButton(homeButton.Page, homeButton.Code, hid.ButtonStateDown); err != nil {
				return err
			}
			time.Sleep(hidAppSwitcherTapHold)
			return indigo.SendButton(homeButton.Page, homeButton.Code, hid.ButtonStateUp)
		}
		if err := pressHome(); err != nil {
			return err
		}
		time.Sleep(hidAppSwitcherGap)
		return pressHome()
	})
}
