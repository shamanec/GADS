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
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"GADS/common/db"
	"GADS/common/models"
	"GADS/hub/devices"
)

// useTestStore points the hub at an empty store with a default workspace for the
// duration of the test and returns that workspace's id.
func useTestStore(t *testing.T) string {
	t.Helper()

	store, err := db.Open(t.TempDir())
	require.NoError(t, err)

	defaultWorkspace := models.Workspace{Name: "Default", IsDefault: true}
	require.NoError(t, store.AddWorkspace(&defaultWorkspace))

	originalStore := db.GlobalStore
	db.GlobalStore = store
	t.Cleanup(func() {
		db.GlobalStore = originalStore
		store.Close()
	})
	return defaultWorkspace.ID
}

func TestProviderUpdateRegistersDiscoveredDevices(t *testing.T) {
	defaultWorkspaceID := useTestStore(t)

	recorder := sendProviderUpdateAs(t, "provider-a", models.ProviderData{
		DiscoveredDevices: []models.DiscoveredDevice{
			{UDID: "R58M123ABC", OS: "android", Name: "Pixel 8", OSVersion: "14"},
			// An unpaired iOS device is known by its UDID only
			{UDID: "00008030-001A2B3C4D5E", OS: "ios"},
			// Not registrable - network devices are added by an admin, and a UDID is never free text
			{UDID: "10.0.0.5:5555", OS: "androidtv"},
			{UDID: "bad udid; DROP TABLE devices", OS: "android"},
		},
	})
	require.Equal(t, http.StatusOK, recorder.Code)

	registeredDevices, err := db.GlobalStore.GetDevices()
	require.NoError(t, err)
	require.Len(t, registeredDevices, 2)

	androidDevice := registeredDevices[0]
	assert.Equal(t, "R58M123ABC", androidDevice.UDID)
	assert.Equal(t, "Pixel 8", androidDevice.Name)
	assert.Equal(t, "14", androidDevice.OSVersion)
	assert.Equal(t, "provider-a", androidDevice.Provider)
	assert.Equal(t, "disabled", androidDevice.Usage, "a new device is not provisioned before an admin enables it")
	assert.Equal(t, models.MJPEGStreamTypeId, androidDevice.StreamType)
	assert.Equal(t, defaultWorkspaceID, androidDevice.WorkspaceID)

	iosDevice := registeredDevices[1]
	assert.Equal(t, "00008030-001A2B3C4D5E", iosDevice.Name, "a device without a readable name is named after its UDID")
	assert.Empty(t, iosDevice.OSVersion)
	assert.Equal(t, "disabled", iosDevice.Usage)
}

func TestProviderUpdateKeepsConfigurationOfRegisteredDevice(t *testing.T) {
	useTestStore(t)

	const deviceUdid = "R58M123ABC"
	require.NoError(t, db.GlobalStore.AddOrUpdateDevice(&models.DBDevice{
		UDID: deviceUdid, OS: "android", Name: "QA Pixel", OSVersion: "14", Provider: "provider-a",
		Usage: "enabled", StreamType: models.AndroidWebRTCGadsH264StreamTypeId, WorkspaceID: "team-workspace",
	}))

	// The device is reported again before the provider fetched the configuration that includes it
	recorder := sendProviderUpdateAs(t, "provider-a", models.ProviderData{
		DiscoveredDevices: []models.DiscoveredDevice{{UDID: deviceUdid, OS: "android", Name: "Pixel 8", OSVersion: "15"}},
	})
	require.Equal(t, http.StatusOK, recorder.Code)

	storedDevice, err := db.GlobalStore.GetDevice(deviceUdid)
	require.NoError(t, err)
	assert.Equal(t, "QA Pixel", storedDevice.Name)
	assert.Equal(t, "enabled", storedDevice.Usage)
	assert.Equal(t, models.AndroidWebRTCGadsH264StreamTypeId, storedDevice.StreamType)
	assert.Equal(t, "team-workspace", storedDevice.WorkspaceID)
}

func TestProviderUpdateMovesDeviceToReportingProvider(t *testing.T) {
	useTestStore(t)

	const deviceUdid = "R58M123ABC"
	require.NoError(t, db.GlobalStore.AddOrUpdateDevice(&models.DBDevice{
		UDID: deviceUdid, OS: "android", Name: "QA Pixel", Provider: "provider-a", Usage: "enabled", WorkspaceID: "team-workspace",
	}))

	// What the hub tracks while the device is used on its previous host
	devices.HubDeviceStore.Set(deviceUdid, &devices.LocalHubDevice{
		Device:              models.DBDevice{UDID: deviceUdid, OS: "android", Provider: "provider-a"},
		Connected:           true,
		ProviderState:       "live",
		InUseBy:             "tester",
		InUseTS:             1,
		IsRunningAutomation: true,
	})
	defer devices.HubDeviceStore.Delete(deviceUdid)

	recorder := sendProviderUpdateAs(t, "provider-b", models.ProviderData{
		DiscoveredDevices: []models.DiscoveredDevice{{UDID: deviceUdid, OS: "android"}},
	})
	require.Equal(t, http.StatusOK, recorder.Code)

	storedDevice, err := db.GlobalStore.GetDevice(deviceUdid)
	require.NoError(t, err)
	assert.Equal(t, "provider-b", storedDevice.Provider)
	assert.Equal(t, "enabled", storedDevice.Usage, "moving a device keeps its configuration")
	assert.Equal(t, "team-workspace", storedDevice.WorkspaceID)

	hubDevice, _ := devices.HubDeviceStore.Get(deviceUdid)
	assert.Equal(t, "provider-b", hubDevice.Device.Provider)
	assert.False(t, hubDevice.Connected, "the device is disconnected until its new host reports it")
	assert.Empty(t, hubDevice.InUseBy, "a lock held on the previous host is released")
	assert.False(t, hubDevice.IsRunningAutomation)
	assert.False(t, hubDevice.IsAvailableForAutomation)

	t.Run("the previous host can no longer report on it", func(t *testing.T) {
		sendProviderUpdateAs(t, "provider-a", models.ProviderData{
			DeviceData: []models.ProviderDeviceSync{{UDID: deviceUdid, Connected: true, ProviderState: "live"}},
		})
		assert.False(t, hubDevice.Connected)
	})

	t.Run("a device without a host is claimed", func(t *testing.T) {
		require.NoError(t, db.GlobalStore.SetDeviceProvider(deviceUdid, ""))
		sendProviderUpdateAs(t, "provider-a", models.ProviderData{
			DiscoveredDevices: []models.DiscoveredDevice{{UDID: deviceUdid, OS: "android"}},
		})
		claimedDevice, err := db.GlobalStore.GetDevice(deviceUdid)
		require.NoError(t, err)
		assert.Equal(t, "provider-a", claimedDevice.Provider)
	})
}

func TestProviderUpdateDoesNotMoveNetworkDevices(t *testing.T) {
	useTestStore(t)

	// An Android TV is registered under its adb address, which is a valid adb serial
	const tvUdid = "10.0.0.5:5555"
	require.NoError(t, db.GlobalStore.AddOrUpdateDevice(&models.DBDevice{UDID: tvUdid, OS: "androidtv", Provider: "provider-a", Usage: "automation"}))

	sendProviderUpdateAs(t, "provider-b", models.ProviderData{
		DiscoveredDevices: []models.DiscoveredDevice{{UDID: tvUdid, OS: "android"}},
	})

	storedDevice, err := db.GlobalStore.GetDevice(tvUdid)
	require.NoError(t, err)
	assert.Equal(t, "provider-a", storedDevice.Provider)
	assert.Equal(t, "androidtv", storedDevice.OS)
}

func TestPrepareDeviceForManualAdd(t *testing.T) {
	// A USB device is registered ahead of time - the provider that reports it becomes its host
	usbDevice := models.DBDevice{UDID: "R58M123ABC", OS: "android", Provider: "provider-a"}
	prepareDeviceForManualAdd(&usbDevice)
	assert.Empty(t, usbDevice.Provider)

	// A network device is connected to by the provider the admin chose
	networkDevice := models.DBDevice{UDID: "10.0.0.5:5555", OS: "androidtv", Provider: "provider-a"}
	prepareDeviceForManualAdd(&networkDevice)
	assert.Equal(t, "provider-a", networkDevice.Provider)
}

func TestApplyProviderOwnedDeviceFields(t *testing.T) {
	t.Run("an admin update cannot change what the provider owns on a USB device", func(t *testing.T) {
		storedDevice := models.DBDevice{
			UDID: "R58M123ABC", OS: "android", Provider: "provider-a", OSVersion: "15", ScreenWidth: "1080", ScreenHeight: "2400",
		}
		// A form opened before the device moved hosts and was updated
		staleForm := models.DBDevice{
			UDID: "R58M123ABC", OS: "ios", Provider: "provider-b", OSVersion: "14", ScreenWidth: "", ScreenHeight: "",
		}

		applyProviderOwnedDeviceFields(&storedDevice, &staleForm)

		assert.Equal(t, "provider-a", storedDevice.Provider)
		assert.Equal(t, "android", storedDevice.OS)
		assert.Equal(t, "15", storedDevice.OSVersion)
		assert.Equal(t, "1080", storedDevice.ScreenWidth)
		assert.Equal(t, "2400", storedDevice.ScreenHeight)
	})

	t.Run("a network device is still configured by the admin", func(t *testing.T) {
		storedDevice := models.DBDevice{UDID: "10.0.0.5:5555", OS: "androidtv", Provider: "provider-a", OSVersion: "12"}
		adminForm := models.DBDevice{UDID: "10.0.0.5:5555", OS: "androidtv", Provider: "provider-b", OSVersion: "14", ScreenWidth: "1920", ScreenHeight: "1080"}

		applyProviderOwnedDeviceFields(&storedDevice, &adminForm)

		assert.Equal(t, "provider-b", storedDevice.Provider)
		assert.Equal(t, "14", storedDevice.OSVersion)
		assert.Equal(t, "1920", storedDevice.ScreenWidth)
		assert.Equal(t, "1080", storedDevice.ScreenHeight)
	})
}
