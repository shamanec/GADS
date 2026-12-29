package hid

// Two-finger gestures: pinch and rotate.
//
// PlanPinch turns a request into the frames to send. It works in screen points and
// normalizes each axis on its own at the end, so a circle stays round on a tall
// screen, and it does no I/O. Session.Pinch sends the frames and always lifts the
// fingers afterwards, also when a frame failed.
//
// Ported from iphone-cli (https://github.com/HyunSeob/iphone-cli),
// Copyright (c) 2026 HyunSeob, MIT License.

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// Limits of the motion a pinch can be asked for.
const (
	MinPinchScale = 0.25
	MaxPinchScale = 4.0
	// MaxPinchRotation is the largest turn in either direction, in degrees.
	MaxPinchRotation = 180.0
	// DefaultPinchDuration is how long the fingers move when the caller gives no duration.
	DefaultPinchDuration = 500 * time.Millisecond
	// MaxPinchDuration bounds how long a single gesture can keep the fingers down.
	MaxPinchDuration = 5 * time.Second
)

const (
	// pinchIdentityFirst and pinchIdentitySecond name the two fingers. The one-finger
	// gestures report identity 2 (stateContact is 0xC0|2), so the two never collide.
	pinchIdentityFirst  byte = 0
	pinchIdentitySecond byte = 1

	// pinchMargin is the room kept between a finger and the screen edge, in points.
	pinchMargin = 24.0
	// pinchMinSpan is the closest the fingers may start or end, in points.
	pinchMinSpan = 40.0
	// pinchSpanShare is the wider of the two finger spans as a share of the shorter
	// side of the screen.
	pinchSpanShare = 0.6
	// pinchHold is how long both fingers rest before they move, so the device sees a
	// two-finger touch begin.
	pinchHold = 40 * time.Millisecond
	// pinchRestFrames is how many frames are sent at the end pose before the lift:
	// the last samples must say "not moving", or the content keeps coasting.
	pinchRestFrames = 4
	pinchRestGap    = 30 * time.Millisecond
	// pinchSampleInterval spaces the moving frames at about the touch rate of the device.
	pinchSampleInterval = 16 * time.Millisecond
	pinchMinSteps       = 4
	pinchMaxSteps       = 240
)

// PinchSpec says what two-finger gesture to perform. Lengths are in screen points:
// the centre uses the coordinate space the screen size is given in.
type PinchSpec struct {
	ScreenWidth  float64
	ScreenHeight float64
	// CenterX and CenterY are the point both fingers stay centred on.
	CenterX float64
	CenterY float64
	// Scale is the end finger span over the start span: above 1 spreads the fingers
	// (zooms in), below 1 pinches them (zooms out), 1 keeps the span for a pure rotation.
	Scale float64
	// Rotation turns the fingers around the centre, in degrees, positive clockwise
	// on the screen.
	Rotation float64
	// Duration is how long the fingers move. Zero or less selects DefaultPinchDuration.
	Duration time.Duration
}

// pinchFrame is both contacts at one moment, `at` after the first frame.
type pinchFrame struct {
	at       time.Duration
	contacts [2]Contact
}

func (f pinchFrame) touching() bool {
	return f.contacts[0].Touching
}

// PinchPlan is a pinch ready to be sent: the fingers down, a hold, the moving frames,
// the resting frames, and the lift last.
type PinchPlan struct {
	frames []pinchFrame
	// StartSpan and EndSpan are the distance between the fingers at the start and at
	// the end, in points. They are smaller than the default when the centre is close
	// to an edge, but their ratio is always the requested scale.
	StartSpan float64
	EndSpan   float64
}

// checkPinchMotion reports whether the motion asks for anything the gesture can do.
// The comparisons are written so a NaN fails them.
func checkPinchMotion(scale, rotation float64) error {
	if !(scale >= MinPinchScale && scale <= MaxPinchScale) {
		return fmt.Errorf("scale must be between %v and %v", MinPinchScale, MaxPinchScale)
	}
	if !(rotation >= -MaxPinchRotation && rotation <= MaxPinchRotation) {
		return fmt.Errorf("rotation must be between -%v and %v degrees", MaxPinchRotation, MaxPinchRotation)
	}
	if scale == 1 && rotation == 0 {
		return errors.New("nothing to do: give a scale other than 1 or a rotation")
	}
	return nil
}

// smoothstep eases a 0..1 progress so the fingers start and stop gently.
func smoothstep(progress float64) float64 {
	return progress * progress * (3 - 2*progress)
}

// normalizePoint converts a coordinate in points to the 0..65535 touch space,
// clamped to the screen.
func normalizePoint(coordinate, screenExtent float64) uint16 {
	share := math.Min(math.Max(coordinate/screenExtent, 0), 1)
	return uint16(math.Round(share * 65535))
}

// PlanPinch builds the frames of the gesture, or says why there is no room for it.
// Nothing is sent. When the fingers would leave the margin the whole motion is made
// smaller, never clamped point by point, so the ratio between the two spans stays
// what was asked for.
func PlanPinch(spec PinchSpec) (*PinchPlan, error) {
	if err := checkPinchMotion(spec.Scale, spec.Rotation); err != nil {
		return nil, err
	}
	if !(spec.ScreenWidth > 0 && spec.ScreenHeight > 0) {
		return nil, errors.New("the screen has no size")
	}
	duration := spec.Duration
	if duration <= 0 {
		duration = DefaultPinchDuration
	}
	duration = min(duration, MaxPinchDuration)

	// How far a finger may be from the centre on each axis.
	roomX := math.Min(spec.CenterX, spec.ScreenWidth-spec.CenterX) - pinchMargin
	roomY := math.Min(spec.CenterY, spec.ScreenHeight-spec.CenterY) - pinchMargin
	if !(roomX > 0 && roomY > 0) {
		return nil, fmt.Errorf("%v,%v is too close to the edge of the %vx%v screen, both fingers need %v points of room",
			spec.CenterX, spec.CenterY, spec.ScreenWidth, spec.ScreenHeight, pinchMargin)
	}

	// The wider span is the same share of the screen whichever way the fingers move.
	widerSpan := pinchSpanShare * math.Min(spec.ScreenWidth, spec.ScreenHeight)
	startSpan, endSpan := widerSpan, widerSpan*spec.Scale
	if spec.Scale >= 1 {
		startSpan, endSpan = widerSpan/spec.Scale, widerSpan
	}

	angle := spec.Rotation * math.Pi / 180
	steps := min(max(int(duration/pinchSampleInterval), pinchMinSteps), pinchMaxSteps)
	easedProgress := func(step int) float64 { return smoothstep(float64(step) / float64(steps)) }
	// fingerOffset is where the first finger is relative to the centre at a progress
	// of the motion. The second finger is at the opposite offset.
	fingerOffset := func(startSpan, endSpan, progress float64) (offsetX, offsetY float64) {
		radius := (startSpan + (endSpan-startSpan)*progress) / 2
		turned := angle * progress
		return radius * math.Cos(turned), radius * math.Sin(turned)
	}

	// Shrink the whole motion by one factor until every frame fits in the room.
	fit := 1.0
	for step := 0; step <= steps; step++ {
		offsetX, offsetY := fingerOffset(startSpan, endSpan, easedProgress(step))
		if math.Abs(offsetX) > 1e-9 {
			fit = math.Min(fit, roomX/math.Abs(offsetX))
		}
		if math.Abs(offsetY) > 1e-9 {
			fit = math.Min(fit, roomY/math.Abs(offsetY))
		}
	}
	startSpan, endSpan = startSpan*fit, endSpan*fit
	if narrowestSpan := math.Min(startSpan, endSpan); narrowestSpan < pinchMinSpan {
		return nil, fmt.Errorf("no room for a %vx pinch at %v,%v: the fingers would be %.0f points apart, under %v",
			spec.Scale, spec.CenterX, spec.CenterY, narrowestSpan, pinchMinSpan)
	}

	frameAt := func(at time.Duration, progress float64, touching bool) pinchFrame {
		offsetX, offsetY := fingerOffset(startSpan, endSpan, progress)
		contact := func(identity byte, side float64) Contact {
			return Contact{
				Identity: identity,
				Touching: touching,
				X:        normalizePoint(spec.CenterX+side*offsetX, spec.ScreenWidth),
				Y:        normalizePoint(spec.CenterY+side*offsetY, spec.ScreenHeight),
			}
		}
		return pinchFrame{at: at, contacts: [2]Contact{contact(pinchIdentityFirst, 1), contact(pinchIdentitySecond, -1)}}
	}

	movedUntil := pinchHold + duration
	frames := make([]pinchFrame, 0, steps+2+pinchRestFrames+1)
	frames = append(frames, frameAt(0, 0, true), frameAt(pinchHold, 0, true))
	for step := 1; step <= steps; step++ {
		at := pinchHold + time.Duration(float64(duration)*float64(step)/float64(steps))
		frames = append(frames, frameAt(at, easedProgress(step), true))
	}
	for restFrame := 1; restFrame <= pinchRestFrames; restFrame++ {
		frames = append(frames, frameAt(movedUntil+pinchRestGap*time.Duration(restFrame), 1, true))
	}
	frames = append(frames, frameAt(movedUntil+pinchRestGap*pinchRestFrames, 1, false))

	return &PinchPlan{frames: frames, StartSpan: startSpan, EndSpan: endSpan}, nil
}

// Pinch plays a planned two-finger gesture on the touchscreen. Once a frame may have
// gone out the fingers are lifted, also when a later frame failed, so no finger is
// left down on the device. Must be called within an open Session.
func (s *Session) Pinch(plan *PinchPlan) error {
	startedAt := time.Now()
	// held is the last pose sent with the fingers down, until they are lifted.
	var held *[2]Contact
	var playErr error

	for _, frame := range plan.frames {
		time.Sleep(time.Until(startedAt.Add(frame.at)))
		contacts := frame.contacts
		if frame.touching() {
			held = &contacts
		}
		if playErr = s.hid.SendMultitouch(contacts[:], surfaceMainTouchscreen); playErr != nil {
			break
		}
		if !frame.touching() {
			held = nil
		}
	}

	if held != nil {
		lifted := *held
		for contactIndex := range lifted {
			lifted[contactIndex].Touching = false
		}
		liftErr := s.hid.SendMultitouch(lifted[:], surfaceMainTouchscreen)
		playErr = errors.Join(playErr, liftErr)
	}
	return playErr
}
