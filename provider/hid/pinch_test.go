package hid

import (
	"bytes"
	"errors"
	"math"
	"testing"
	"time"
)

const (
	pinchTestScreenWidth  = 402.0
	pinchTestScreenHeight = 874.0
)

func pinchTestSpec(scale, rotation float64) PinchSpec {
	return PinchSpec{
		ScreenWidth:  pinchTestScreenWidth,
		ScreenHeight: pinchTestScreenHeight,
		CenterX:      pinchTestScreenWidth / 2,
		CenterY:      pinchTestScreenHeight / 2,
		Scale:        scale,
		Rotation:     rotation,
		Duration:     500 * time.Millisecond,
	}
}

func mustPlanPinch(t *testing.T, spec PinchSpec) *PinchPlan {
	t.Helper()
	plan, err := PlanPinch(spec)
	if err != nil {
		t.Fatalf("PlanPinch(%+v) failed - %s", spec, err)
	}
	return plan
}

// contactPoint converts a contact back from the touch space to screen points.
func contactPoint(contact Contact) (x, y float64) {
	return float64(contact.X) / 65535 * pinchTestScreenWidth, float64(contact.Y) / 65535 * pinchTestScreenHeight
}

// frameSpan is the distance between the two fingers of a frame, in points.
func frameSpan(frame pinchFrame) float64 {
	firstX, firstY := contactPoint(frame.contacts[0])
	secondX, secondY := contactPoint(frame.contacts[1])
	return math.Hypot(firstX-secondX, firstY-secondY)
}

// frameAngle is the direction from the second finger to the first, in degrees.
func frameAngle(frame pinchFrame) float64 {
	firstX, firstY := contactPoint(frame.contacts[0])
	secondX, secondY := contactPoint(frame.contacts[1])
	return math.Atan2(firstY-secondY, firstX-secondX) * 180 / math.Pi
}

// wrapDegrees folds an angle into -180..180.
func wrapDegrees(degrees float64) float64 {
	return math.Mod(math.Mod(degrees+180, 360)+360, 360) - 180
}

func touchingFrames(plan *PinchPlan) []pinchFrame {
	var touching []pinchFrame
	for _, frame := range plan.frames {
		if frame.touching() {
			touching = append(touching, frame)
		}
	}
	return touching
}

func lastTouchingFrame(plan *PinchPlan) pinchFrame {
	touching := touchingFrames(plan)
	return touching[len(touching)-1]
}

func TestPinchEndSpanIsTheScaleTimesTheStartSpan(t *testing.T) {
	for _, scale := range []float64{0.25, 0.5, 0.8, 1.5, 2, 4} {
		plan := mustPlanPinch(t, pinchTestSpec(scale, 0))
		startSpan, endSpan := frameSpan(plan.frames[0]), frameSpan(lastTouchingFrame(plan))
		if math.Abs(endSpan-scale*startSpan) >= 1 {
			t.Errorf("scale %v: the fingers went from %v to %v points apart", scale, startSpan, endSpan)
		}
		if math.Abs(plan.EndSpan-scale*plan.StartSpan) >= 1e-9 {
			t.Errorf("scale %v: the plan reports spans %v and %v", scale, plan.StartSpan, plan.EndSpan)
		}
	}
}

func TestPinchFingersStayCentredOnTheTarget(t *testing.T) {
	spec := pinchTestSpec(2, 60)
	spec.CenterX, spec.CenterY = 120, 300
	plan := mustPlanPinch(t, spec)
	for frameIndex, frame := range plan.frames {
		firstX, firstY := contactPoint(frame.contacts[0])
		secondX, secondY := contactPoint(frame.contacts[1])
		middleX, middleY := (firstX+secondX)/2, (firstY+secondY)/2
		if math.Abs(middleX-120) >= 0.05 || math.Abs(middleY-300) >= 0.05 {
			t.Errorf("frame %d is centred on %v,%v, want 120,300", frameIndex, middleX, middleY)
		}
	}
}

func TestPinchTurnsByExactlyTheRotation(t *testing.T) {
	for _, rotation := range []float64{90, -45, 150, 180, -180, 10} {
		plan := mustPlanPinch(t, pinchTestSpec(1, rotation))
		turned := frameAngle(lastTouchingFrame(plan)) - frameAngle(plan.frames[0])
		if math.Abs(wrapDegrees(turned-rotation)) >= 0.1 {
			t.Errorf("rotation %v turned the fingers by %v", rotation, turned)
		}
	}
}

func TestPinchPositiveRotationIsClockwise(t *testing.T) {
	plan := mustPlanPinch(t, pinchTestSpec(1, 90))
	centreX, centreY := pinchTestScreenWidth/2, pinchTestScreenHeight/2
	// With y pointing down, clockwise takes the finger right of the centre to below it.
	startX, startY := contactPoint(plan.frames[0].contacts[0])
	endX, endY := contactPoint(lastTouchingFrame(plan).contacts[0])
	if !(startX > centreX && math.Abs(startY-centreY) < 0.1) {
		t.Errorf("the first finger starts at %v,%v, want right of the centre", startX, startY)
	}
	if !(endY > centreY && math.Abs(endX-centreX) < 0.1) {
		t.Errorf("the first finger ends at %v,%v, want below the centre", endX, endY)
	}
}

func TestPinchCircleStaysRoundOnATallScreen(t *testing.T) {
	// A half turn without scaling: the span must not change as the fingers pass
	// from the short axis of the screen to the long one.
	plan := mustPlanPinch(t, pinchTestSpec(1, 180))
	for frameIndex, frame := range touchingFrames(plan) {
		if span := frameSpan(frame); math.Abs(span-plan.StartSpan) >= 0.05 {
			t.Errorf("frame %d: the fingers are %v points apart, want %v", frameIndex, span, plan.StartSpan)
		}
	}
}

func TestPinchFramesRunForwardAndEndWithALiftOfBothFingers(t *testing.T) {
	plan := mustPlanPinch(t, pinchTestSpec(2, 0))

	if plan.frames[0].at != 0 {
		t.Errorf("the first frame is at %s, want 0", plan.frames[0].at)
	}
	for frameIndex := 1; frameIndex < len(plan.frames); frameIndex++ {
		if plan.frames[frameIndex].at < plan.frames[frameIndex-1].at {
			t.Errorf("frame %d is earlier than the one before it", frameIndex)
		}
	}
	wantEnd := pinchHold + 500*time.Millisecond + pinchRestGap*pinchRestFrames
	lift := plan.frames[len(plan.frames)-1]
	if lift.at != wantEnd {
		t.Errorf("the lift is at %s, want %s", lift.at, wantEnd)
	}
	for _, contact := range lift.contacts {
		if contact.Touching {
			t.Errorf("finger %d is still down in the last frame", contact.Identity)
		}
	}
	for frameIndex, frame := range plan.frames {
		if frame.contacts[0].Identity != pinchIdentityFirst || frame.contacts[1].Identity != pinchIdentitySecond {
			t.Errorf("frame %d changed the identities of the fingers", frameIndex)
		}
	}
	// The lift happens where the fingers rested.
	if rested := lastTouchingFrame(plan); rested.contacts[0].X != lift.contacts[0].X || rested.contacts[1].Y != lift.contacts[1].Y {
		t.Errorf("the fingers moved while lifting")
	}
}

func TestPinchNearAnEdgeShrinksTheMotionAndStaysInsideTheMargin(t *testing.T) {
	nearEdge := pinchTestSpec(2, 0)
	nearEdge.CenterX = 90
	tight := mustPlanPinch(t, nearEdge)
	open := mustPlanPinch(t, pinchTestSpec(2, 0))

	if tight.EndSpan >= open.EndSpan {
		t.Errorf("the span near the edge is %v, not smaller than %v in the open", tight.EndSpan, open.EndSpan)
	}
	if math.Abs(tight.EndSpan/tight.StartSpan-2) >= 1e-9 {
		t.Errorf("shrinking changed the scale to %v", tight.EndSpan/tight.StartSpan)
	}
	for frameIndex, frame := range tight.frames {
		for _, contact := range frame.contacts {
			x, y := contactPoint(contact)
			if x < pinchMargin-0.05 || x > pinchTestScreenWidth-pinchMargin+0.05 ||
				y < pinchMargin-0.05 || y > pinchTestScreenHeight-pinchMargin+0.05 {
				t.Errorf("frame %d puts a finger at %v,%v, inside the margin", frameIndex, x, y)
			}
		}
	}
}

func TestPinchThatCannotFitIsAnError(t *testing.T) {
	for _, centre := range [][2]float64{{5, 5}, {400, 437}, {201, 10}, {30, 437}} {
		spec := pinchTestSpec(4, 0)
		spec.CenterX, spec.CenterY = centre[0], centre[1]
		if _, err := PlanPinch(spec); err == nil {
			t.Errorf("a 4x pinch at %v was planned", centre)
		}
	}
	// 60 points from the edge leaves the fingers 36 points apart at the start.
	tooTight := pinchTestSpec(2, 0)
	tooTight.CenterX = 60
	if _, err := PlanPinch(tooTight); err == nil {
		t.Errorf("a pinch with the fingers under the minimum span was planned")
	}
	noScreen := pinchTestSpec(2, 0)
	noScreen.ScreenWidth = 0
	if _, err := PlanPinch(noScreen); err == nil {
		t.Errorf("a pinch on a screen without a size was planned")
	}
}

func TestPinchMotionOutsideTheLimitsIsRejected(t *testing.T) {
	rejected := [][2]float64{{1, 0}, {0.1, 0}, {5, 0}, {2, 181}, {2, -200}, {math.NaN(), 0}, {1, math.NaN()}}
	for _, motion := range rejected {
		if _, err := PlanPinch(pinchTestSpec(motion[0], motion[1])); err == nil {
			t.Errorf("scale %v with rotation %v was planned", motion[0], motion[1])
		}
	}
	accepted := [][2]float64{{0.25, 0}, {4, 0}, {1, 180}, {1, -180}, {2, 30}}
	for _, motion := range accepted {
		if _, err := PlanPinch(pinchTestSpec(motion[0], motion[1])); err != nil {
			t.Errorf("scale %v with rotation %v was rejected - %s", motion[0], motion[1], err)
		}
	}
}

func TestPinchDurationDefaultsAndIsCapped(t *testing.T) {
	withoutDuration := pinchTestSpec(2, 0)
	withoutDuration.Duration = 0
	plan := mustPlanPinch(t, withoutDuration)
	if lift := plan.frames[len(plan.frames)-1]; lift.at != pinchHold+DefaultPinchDuration+pinchRestGap*pinchRestFrames {
		t.Errorf("a pinch without a duration lifts at %s", lift.at)
	}

	tooLong := pinchTestSpec(2, 0)
	tooLong.Duration = time.Minute
	plan = mustPlanPinch(t, tooLong)
	if len(plan.frames) != pinchMaxSteps+2+pinchRestFrames+1 {
		t.Errorf("the longest pinch has %d frames, want it capped at %d steps", len(plan.frames), pinchMaxSteps)
	}
	if lift := plan.frames[len(plan.frames)-1]; lift.at > MaxPinchDuration+time.Second {
		t.Errorf("a one minute pinch lifts at %s, the duration was not capped", lift.at)
	}
}

// TestBuildMultitouchReport pins the layout of a report with two fingers: the contact
// count, the capacity, a 5-byte slot per contact from byte 3, and the constant block,
// timestamp and flags where the one-finger report has them.
func TestBuildMultitouchReport(t *testing.T) {
	contacts := []Contact{
		{Identity: 0, Touching: true, X: 0x1234, Y: 0xABCD},
		{Identity: 1, Touching: false, X: 0x0102, Y: 0x0304},
	}
	// ts = 0x123456789A -> 6-byte LE: 9A 78 56 34 12 00
	got, err := buildMultitouchReportTS(contacts, 0x123456789A)
	if err != nil {
		t.Fatal(err)
	}

	want := []byte{
		0x09, 0x02, 0x05, // report id, 2 contacts, capacity 5
		0xC0, 0x34, 0x12, 0xCD, 0xAB, // finger 0, down, X then Y LE
		0x01, 0x02, 0x01, 0x04, 0x03, // finger 1, lifted, X then Y LE
		0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // the 3 unused slots
		0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // reserved up to byte 40
		0x02, 0x00, 0x00, 0x00, // constant block
		0x00,                               // pad
		0x9A, 0x78, 0x56, 0x34, 0x12, 0x00, // timestamp LE (bytes 45-50)
		0, 0, // reserved
		0x00, 0x00, // flags LE (bytes 53-54), unset
		0, 0, 0, // reserved
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("multitouch report mismatch:\n got=%x\nwant=%x", got, want)
	}
}

// A report with one contact of identity 2 must be the one-finger report the other
// gestures send, byte for byte: both describe the same thing to the device.
func TestMultitouchReportWithOneContactMatchesTheOneFingerReport(t *testing.T) {
	multitouch, err := buildMultitouchReportTS([]Contact{{Identity: 2, Touching: true, X: 111, Y: 222}}, 77)
	if err != nil {
		t.Fatal(err)
	}
	if oneFinger := buildTouchscreenReportTS(stateContact, 111, 222, 77); !bytes.Equal(multitouch, oneFinger) {
		t.Errorf("reports differ:\n multitouch=%x\n one finger=%x", multitouch, oneFinger)
	}
}

func TestBuildMultitouchReportRejectsInvalidContacts(t *testing.T) {
	invalid := map[string][]Contact{
		"no contacts":        {},
		"too many contacts":  {{Identity: 0}, {Identity: 1}, {Identity: 2}, {Identity: 3}, {Identity: 4}, {Identity: 0}},
		"identity too high":  {{Identity: 5}},
		"duplicate identity": {{Identity: 1}, {Identity: 1}},
	}
	for name, contacts := range invalid {
		if _, err := buildMultitouchReportTS(contacts, 0); err == nil {
			t.Errorf("%s: the report was built", name)
		}
	}
}

// failingConn fails every Send from the given one on, to cut a gesture off halfway.
type failingConn struct {
	fakeConn
	failFrom int
}

func (f *failingConn) Send(data map[string]interface{}, flags ...uint32) error {
	if len(f.sent) >= f.failFrom {
		f.sent = append(f.sent, data)
		return errors.New("connection lost")
	}
	return f.fakeConn.Send(data, flags...)
}

func pinchContactState(report []byte, slot int) byte {
	return report[touchscreenContactsOffset+slot*touchscreenContactSize]
}

func TestPinchSequence(t *testing.T) {
	spec := pinchTestSpec(2, 0)
	spec.Duration = 4 * pinchSampleInterval
	plan := mustPlanPinch(t, spec)

	f := &fakeConn{}
	if err := newTestSession(f).Pinch(plan); err != nil {
		t.Fatal(err)
	}
	rs := f.reports()
	if len(rs) != len(plan.frames) {
		t.Fatalf("Pinch: want %d reports, got %d", len(plan.frames), len(rs))
	}
	for i, r := range rs {
		if r.serviceID != surfaceMainTouchscreen {
			t.Errorf("report %d: serviceID = %d, want %d", i, r.serviceID, surfaceMainTouchscreen)
		}
		if r.report[1] != 2 {
			t.Errorf("report %d carries %d contacts, want 2", i, r.report[1])
		}
		isLift := i == len(rs)-1
		wantFirst, wantSecond := contactTouchingBits|pinchIdentityFirst, contactTouchingBits|pinchIdentitySecond
		if isLift {
			wantFirst, wantSecond = pinchIdentityFirst, pinchIdentitySecond
		}
		if pinchContactState(r.report, 0) != wantFirst || pinchContactState(r.report, 1) != wantSecond {
			t.Errorf("report %d: states = %#x %#x, want %#x %#x", i,
				pinchContactState(r.report, 0), pinchContactState(r.report, 1), wantFirst, wantSecond)
		}
	}
}

func TestPinchLiftsTheFingersWhenAFrameFails(t *testing.T) {
	spec := pinchTestSpec(2, 0)
	spec.Duration = 4 * pinchSampleInterval
	plan := mustPlanPinch(t, spec)

	// The third report fails. The lift that follows fails as well on this
	// connection, but it must have been attempted.
	f := &failingConn{failFrom: 2}
	err := (&Session{hid: &Universal{conn: f}}).Pinch(plan)
	if err == nil {
		t.Fatal("a pinch with a failed frame reported success")
	}
	if len(f.sent) != 4 {
		t.Fatalf("%d reports were attempted, want 2 sent, the failed one and the lift", len(f.sent))
	}
	payload := f.sent[3]["payload"].(map[string]interface{})
	lift := payload["send"].(map[string]interface{})["_0"].([]byte)
	if pinchContactState(lift, 0) != pinchIdentityFirst || pinchContactState(lift, 1) != pinchIdentitySecond {
		t.Errorf("the report after the failure does not lift both fingers: states %#x %#x",
			pinchContactState(lift, 0), pinchContactState(lift, 1))
	}
}
