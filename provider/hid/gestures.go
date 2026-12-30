package hid

import (
	"math"
	"time"
)

// tapHold is how long a tap stays in contact between the CONTACT and RELEASE
// samples.
const tapHold = 50 * time.Millisecond

// doubleTapGap is the pause between the two taps of a double-tap. iOS recognizes
// a double-tap when the second tap begins within ~0.3s of the first; 0.12s is
// comfortably inside that window.
const doubleTapGap = 120 * time.Millisecond

// DefaultLongPressDuration is the default hold for a touch-and-hold. iOS
// triggers long-press recognizers (context menus, icon edit mode) at around
// 0.5s; 1s is comfortably past that.
const DefaultLongPressDuration = 1 * time.Second

// longPressRefresh is the interval between repeated contact samples during a
// touch-and-hold. A single contact sample followed by a long wait reads as a
// quick tap, so the contact is refreshed in place to keep the touch alive.
const longPressRefresh = 20 * time.Millisecond

// Default interpolation parameters for drag/swipe.
const (
	DefaultDragSteps     = 30
	DefaultDragDuration  = 600 * time.Millisecond
	DefaultSwipeSteps    = 30
	DefaultSwipeDuration = 300 * time.Millisecond
)

// Default parameters for drag-and-drop.
const (
	// DefaultDragAndDropLift is how long the finger holds in place before moving,
	// so iOS lifts the item (icon rearrange, UIDragInteraction) instead of
	// reading the gesture as a scroll. The lift recognizer fires at ~0.5s; 0.7s
	// leaves margin.
	DefaultDragAndDropLift = 700 * time.Millisecond
	// DefaultDragAndDropDuration is the time spent moving the lifted item to the
	// destination. Drag-and-drop is deliberate, so it is slower than a plain drag.
	DefaultDragAndDropDuration = 1 * time.Second
)

// Tap taps once at the normalized coordinates (0..65535 across the display):
// one CONTACT sample, a brief hold, then a RELEASE at the same point. Must be
// called within an open Session.
func (s *Session) Tap(x, y uint16) error {
	if err := s.hid.SendTouchscreen(stateContact, x, y, surfaceMainTouchscreen); err != nil {
		return err
	}
	time.Sleep(tapHold)
	return s.hid.SendTouchscreen(stateRelease, x, y, surfaceMainTouchscreen)
}

// DoubleTap taps twice in quick succession at the same normalized coordinates
// (0..65535 across the display): two taps separated by a short gap so iOS
// recognizes them as a double-tap (zoom, select word). Must be called within an
// open Session.
func (s *Session) DoubleTap(x, y uint16) error {
	if err := s.Tap(x, y); err != nil {
		return err
	}
	time.Sleep(doubleTapGap)
	return s.Tap(x, y)
}

// TouchAndHold presses and holds at the normalized coordinates (0..65535 across
// the display) for the given duration, then releases: a CONTACT sample, the
// contact refreshed in place every longPressRefresh until the duration elapses,
// then a RELEASE. Use it for long-press interactions (context menus, icon edit
// mode). Must be called within an open Session.
func (s *Session) TouchAndHold(x, y uint16, hold time.Duration) error {
	if hold <= 0 {
		hold = DefaultLongPressDuration
	}
	deadline := time.Now().Add(hold)
	for {
		if err := s.hid.SendTouchscreen(stateContact, x, y, surfaceMainTouchscreen); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(min(time.Until(deadline), longPressRefresh))
	}
	return s.hid.SendTouchscreen(stateRelease, x, y, surfaceMainTouchscreen)
}

// lerp linearly interpolates between two normalized coordinates, rounded.
func lerp(a, b uint16, t float64) uint16 {
	return uint16(math.Round(float64(a) + (float64(b)-float64(a))*t))
}

// Drag performs a real finger drag from (x1,y1) to (x2,y2) over duration across
// steps contact samples on the touchscreen, then releases. This is a
// true touch gesture — use it to scroll or swipe content. Coordinates are
// normalized 0..65535. Must be called within an open Session.
func (s *Session) Drag(x1, y1, x2, y2 uint16, steps int, duration time.Duration) error {
	if steps < 1 {
		steps = 1
	}
	frame := duration / time.Duration(steps)
	for i := 0; i < steps; i++ {
		t := float64(i) / float64(steps)
		if err := s.hid.SendTouchscreen(stateContact, lerp(x1, x2, t), lerp(y1, y2, t), surfaceMainTouchscreen); err != nil {
			return err
		}
		time.Sleep(frame)
	}
	// Land exactly on the end point, then lift.
	if err := s.hid.SendTouchscreen(stateContact, x2, y2, surfaceMainTouchscreen); err != nil {
		return err
	}
	return s.hid.SendTouchscreen(stateRelease, x2, y2, surfaceMainTouchscreen)
}

// EdgeDrag is Drag with every report flagged as starting on the given screen
// edge (see TouchEdgeFlags), for a gesture that is meant to reach SpringBoard's
// system shell (Control Center, Notification Center) rather than the app
// underneath. An unflagged drag from the same coordinates reaches UIKit but the
// system gesture does not commit. The edge must be the one (x1,y1) lies on.
// Coordinates are normalized 0..65535. Must be called within an open Session.
//
// It ends by resetting the surface's gesture state, as the device hub does after
// every interaction. Arming a system-shell recognizer and then just lifting the
// contact leaves it holding state, which the device shows as a stutter — in the
// sheet as it opens, and against real finger input for seconds afterwards.
func (s *Session) EdgeDrag(edge ScreenEdge, x1, y1, x2, y2 uint16, steps int, duration time.Duration) error {
	if steps < 1 {
		steps = 1
	}
	edgeFlags := TouchEdgeFlags(edge)
	frame := duration / time.Duration(steps)
	for i := 0; i < steps; i++ {
		t := float64(i) / float64(steps)
		if err := s.hid.SendTouchscreenFlags(stateContact, lerp(x1, x2, t), lerp(y1, y2, t), surfaceMainTouchscreen, edgeFlags); err != nil {
			return err
		}
		time.Sleep(frame)
	}
	if err := s.hid.SendTouchscreenFlags(stateContact, x2, y2, surfaceMainTouchscreen, edgeFlags); err != nil {
		return err
	}
	if err := s.hid.SendTouchscreenFlags(stateRelease, x2, y2, surfaceMainTouchscreen, edgeFlags); err != nil {
		return err
	}
	return s.hid.ResetGestureState(surfaceMainTouchscreen)
}

// DragAndDrop performs a press-and-hold pick up at (x1,y1), moves the lifted
// item to (x2,y2) over duration across steps contact samples, then releases to
// drop. The initial hold (lift) makes iOS treat the gesture as a drag (icon
// rearrange, UIDragInteraction) rather than a scroll. Coordinates are normalized
// 0..65535. Must be called within an open Session.
func (s *Session) DragAndDrop(x1, y1, x2, y2 uint16, lift time.Duration, steps int, duration time.Duration) error {
	if lift <= 0 {
		lift = DefaultDragAndDropLift
	}
	if steps < 1 {
		steps = 1
	}
	// Hold in place until the item lifts, refreshing the contact so the wait
	// doesn't read as a quick tap.
	deadline := time.Now().Add(lift)
	for {
		if err := s.hid.SendTouchscreen(stateContact, x1, y1, surfaceMainTouchscreen); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(min(time.Until(deadline), longPressRefresh))
	}
	// Move the lifted item to the destination, staying in contact, landing
	// exactly on the end point.
	frame := duration / time.Duration(steps)
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		if err := s.hid.SendTouchscreen(stateContact, lerp(x1, x2, t), lerp(y1, y2, t), surfaceMainTouchscreen); err != nil {
			return err
		}
		time.Sleep(frame)
	}
	// Release to drop.
	return s.hid.SendTouchscreen(stateRelease, x2, y2, surfaceMainTouchscreen)
}

// Swipe moves the trackpad-style pointer from (x1,y1) to (x2,y2) over duration
// across steps samples on the gesture surface, with no contact. It drives the visual cursor only; for a content scroll/swipe use Drag.
// Coordinates are normalized 0..65535. Must be called within an open Session.
func (s *Session) Swipe(x1, y1, x2, y2 uint16, steps int, duration time.Duration) error {
	if steps < 1 {
		steps = 1
	}
	frame := duration / time.Duration(steps)
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		if err := s.hid.SendDigitizer(int32(lerp(x1, x2, t)), int32(lerp(y1, y2, t)), surfaceGesture); err != nil {
			return err
		}
		if i < steps {
			time.Sleep(frame)
		}
	}
	return nil
}
