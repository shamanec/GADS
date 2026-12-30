package hid

import (
	"encoding/binary"
	"io"
	"testing"
	"time"
)

// fakeConn is an in-package stand-in for *xpc.Connection that records every
// Send and replays queued replies, so the gesture/keyboard sequencing can be
// asserted without a device.
type fakeConn struct {
	sent    []map[string]interface{}
	replies []map[string]interface{}
	closed  bool
}

func (f *fakeConn) Send(data map[string]interface{}, _ ...uint32) error {
	f.sent = append(f.sent, data)
	return nil
}

func (f *fakeConn) ReceiveOnServerClientStream() (map[string]interface{}, error) {
	if len(f.replies) == 0 {
		return nil, io.EOF
	}
	r := f.replies[0]
	f.replies = f.replies[1:]
	return r, nil
}

func (f *fakeConn) Close() error { f.closed = true; return nil }

// sentReport is one decoded HID report Send carried (payload.send._0/_1).
type sentReport struct {
	serviceID uint64
	report    []byte
}

// reports extracts the HID reports from recorded Sends, ignoring non-report
// messages such as createService.
func (f *fakeConn) reports() []sentReport {
	var out []sentReport
	for _, m := range f.sent {
		payload, ok := m["payload"].(map[string]interface{})
		if !ok {
			continue
		}
		send, ok := payload["send"].(map[string]interface{})
		if !ok {
			continue
		}
		report, _ := send["_0"].([]byte)
		id, _ := send["_1"].(uint64)
		out = append(out, sentReport{id, report})
	}
	return out
}

// newTestSession wires a Session straight to a fake connection, bypassing the
// tunnel so the report sequencing can be exercised in isolation.
func newTestSession(f *fakeConn) *Session {
	return &Session{hid: &Universal{conn: f}}
}

func tsState(r []byte) byte { return r[3] }
func tsX(r []byte) uint16   { return binary.LittleEndian.Uint16(r[4:]) }
func tsY(r []byte) uint16   { return binary.LittleEndian.Uint16(r[6:]) }
func digX(r []byte) int32   { return int32(binary.LittleEndian.Uint32(r[1:])) }
func digY(r []byte) int32   { return int32(binary.LittleEndian.Uint32(r[5:])) }
func kbHasUsage(r []byte, u byte) bool {
	return r[1+int(u)/8]&(1<<(u%8)) != 0
}

func TestTapSequence(t *testing.T) {
	f := &fakeConn{}
	s := newTestSession(f)
	if err := s.Tap(111, 222); err != nil {
		t.Fatal(err)
	}
	rs := f.reports()
	if len(rs) != 2 {
		t.Fatalf("Tap: want 2 reports, got %d", len(rs))
	}
	for i, r := range rs {
		if r.serviceID != surfaceMainTouchscreen {
			t.Errorf("report %d: serviceID = %d, want %d", i, r.serviceID, surfaceMainTouchscreen)
		}
		if r.report[0] != touchscreenReportID {
			t.Errorf("report %d: reportID = %#x, want %#x", i, r.report[0], touchscreenReportID)
		}
		if tsX(r.report) != 111 || tsY(r.report) != 222 {
			t.Errorf("report %d: coords = (%d,%d), want (111,222)", i, tsX(r.report), tsY(r.report))
		}
	}
	if tsState(rs[0].report) != stateContact {
		t.Errorf("first report state = %#x, want contact %#x", tsState(rs[0].report), stateContact)
	}
	if tsState(rs[1].report) != stateRelease {
		t.Errorf("last report state = %#x, want release %#x", tsState(rs[1].report), stateRelease)
	}
}

func TestDoubleTapSequence(t *testing.T) {
	f := &fakeConn{}
	s := newTestSession(f)
	if err := s.DoubleTap(40, 80); err != nil {
		t.Fatal(err)
	}
	rs := f.reports()
	// Two taps, each a contact then a release.
	if len(rs) != 4 {
		t.Fatalf("DoubleTap: want 4 reports, got %d", len(rs))
	}
	wantStates := []byte{stateContact, stateRelease, stateContact, stateRelease}
	for i, r := range rs {
		if r.serviceID != surfaceMainTouchscreen {
			t.Errorf("report %d: serviceID = %d, want %d", i, r.serviceID, surfaceMainTouchscreen)
		}
		if tsX(r.report) != 40 || tsY(r.report) != 80 {
			t.Errorf("report %d: coords = (%d,%d), want (40,80)", i, tsX(r.report), tsY(r.report))
		}
		if tsState(r.report) != wantStates[i] {
			t.Errorf("report %d: state = %#x, want %#x", i, tsState(r.report), wantStates[i])
		}
	}
}

func TestDragAndDropSequence(t *testing.T) {
	f := &fakeConn{}
	s := newTestSession(f)
	const steps = 4
	// A multi-interval lift must hold in place before moving; then the move
	// samples; then a single release at the destination.
	if err := s.DragAndDrop(0, 0, 100, 200, 5*longPressRefresh, steps, 4*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	rs := f.reports()
	if len(rs) < steps+2 {
		t.Fatalf("DragAndDrop: want at least %d reports, got %d", steps+2, len(rs))
	}
	for i, r := range rs {
		if r.serviceID != surfaceMainTouchscreen {
			t.Errorf("report %d: serviceID = %d, want touchscreen %d", i, r.serviceID, surfaceMainTouchscreen)
		}
	}
	// Picks up at the start, holding in place (>=2 contacts at the origin).
	originContacts := 0
	for _, r := range rs {
		if tsState(r.report) == stateContact && tsX(r.report) == 0 && tsY(r.report) == 0 {
			originContacts++
		}
	}
	if originContacts < 2 {
		t.Errorf("DragAndDrop: want the lift held in place (>=2 contacts at origin), got %d", originContacts)
	}
	if tsState(rs[0].report) != stateContact || tsX(rs[0].report) != 0 || tsY(rs[0].report) != 0 {
		t.Errorf("first report = (%#x,%d,%d), want contact at (0,0)", tsState(rs[0].report), tsX(rs[0].report), tsY(rs[0].report))
	}
	// Lands on the destination and the single release is there.
	end := rs[len(rs)-1]
	if tsState(end.report) != stateRelease || tsX(end.report) != 100 || tsY(end.report) != 200 {
		t.Errorf("final report = (%#x,%d,%d), want release at (100,200)", tsState(end.report), tsX(end.report), tsY(end.report))
	}
	for i, r := range rs[:len(rs)-1] {
		if tsState(r.report) == stateRelease {
			t.Errorf("report %d released before the drop", i)
		}
	}
	if tsX(rs[len(rs)-2].report) != 100 || tsY(rs[len(rs)-2].report) != 200 {
		t.Errorf("report before release = (%d,%d), want contact landed at (100,200)", tsX(rs[len(rs)-2].report), tsY(rs[len(rs)-2].report))
	}
}

func TestTouchAndHoldSequence(t *testing.T) {
	f := &fakeConn{}
	s := newTestSession(f)
	// A hold several refresh intervals long must emit multiple contact samples
	// (distinguishing it from a quick tap) before the single release.
	if err := s.TouchAndHold(50, 60, 5*longPressRefresh); err != nil {
		t.Fatal(err)
	}
	rs := f.reports()
	if len(rs) < 3 {
		t.Fatalf("TouchAndHold: want at least 3 reports, got %d", len(rs))
	}
	last := len(rs) - 1
	contacts := 0
	for i, r := range rs {
		if r.serviceID != surfaceMainTouchscreen {
			t.Errorf("report %d: serviceID = %d, want %d", i, r.serviceID, surfaceMainTouchscreen)
		}
		if tsX(r.report) != 50 || tsY(r.report) != 60 {
			t.Errorf("report %d: coords = (%d,%d), want (50,60)", i, tsX(r.report), tsY(r.report))
		}
		if i == last {
			if tsState(r.report) != stateRelease {
				t.Errorf("last report state = %#x, want release %#x", tsState(r.report), stateRelease)
			}
			continue
		}
		if tsState(r.report) != stateContact {
			t.Errorf("report %d state = %#x, want contact %#x", i, tsState(r.report), stateContact)
		}
		contacts++
	}
	if contacts < 2 {
		t.Errorf("TouchAndHold: want the contact refreshed (>=2 contacts), got %d", contacts)
	}
}

func TestDragSequence(t *testing.T) {
	f := &fakeConn{}
	s := newTestSession(f)
	const steps = 4
	if err := s.Drag(0, 0, 100, 200, steps, 4*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	rs := f.reports()
	// steps interpolated contacts + a final landing contact + the release.
	if want := steps + 2; len(rs) != want {
		t.Fatalf("Drag: want %d reports, got %d", want, len(rs))
	}
	for i, r := range rs {
		if r.serviceID != surfaceMainTouchscreen {
			t.Errorf("report %d: serviceID = %d, want touchscreen %d", i, r.serviceID, surfaceMainTouchscreen)
		}
	}
	if tsState(rs[0].report) != stateContact || tsX(rs[0].report) != 0 || tsY(rs[0].report) != 0 {
		t.Errorf("first report = (%#x,%d,%d), want contact at (0,0)", tsState(rs[0].report), tsX(rs[0].report), tsY(rs[0].report))
	}
	land := rs[len(rs)-2]
	if tsState(land.report) != stateContact || tsX(land.report) != 100 || tsY(land.report) != 200 {
		t.Errorf("landing report = (%#x,%d,%d), want contact at (100,200)", tsState(land.report), tsX(land.report), tsY(land.report))
	}
	end := rs[len(rs)-1]
	if tsState(end.report) != stateRelease || tsX(end.report) != 100 || tsY(end.report) != 200 {
		t.Errorf("final report = (%#x,%d,%d), want release at (100,200)", tsState(end.report), tsX(end.report), tsY(end.report))
	}
}

func TestSwipeSequence(t *testing.T) {
	f := &fakeConn{}
	s := newTestSession(f)
	const steps = 4
	if err := s.Swipe(10, 20, 90, 180, steps, 4*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	rs := f.reports()
	if want := steps + 1; len(rs) != want {
		t.Fatalf("Swipe: want %d reports, got %d", want, len(rs))
	}
	for i, r := range rs {
		if r.serviceID != surfaceGesture {
			t.Errorf("report %d: serviceID = %d, want gesture %d", i, r.serviceID, surfaceGesture)
		}
		if r.report[0] != digitizerReportID {
			t.Errorf("report %d: reportID = %#x, want %#x", i, r.report[0], digitizerReportID)
		}
	}
	if digX(rs[0].report) != 10 || digY(rs[0].report) != 20 {
		t.Errorf("first report = (%d,%d), want (10,20)", digX(rs[0].report), digY(rs[0].report))
	}
	end := rs[len(rs)-1]
	if digX(end.report) != 90 || digY(end.report) != 180 {
		t.Errorf("last report = (%d,%d), want (90,180)", digX(end.report), digY(end.report))
	}
}

func TestPressKeysModifierFirst(t *testing.T) {
	f := &fakeConn{replies: []map[string]interface{}{{"serviceID": keyboardServiceID}}}
	s := newTestSession(f)
	cmd := modifierKeys["cmd"]
	a := asciiToHID['a'].usage
	if err := s.PressKeys(cmd, a); err != nil {
		t.Fatal(err)
	}
	if s.keyboardID != keyboardServiceID {
		t.Errorf("keyboardID = %#x, want %#x after registration", s.keyboardID, keyboardServiceID)
	}
	rs := f.reports()
	if len(rs) != 3 {
		t.Fatalf("PressKeys: want 3 reports (mod-only, mod+key, release), got %d", len(rs))
	}
	for i, r := range rs {
		if r.serviceID != keyboardServiceID {
			t.Errorf("report %d: serviceID = %#x, want keyboard %#x", i, r.serviceID, keyboardServiceID)
		}
		if r.report[0] != keyboardReportID {
			t.Errorf("report %d: reportID = %#x, want %#x", i, r.report[0], keyboardReportID)
		}
	}
	// The modifier must be asserted alone first, so the device latches it before
	// the key arrives (the cmd+a-types-"a" fix).
	if !kbHasUsage(rs[0].report, cmd) || kbHasUsage(rs[0].report, a) {
		t.Errorf("first report must hold the modifier alone, got cmd=%v a=%v", kbHasUsage(rs[0].report, cmd), kbHasUsage(rs[0].report, a))
	}
	if !kbHasUsage(rs[1].report, cmd) || !kbHasUsage(rs[1].report, a) {
		t.Errorf("second report must hold modifier+key together")
	}
	if kbHasUsage(rs[2].report, cmd) || kbHasUsage(rs[2].report, a) {
		t.Errorf("final report must release all keys")
	}
}

func TestTypeShiftSequence(t *testing.T) {
	f := &fakeConn{replies: []map[string]interface{}{{"serviceID": keyboardServiceID}}}
	s := newTestSession(f)
	if err := s.Type("A"); err != nil {
		t.Fatal(err)
	}
	rs := f.reports()
	// Shifted char: Shift-only, then Shift+key, then release.
	if len(rs) != 3 {
		t.Fatalf("Type(\"A\"): want 3 reports, got %d", len(rs))
	}
	a := asciiToHID['a'].usage // 'A' is the same physical key as 'a' plus Shift
	if !kbHasUsage(rs[0].report, keyLeftShift) || kbHasUsage(rs[0].report, a) {
		t.Errorf("first report must hold Shift alone")
	}
	if !kbHasUsage(rs[1].report, keyLeftShift) || !kbHasUsage(rs[1].report, a) {
		t.Errorf("second report must hold Shift+key")
	}
	if kbHasUsage(rs[2].report, keyLeftShift) || kbHasUsage(rs[2].report, a) {
		t.Errorf("final report must release all keys")
	}
}

// TestEdgeDragResetsGestureState pins the tail of an edge gesture: the reports
// carry the flags of the edge they started on and the sequence ends with a
// resetGestureState for the surface, which is what keeps the device from
// stuttering afterwards.
func TestEdgeDragResetsGestureState(t *testing.T) {
	f := &fakeConn{}
	s := newTestSession(f)

	if err := s.EdgeDrag(EdgeTop, 57671, 0, 57671, 32767, 2, 0); err != nil {
		t.Fatalf("EdgeDrag: %v", err)
	}

	wantFlags := TouchEdgeFlags(EdgeTop)
	for i, r := range f.reports() {
		if got := binary.LittleEndian.Uint16(r.report[53:]); got != wantFlags {
			t.Fatalf("report %d flags = %#04x, want %#04x", i, got, wantFlags)
		}
	}

	last := f.sent[len(f.sent)-1]
	payload, ok := last["payload"].(map[string]interface{})
	if !ok {
		t.Fatalf("last message has no payload: %+v", last)
	}
	reset, ok := payload["resetGestureState"].(map[string]interface{})
	if !ok {
		t.Fatalf("EdgeDrag did not end with resetGestureState, got %+v", payload)
	}
	if reset["_0"] != surfaceMainTouchscreen {
		t.Fatalf("resetGestureState surface = %v, want %v", reset["_0"], surfaceMainTouchscreen)
	}
}
