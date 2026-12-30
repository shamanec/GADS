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
	"net"
	"testing"
	"time"
)

// fakeConn is a minimal net.Conn that tracks whether Close was called.
type fakeConn struct {
	closed bool
}

func (f *fakeConn) Close() error                       { f.closed = true; return nil }
func (f *fakeConn) Read(b []byte) (int, error)         { return 0, nil }
func (f *fakeConn) Write(b []byte) (int, error)        { return 0, nil }
func (f *fakeConn) LocalAddr() net.Addr                { return nil }
func (f *fakeConn) RemoteAddr() net.Addr               { return nil }
func (f *fakeConn) SetDeadline(t time.Time) error      { return nil }
func (f *fakeConn) SetReadDeadline(t time.Time) error  { return nil }
func (f *fakeConn) SetWriteDeadline(t time.Time) error { return nil }

// --- AcquireLock / ReleaseLock ---

func TestAcquireLock_Success(t *testing.T) {
	d := &LocalHubDevice{}
	d.Mu.Lock()
	err := d.AcquireLock("alice", LockSourceUI)
	d.Mu.Unlock()

	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if d.InUseBy != "alice" || d.LockSource != LockSourceUI {
		t.Error("lock fields not set correctly")
	}
	if d.InUseTS == 0 {
		t.Error("InUseTS should be set")
	}
}

func TestAcquireLock_FailsWhenLockedByOther(t *testing.T) {
	d := &LocalHubDevice{}
	d.InUseWSConnection = &fakeConn{}
	d.InUseBy = "alice"
	d.InUseTS = time.Now().UnixMilli()

	d.Mu.Lock()
	err := d.AcquireLock("bob", LockSourceUI)
	d.Mu.Unlock()

	if err == nil {
		t.Fatal("expected error when device locked by another user")
	}
}

func TestAcquireLock_SameUserSucceeds(t *testing.T) {
	d := &LocalHubDevice{}
	d.InUseBy = "alice"
	d.InUseTS = time.Now().UnixMilli()

	d.Mu.Lock()
	err := d.AcquireLock("alice", LockSourceUI)
	d.Mu.Unlock()

	if err != nil {
		t.Fatalf("same user should be allowed to re-acquire, got: %v", err)
	}
}

func TestReleaseLock_ClearsAllFields(t *testing.T) {
	d := &LocalHubDevice{}
	conn := &fakeConn{}
	d.InUseWSConnection = conn
	d.InUseBy = "alice"
	d.InUseTS = time.Now().UnixMilli()
	d.LockSource = LockSourceUI
	d.LeaseExpiresAt = time.Now().Add(10 * time.Minute).UnixMilli()

	d.Mu.Lock()
	d.ReleaseLock()
	d.Mu.Unlock()

	if d.InUseBy != "" || d.InUseTS != 0 {
		t.Error("user fields should be cleared")
	}
	if d.LockSource != "" || d.LeaseExpiresAt != 0 {
		t.Error("lease fields should be cleared")
	}
	if d.InUseWSConnection != nil {
		t.Error("WS connection should be nil")
	}
	if !conn.closed {
		t.Error("WS connection should have been closed")
	}
}

// --- IsLocked ---

func TestIsLocked_UISession(t *testing.T) {
	d := &LocalHubDevice{}
	d.InUseWSConnection = &fakeConn{}

	d.Mu.RLock()
	locked := d.IsLocked()
	d.Mu.RUnlock()

	if !locked {
		t.Error("should be locked when WS connection present")
	}
}

func TestIsLocked_APILease(t *testing.T) {
	d := &LocalHubDevice{}
	d.LockSource = LockSourceAPI
	d.LeaseExpiresAt = time.Now().Add(5 * time.Minute).UnixMilli()

	d.Mu.RLock()
	locked := d.IsLocked()
	d.Mu.RUnlock()

	if !locked {
		t.Error("should be locked with active API lease")
	}
}

func TestIsLocked_ExpiredAPILease(t *testing.T) {
	d := &LocalHubDevice{}
	d.LockSource = LockSourceAPI
	d.LeaseExpiresAt = time.Now().Add(-1 * time.Minute).UnixMilli()

	d.Mu.RLock()
	locked := d.IsLocked()
	d.Mu.RUnlock()

	if locked {
		t.Error("should not be locked with expired API lease")
	}
}

func TestIsLocked_RecentTimestamp(t *testing.T) {
	d := &LocalHubDevice{}
	d.InUseTS = time.Now().UnixMilli()

	d.Mu.RLock()
	locked := d.IsLocked()
	d.Mu.RUnlock()

	if !locked {
		t.Error("should be locked with recent InUseTS")
	}
}

func TestIsLocked_StaleTimestamp(t *testing.T) {
	d := &LocalHubDevice{}
	d.InUseTS = time.Now().Add(-10 * time.Second).UnixMilli()

	d.Mu.RLock()
	locked := d.IsLocked()
	d.Mu.RUnlock()

	if locked {
		t.Error("should not be locked with stale InUseTS")
	}
}

func TestIsLocked_ZeroTimestamp(t *testing.T) {
	d := &LocalHubDevice{}

	d.Mu.RLock()
	locked := d.IsLocked()
	d.Mu.RUnlock()

	if locked {
		t.Error("should not be locked when InUseTS is zero")
	}
}

// --- IsLockedByOther ---

func TestIsLockedByOther_NotLocked(t *testing.T) {
	d := &LocalHubDevice{}

	d.Mu.RLock()
	result := d.IsLockedByOther("alice")
	d.Mu.RUnlock()

	if result {
		t.Error("should not be locked by other when InUseBy is empty")
	}
}

func TestIsLockedByOther_SameUser(t *testing.T) {
	d := &LocalHubDevice{}
	d.InUseBy = "alice"
	d.InUseWSConnection = &fakeConn{}

	d.Mu.RLock()
	result := d.IsLockedByOther("alice")
	d.Mu.RUnlock()

	if result {
		t.Error("should not report locked by other when same user")
	}
}

func TestIsLockedByOther_DifferentUser(t *testing.T) {
	d := &LocalHubDevice{}
	d.InUseBy = "alice"
	d.InUseWSConnection = &fakeConn{}

	d.Mu.RLock()
	result := d.IsLockedByOther("bob")
	d.Mu.RUnlock()

	if !result {
		t.Error("should be locked by other when different user holds WS session")
	}
}

// --- ReleaseLockIfNotHeld ---

func TestReleaseLockIfNotHeld_WithUISession(t *testing.T) {
	d := &LocalHubDevice{}
	conn := &fakeConn{}
	d.InUseWSConnection = conn
	d.InUseBy = "alice"
	d.InUseTS = time.Now().UnixMilli()

	d.Mu.Lock()
	d.ReleaseLockIfNotHeld()
	d.Mu.Unlock()

	if d.InUseBy == "" {
		t.Error("should not clear user when UI session is active")
	}
	if conn.closed {
		t.Error("should not close WS connection")
	}
}

func TestReleaseLockIfNotHeld_WithActiveLease(t *testing.T) {
	d := &LocalHubDevice{}
	d.LockSource = LockSourceAPI
	d.LeaseExpiresAt = time.Now().Add(5 * time.Minute).UnixMilli()
	d.InUseBy = "alice"
	d.InUseTS = time.Now().UnixMilli()

	d.Mu.Lock()
	d.ReleaseLockIfNotHeld()
	d.Mu.Unlock()

	if d.InUseBy == "" {
		t.Error("should not clear user when API lease is active")
	}
}

func TestReleaseLockIfNotHeld_NoHold(t *testing.T) {
	d := &LocalHubDevice{}
	d.InUseBy = "alice"
	d.InUseTS = time.Now().Add(-10 * time.Second).UnixMilli()

	d.Mu.Lock()
	d.ReleaseLockIfNotHeld()
	d.Mu.Unlock()

	if d.InUseBy != "" {
		t.Error("should clear user fields when not held by UI or API")
	}
}

// --- RefreshLock ---

func TestRefreshLock_UpdatesTimestamp(t *testing.T) {
	d := &LocalHubDevice{}
	d.InUseTS = 1000

	before := time.Now().UnixMilli()
	d.Mu.Lock()
	d.RefreshLock()
	d.Mu.Unlock()

	if d.InUseTS < before {
		t.Error("RefreshLock should update InUseTS to now")
	}
}

// --- SetWSConnection / ClearWSConnection ---

func TestSetAndClearWSConnection(t *testing.T) {
	d := &LocalHubDevice{}
	conn := &fakeConn{}

	d.Mu.Lock()
	d.SetWSConnection(conn)
	d.Mu.Unlock()

	if d.InUseWSConnection == nil {
		t.Error("connection should be set")
	}

	d.Mu.Lock()
	d.ClearWSConnection()
	d.Mu.Unlock()

	if d.InUseWSConnection != nil {
		t.Error("connection should be nil after clear")
	}
	if conn.closed {
		t.Error("ClearWSConnection should not close the connection")
	}
}

// --- IsLostForControl ---

func TestIsLostForControl(t *testing.T) {
	now := time.Now()
	providerSilenceLimit := 10 * time.Second

	testCases := []struct {
		name          string
		connected     bool
		providerState string
		lastUpdated   time.Time
		expectedLost  bool
	}{
		{name: "live device reported just now", connected: true, providerState: "live", lastUpdated: now.Add(-time.Second), expectedLost: false},
		{name: "live device within the silence limit", connected: true, providerState: "live", lastUpdated: now.Add(-9 * time.Second), expectedLost: false},
		{name: "provider silent past the limit", connected: true, providerState: "live", lastUpdated: now.Add(-11 * time.Second), expectedLost: true},
		{name: "device disconnected", connected: false, providerState: "live", lastUpdated: now, expectedLost: true},
		{name: "device being set up again", connected: true, providerState: "preparing", lastUpdated: now, expectedLost: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			d := &LocalHubDevice{
				Connected:            testCase.connected,
				ProviderState:        testCase.providerState,
				LastUpdatedTimestamp: testCase.lastUpdated.UnixMilli(),
			}
			if lost := d.IsLostForControl(now, providerSilenceLimit); lost != testCase.expectedLost {
				t.Errorf("IsLostForControl = %v, expected %v", lost, testCase.expectedLost)
			}
		})
	}
}

// --- IsHeldBy ---

func TestIsHeldBy(t *testing.T) {
	nowMS := time.Now().UnixMilli()
	testCases := []struct {
		name           string
		device         *LocalHubDevice
		user           string
		expectedIsHeld bool
	}{
		{
			name:           "remote control session of the user",
			device:         &LocalHubDevice{InUseBy: "alice", InUseWSConnection: &fakeConn{}},
			user:           "alice",
			expectedIsHeld: true,
		},
		{
			name:           "remote control session of another user",
			device:         &LocalHubDevice{InUseBy: "bob", InUseWSConnection: &fakeConn{}},
			user:           "alice",
			expectedIsHeld: false,
		},
		{
			name:           "automation session of the user",
			device:         &LocalHubDevice{InUseBy: "alice", IsRunningAutomation: true},
			user:           "alice",
			expectedIsHeld: true,
		},
		{
			name:           "API lease of the user",
			device:         &LocalHubDevice{InUseBy: "alice", LockSource: LockSourceAPI, LeaseExpiresAt: nowMS + 60_000},
			user:           "alice",
			expectedIsHeld: true,
		},
		{
			name:           "stale holder left over from an ended session",
			device:         &LocalHubDevice{InUseBy: "alice", InUseTS: nowMS - 60_000},
			user:           "alice",
			expectedIsHeld: false,
		},
		{
			name:           "empty user never holds a device",
			device:         &LocalHubDevice{IsRunningAutomation: true},
			user:           "",
			expectedIsHeld: false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if isHeld := testCase.device.IsHeldBy(testCase.user); isHeld != testCase.expectedIsHeld {
				t.Errorf("IsHeldBy(%q) = %v, expected %v", testCase.user, isHeld, testCase.expectedIsHeld)
			}
		})
	}
}

// --- Observers ---

func TestObserverUsernames(t *testing.T) {
	device := &LocalHubDevice{}
	if usernames := device.ObserverUsernames(); len(usernames) != 0 {
		t.Fatalf("expected no observers on a new device, got %v", usernames)
	}

	device.AddObserver("stream-1", "zoe")
	device.AddObserver("stream-2", "alice")
	// The same user observing in a second tab is listed once
	device.AddObserver("stream-3", "zoe")

	usernames := device.ObserverUsernames()
	if len(usernames) != 2 || usernames[0] != "alice" || usernames[1] != "zoe" {
		t.Fatalf("expected [alice zoe], got %v", usernames)
	}

	device.RemoveObserver("stream-1")
	if usernames := device.ObserverUsernames(); len(usernames) != 2 {
		t.Fatalf("zoe still observes in another stream, expected 2 observers, got %v", usernames)
	}

	device.RemoveObserver("stream-3")
	device.RemoveObserver("stream-2")
	if usernames := device.ObserverUsernames(); len(usernames) != 0 {
		t.Fatalf("expected no observers after all streams closed, got %v", usernames)
	}
}
