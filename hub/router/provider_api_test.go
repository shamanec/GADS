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
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"GADS/common/models"
	"GADS/hub/auth"
	"GADS/hub/devices"
)

// sendProviderUpdateAs posts a provider update as if it was authenticated by the
// given provider, whose tunnel to the hub is up.
func sendProviderUpdateAs(t *testing.T, authenticatedNickname string, payload models.ProviderData) *httptest.ResponseRecorder {
	t.Helper()
	return sendProviderUpdate(t, authenticatedNickname, true, payload)
}

// sendProviderUpdate posts a provider update as if it was authenticated by the given
// provider. tunnelUp tells whether the hub can currently reach that provider.
func sendProviderUpdate(t *testing.T, authenticatedNickname string, tunnelUp bool, payload models.ProviderData) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)

	originalTouch := touchProviderLastUpdated
	touchProviderLastUpdated = func(string) error { return nil }
	defer func() { touchProviderLastUpdated = originalTouch }()

	originalReachable := providerReachable
	providerReachable = func(string) bool { return tunnelUp }
	defer func() { providerReachable = originalReachable }()

	router := gin.New()
	router.Use(func(c *gin.Context) {
		auth.SetAuthenticatedProviderNickname(c, authenticatedNickname)
	})
	router.POST("/provider-update", ProviderUpdate)

	body, err := json.Marshal(payload)
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/provider-update", bytes.NewReader(body)))
	return recorder
}

func TestProviderUpdateOnlyTouchesOwnDevices(t *testing.T) {
	const deviceUdid = "owned-by-provider-a"

	devices.HubDeviceStore.Set(deviceUdid, &devices.LocalHubDevice{
		Device: models.DBDevice{UDID: deviceUdid, Provider: "provider-a"},
	})
	defer devices.HubDeviceStore.Delete(deviceUdid)

	liveUpdate := []models.ProviderDeviceSync{{UDID: deviceUdid, Connected: true, ProviderState: "live"}}

	t.Run("another provider cannot report on the device", func(t *testing.T) {
		recorder := sendProviderUpdateAs(t, "provider-b", models.ProviderData{
			// The payload claims to be the owner - only the authenticated identity counts
			ProviderData: models.Provider{Nickname: "provider-a"},
			DeviceData:   liveUpdate,
		})
		assert.Equal(t, http.StatusOK, recorder.Code)

		hubDevice, _ := devices.HubDeviceStore.Get(deviceUdid)
		assert.False(t, hubDevice.Connected)
		assert.Empty(t, hubDevice.ProviderState)
	})

	t.Run("the owning provider can", func(t *testing.T) {
		recorder := sendProviderUpdateAs(t, "provider-a", models.ProviderData{
			ProviderData: models.Provider{Nickname: "provider-a"},
			DeviceData:   liveUpdate,
		})
		assert.Equal(t, http.StatusOK, recorder.Code)

		hubDevice, _ := devices.HubDeviceStore.Get(deviceUdid)
		assert.True(t, hubDevice.Connected)
		assert.Equal(t, "live", hubDevice.ProviderState)
	})
}

func TestProviderUpdateWithoutTunnelMarksDevicesDisconnected(t *testing.T) {
	const deviceUdid = "device-behind-lost-tunnel"

	hubDevice := &devices.LocalHubDevice{
		Device:              models.DBDevice{UDID: deviceUdid, Provider: "provider-a"},
		Connected:           true,
		ProviderState:       "live",
		IsRunningAutomation: true,
		SessionID:           "session-on-lost-provider",
	}
	devices.HubDeviceStore.Set(deviceUdid, hubDevice)
	defer devices.HubDeviceStore.Delete(deviceUdid)

	// The provider is alive and still reports the device as connected, but the hub
	// has no tunnel to it - nothing could be done with the device
	sendProviderUpdate(t, "provider-a", false, models.ProviderData{
		ProviderData: models.Provider{Nickname: "provider-a"},
		DeviceData:   []models.ProviderDeviceSync{{UDID: deviceUdid, Connected: true, ProviderState: "live"}},
	})

	assert.False(t, hubDevice.Connected)
	assert.False(t, hubDevice.IsAvailableForAutomation, "an unreachable device must not be handed out for automation")
	assert.False(t, hubDevice.IsRunningAutomation, "its automation session cannot continue and is released")

	// Once the tunnel is back the next update brings the device online again
	sendProviderUpdate(t, "provider-a", true, models.ProviderData{
		ProviderData: models.Provider{Nickname: "provider-a"},
		DeviceData:   []models.ProviderDeviceSync{{UDID: deviceUdid, Connected: true, ProviderState: "live"}},
	})
	assert.True(t, hubDevice.Connected)
}

func TestProviderUpdateEphemeralDeviceIsOwnedBySender(t *testing.T) {
	const emulatorUdid = "emu_spoofed_owner"
	defer devices.HubDeviceStore.Delete(emulatorUdid)

	sendProviderUpdateAs(t, "provider-b", models.ProviderData{
		ProviderData: models.Provider{Nickname: "provider-b"},
		DeviceData: []models.ProviderDeviceSync{{
			UDID:          emulatorUdid,
			Connected:     true,
			ProviderState: "live",
			Ephemeral:     true,
			// A provider must not be able to register a device under someone else's name
			EphemeralDevice: &models.DBDevice{UDID: emulatorUdid, OS: "android", Provider: "provider-a"},
		}},
	})

	hubDevice, ok := devices.HubDeviceStore.Get(emulatorUdid)
	require.True(t, ok)
	assert.Equal(t, "provider-b", hubDevice.Device.Provider)
}

func TestProviderUpdateReturnsConfigVersion(t *testing.T) {
	recorder := sendProviderUpdateAs(t, "provider-a", models.ProviderData{})
	require.Equal(t, http.StatusOK, recorder.Code)

	var response models.APIResponse[models.ProviderUpdateResult]
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, providerConfigVersion.Load(), response.Result.ConfigVersion)
	assert.NotZero(t, response.Result.ConfigVersion)
}

func TestProviderConfigVersionMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)

	router := gin.New()
	router.Use(providerConfigVersionMiddleware())
	router.GET("/admin/devices", func(c *gin.Context) { c.Status(http.StatusOK) })
	router.PUT("/admin/device", func(c *gin.Context) { c.Status(http.StatusOK) })
	router.POST("/admin/device", func(c *gin.Context) { c.Status(http.StatusBadRequest) })
	router.POST("/devices/control/:udid/lock", func(c *gin.Context) { c.Status(http.StatusOK) })

	tests := []struct {
		name     string
		method   string
		path     string
		wantBump bool
	}{
		{name: "successful admin change", method: http.MethodPut, path: "/admin/device", wantBump: true},
		{name: "admin read", method: http.MethodGet, path: "/admin/devices", wantBump: false},
		{name: "rejected admin change", method: http.MethodPost, path: "/admin/device", wantBump: false},
		{name: "change outside admin endpoints", method: http.MethodPost, path: "/devices/control/abc/lock", wantBump: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			versionBefore := providerConfigVersion.Load()
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(test.method, test.path, nil))

			if test.wantBump {
				assert.Greater(t, providerConfigVersion.Load(), versionBefore)
			} else {
				assert.Equal(t, versionBefore, providerConfigVersion.Load())
			}
		})
	}
}
