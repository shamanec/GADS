/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package router

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"GADS/common/db"
	"GADS/common/models"
	"GADS/hub/config"
	"GADS/hub/devices"

	"github.com/gin-gonic/gin"
	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
	"github.com/stretchr/testify/require"
)

// fakeStreamProvider serves an endless stream of text lines, one every few
// milliseconds, on any path, and remembers which paths were requested
type fakeStreamProvider struct {
	server         *httptest.Server
	mu             sync.Mutex
	requestedPaths []string
}

func newFakeStreamProvider(t *testing.T) *fakeStreamProvider {
	t.Helper()
	provider := &fakeStreamProvider{}
	// Closed when the test ends - streams relayed through the fake tunnel do not
	// always see their client go away, so they are stopped explicitly
	stopStreams := make(chan struct{})
	provider.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provider.mu.Lock()
		provider.requestedPaths = append(provider.requestedPaths, r.URL.Path)
		provider.mu.Unlock()

		w.WriteHeader(http.StatusOK)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-stopStreams:
				return
			case <-ticker.C:
				if _, err := w.Write([]byte("frame\n")); err != nil {
					return
				}
				w.(http.Flusher).Flush()
			}
		}
	}))
	t.Cleanup(func() {
		close(stopStreams)
		provider.server.CloseClientConnections()
		provider.server.Close()
	})
	return provider
}

func (p *fakeStreamProvider) paths() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.requestedPaths...)
}

// observeTestSetup enables authentication, points the hub at a store with a default
// workspace and returns that workspace's id
func observeTestSetup(t *testing.T) string {
	t.Helper()
	gin.SetMode(gin.TestMode)

	originalConfig := config.GlobalHubConfig
	config.GlobalHubConfig = &models.HubConfig{AuthEnabled: true}
	t.Cleanup(func() { config.GlobalHubConfig = originalConfig })

	originalInterval := observePermissionCheckInterval
	observePermissionCheckInterval = 20 * time.Millisecond
	t.Cleanup(func() { observePermissionCheckInterval = originalInterval })

	return useTestStore(t)
}

// newObserveServer serves DeviceObserveHandler for the given user, standing in for
// the auth middleware that puts the user's name and role on the context
func newObserveServer(t *testing.T, username, role string) *httptest.Server {
	t.Helper()
	router := gin.New()
	router.GET("/devices/observe/:udid/*path", func(c *gin.Context) {
		c.Set("username", username)
		c.Set("role", role)
		DeviceObserveHandler(c)
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server
}

// addObservableDevice registers an available device behind the fake provider
func addObservableDevice(t *testing.T, udid, workspaceID string, provider *fakeStreamProvider) *devices.LocalHubDevice {
	t.Helper()
	providerNickname := "unreachable-provider"
	if provider != nil {
		providerNickname = fakeProviderFor(provider.server.Listener.Addr().String())
	}
	hubDevice := &devices.LocalHubDevice{
		Device:    models.DBDevice{UDID: udid, WorkspaceID: workspaceID, Provider: providerNickname},
		Available: true,
	}
	devices.HubDeviceStore.Set(udid, hubDevice)
	t.Cleanup(func() { devices.HubDeviceStore.Delete(udid) })
	return hubDevice
}

func observerCount(device *devices.LocalHubDevice) int {
	device.Mu.RLock()
	defer device.Mu.RUnlock()
	return len(device.ObserverUsernames())
}

func TestDeviceObserveRejectsPathsThatAreNotStreams(t *testing.T) {
	workspaceID := observeTestSetup(t)
	addObservableDevice(t, "observe-not-a-stream", workspaceID, nil)
	server := newObserveServer(t, "admin", "admin")

	for _, path := range []string{"/tap", "/typeText", "/info", "/android-stream-mjpeg/../tap"} {
		response, err := http.Get(server.URL + "/devices/observe/observe-not-a-stream" + path)
		require.NoError(t, err)
		response.Body.Close()
		require.NotEqual(t, http.StatusOK, response.StatusCode, "path %s must not be proxied", path)
	}
}

func TestDeviceObservePermissions(t *testing.T) {
	workspaceID := observeTestSetup(t)

	t.Run("user cannot observe a device they do not hold", func(t *testing.T) {
		addObservableDevice(t, "observe-not-held", workspaceID, nil)
		require.NoError(t, addTestUser("alice", workspaceID))
		server := newObserveServer(t, "alice", "user")

		response, err := http.Get(server.URL + "/devices/observe/observe-not-held/android-stream-mjpeg")
		require.NoError(t, err)
		response.Body.Close()
		require.Equal(t, http.StatusForbidden, response.StatusCode)
	})

	t.Run("user cannot observe another user's session", func(t *testing.T) {
		hubDevice := addObservableDevice(t, "observe-held-by-other", workspaceID, nil)
		hubDevice.InUseBy = "bob"
		hubDevice.IsRunningAutomation = true
		require.NoError(t, addTestUser("alice", workspaceID))
		server := newObserveServer(t, "alice", "user")

		response, err := http.Get(server.URL + "/devices/observe/observe-held-by-other/android-stream-mjpeg")
		require.NoError(t, err)
		response.Body.Close()
		require.Equal(t, http.StatusForbidden, response.StatusCode)
	})

	t.Run("user cannot observe a device outside their workspaces", func(t *testing.T) {
		hubDevice := addObservableDevice(t, "observe-other-workspace", "some-other-workspace", nil)
		hubDevice.InUseBy = "carol"
		hubDevice.IsRunningAutomation = true
		require.NoError(t, addTestUser("carol", workspaceID))
		server := newObserveServer(t, "carol", "user")

		response, err := http.Get(server.URL + "/devices/observe/observe-other-workspace/android-stream-mjpeg")
		require.NoError(t, err)
		response.Body.Close()
		require.Equal(t, http.StatusForbidden, response.StatusCode)
	})

	t.Run("unavailable device cannot be observed", func(t *testing.T) {
		hubDevice := addObservableDevice(t, "observe-unavailable", workspaceID, nil)
		hubDevice.Available = false
		server := newObserveServer(t, "admin", "admin")

		response, err := http.Get(server.URL + "/devices/observe/observe-unavailable/android-stream-mjpeg")
		require.NoError(t, err)
		response.Body.Close()
		require.Equal(t, http.StatusUnprocessableEntity, response.StatusCode)
	})
}

// An admin observes any device. The stream comes from the provider's stream endpoint,
// the observer is tracked while it is open, and the device lock is left alone.
func TestDeviceObserveAdminStreamsWithoutTouchingTheLock(t *testing.T) {
	workspaceID := observeTestSetup(t)
	provider := newFakeStreamProvider(t)
	hubDevice := addObservableDevice(t, "observe-admin", workspaceID, provider)
	// Another user's remote control session, idle for a while
	lastActionTS := time.Now().Add(-10 * time.Minute).UnixMilli()
	inUseTS := time.Now().Add(-time.Minute).UnixMilli()
	hubDevice.InUseBy = "bob"
	hubDevice.InUseTS = inUseTS
	hubDevice.LastActionTS = lastActionTS
	// Stands in for the remote control websocket - only its presence matters
	remoteControlConn, otherPipeEnd := net.Pipe()
	t.Cleanup(func() { remoteControlConn.Close(); otherPipeEnd.Close() })
	hubDevice.InUseWSConnection = remoteControlConn

	server := newObserveServer(t, "admin", "admin")
	response, err := http.Get(server.URL + "/devices/observe/observe-admin/android-webrtc")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode)

	reader := bufio.NewReader(response.Body)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "frame\n", line)

	require.Equal(t, []string{"/device/observe-admin/android-webrtc"}, provider.paths())
	require.Equal(t, 1, observerCount(hubDevice))
	hubDevice.Mu.RLock()
	require.Equal(t, []string{"admin"}, hubDevice.ObserverUsernames())
	require.Equal(t, inUseTS, hubDevice.InUseTS, "observing must not refresh the lock")
	require.Equal(t, lastActionTS, hubDevice.LastActionTS, "observing must not count as activity")
	hubDevice.Mu.RUnlock()

	response.Body.Close()
	require.Eventually(t, func() bool { return observerCount(hubDevice) == 0 }, 2*time.Second, 10*time.Millisecond,
		"the observer must be forgotten when the stream closes")
}

// A user observes their own automation session, and the stream ends by itself once
// the session is over.
func TestDeviceObserveStreamEndsWhenUserStopsHoldingTheDevice(t *testing.T) {
	workspaceID := observeTestSetup(t)
	provider := newFakeStreamProvider(t)
	hubDevice := addObservableDevice(t, "observe-own-automation", workspaceID, provider)
	hubDevice.InUseBy = "alice"
	hubDevice.IsRunningAutomation = true
	require.NoError(t, addTestUser("alice", workspaceID))

	server := newObserveServer(t, "alice", "user")
	response, err := http.Get(server.URL + "/devices/observe/observe-own-automation/ios-stream-mjpeg")
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)

	reader := bufio.NewReader(response.Body)
	_, err = reader.ReadString('\n')
	require.NoError(t, err)

	// The automation session ends
	hubDevice.Mu.Lock()
	hubDevice.IsRunningAutomation = false
	hubDevice.InUseBy = ""
	hubDevice.Mu.Unlock()

	streamEnded := make(chan struct{})
	go func() {
		defer close(streamEnded)
		for {
			if _, readErr := reader.ReadString('\n'); readErr != nil {
				return
			}
		}
	}()
	select {
	case <-streamEnded:
	case <-time.After(2 * time.Second):
		t.Fatal("the stream was not closed after the user stopped holding the device")
	}
	require.Eventually(t, func() bool { return observerCount(hubDevice) == 0 }, 2*time.Second, 10*time.Millisecond)
}

// The WebRTC signalling of an Android device is a websocket - it is relayed like the
// MJPEG stream and closed the same way when the user stops holding the device.
func TestDeviceObserveWebsocketEndsWhenUserStopsHoldingTheDevice(t *testing.T) {
	workspaceID := observeTestSetup(t)

	stopSignalling := make(chan struct{})
	signallingServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, _, err := ws.UpgradeHTTP(r, w)
		if err != nil {
			return
		}
		defer conn.Close()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopSignalling:
				return
			case <-ticker.C:
				if err := wsutil.WriteServerText(conn, []byte(`{"type":"candidate"}`)); err != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(func() {
		close(stopSignalling)
		signallingServer.CloseClientConnections()
		signallingServer.Close()
	})

	udid := "observe-webrtc-signalling"
	hubDevice := &devices.LocalHubDevice{
		Device: models.DBDevice{
			UDID:        udid,
			WorkspaceID: workspaceID,
			Provider:    fakeProviderFor(signallingServer.Listener.Addr().String()),
		},
		Available:           true,
		InUseBy:             "alice",
		IsRunningAutomation: true,
	}
	devices.HubDeviceStore.Set(udid, hubDevice)
	t.Cleanup(func() { devices.HubDeviceStore.Delete(udid) })
	require.NoError(t, addTestUser("alice", workspaceID))

	server := newObserveServer(t, "alice", "user")
	dialContext, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDial()
	socketURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/devices/observe/" + udid + "/android-webrtc"
	conn, _, _, err := ws.Dial(dialContext, socketURL)
	require.NoError(t, err)
	defer conn.Close()

	message, err := wsutil.ReadServerText(conn)
	require.NoError(t, err)
	require.Equal(t, `{"type":"candidate"}`, string(message))
	require.Equal(t, 1, observerCount(hubDevice))

	hubDevice.Mu.Lock()
	hubDevice.IsRunningAutomation = false
	hubDevice.InUseBy = ""
	hubDevice.Mu.Unlock()

	conn.SetReadDeadline(time.Now().Add(2 * time.Second)) //nolint:errcheck
	for {
		_, readErr := wsutil.ReadServerText(conn)
		if readErr == nil {
			continue
		}
		var netErr net.Error
		require.False(t, errors.As(readErr, &netErr) && netErr.Timeout(),
			"the websocket was not closed after the user stopped holding the device")
		break
	}
	require.Eventually(t, func() bool { return observerCount(hubDevice) == 0 }, 2*time.Second, 10*time.Millisecond)
}

// The remote control session is told who observes the device, whenever that changes.
func TestDeviceInUseWSReportsObservers(t *testing.T) {
	gin.SetMode(gin.TestMode)

	udid := "in-use-ws-observers"
	hubDevice := &devices.LocalHubDevice{
		Device:               models.DBDevice{UDID: udid},
		Connected:            true,
		ProviderState:        "live",
		LastUpdatedTimestamp: time.Now().UnixMilli(),
		LastActionTS:         time.Now().UnixMilli(),
	}
	devices.HubDeviceStore.Set(udid, hubDevice)
	t.Cleanup(func() { devices.HubDeviceStore.Delete(udid) })

	// Keep the provider looking alive for the session's device checks
	stopReporting := make(chan struct{})
	t.Cleanup(func() { close(stopReporting) })
	go func() {
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopReporting:
				return
			case <-ticker.C:
				hubDevice.Mu.Lock()
				hubDevice.LastUpdatedTimestamp = time.Now().UnixMilli()
				hubDevice.Mu.Unlock()
			}
		}
	}()

	router := gin.New()
	router.GET("/devices/control/:udid/in-use", func(c *gin.Context) {
		runDeviceInUseSession(c, c.Param("udid"), "tester", "")
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	dialContext, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDial()
	conn, _, _, err := ws.Dial(dialContext, "ws"+strings.TrimPrefix(server.URL, "http")+"/devices/control/"+udid+"/in-use")
	require.NoError(t, err)
	defer conn.Close()

	// readObservers returns the next observers message, skipping pings
	readObservers := func() []string {
		conn.SetReadDeadline(time.Now().Add(5 * time.Second)) //nolint:errcheck
		for {
			message, readErr := wsutil.ReadServerText(conn)
			require.NoError(t, readErr)
			if string(message) == "ping" {
				continue
			}
			var observersMessage deviceObserversMessage
			require.NoError(t, json.Unmarshal(message, &observersMessage))
			require.Equal(t, "observers", observersMessage.Type)
			return observersMessage.Observers
		}
	}

	hubDevice.Mu.Lock()
	hubDevice.AddObserver("stream-1", "admin")
	hubDevice.Mu.Unlock()
	require.Equal(t, []string{"admin"}, readObservers())

	hubDevice.Mu.Lock()
	hubDevice.RemoveObserver("stream-1")
	hubDevice.Mu.Unlock()
	require.Empty(t, readObservers())
}

// addTestUser stores a user assigned to the workspace
func addTestUser(username, workspaceID string) error {
	return db.GlobalStore.AddOrUpdateUser(models.User{
		Username:     username,
		Password:     "password",
		Role:         "user",
		WorkspaceIDs: []string{workspaceID},
	})
}
