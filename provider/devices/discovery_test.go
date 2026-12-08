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
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"GADS/common/models"
	"GADS/provider/config"
	"GADS/provider/logger"
)

// setupDiscoveryTest prepares the provider globals discovery depends on and restores
// them when the test ends. The fact readers are replaced so no adb or iOS device is needed.
func setupDiscoveryTest(t *testing.T, provider models.Provider) {
	t.Helper()

	originalConfig := config.ProviderConfig
	originalLogger := logger.ProviderLogger
	originalDevManager := DevManager
	originalAndroidReader := readAndroidDiscoveryFacts
	originalIOSReader := readIOSDiscoveryFacts

	testLogger, err := logger.CreateCustomLogger(filepath.Join(t.TempDir(), "provider.log"), "test-provider")
	require.NoError(t, err)

	config.ProviderConfig = &provider
	logger.ProviderLogger = testLogger
	DevManager = NewDeviceStore()
	discoveredDevices = map[string]models.DiscoveredDevice{}
	readAndroidDiscoveryFacts = func(serial string) (string, string, error) {
		return "Google Pixel 8", "14", nil
	}
	readIOSDiscoveryFacts = func(udid string) (string, string) {
		return "iPhone 15 Pro", "17.5"
	}

	t.Cleanup(func() {
		config.ProviderConfig = originalConfig
		logger.ProviderLogger = originalLogger
		DevManager = originalDevManager
		readAndroidDiscoveryFacts = originalAndroidReader
		readIOSDiscoveryFacts = originalIOSReader
		discoveredDevices = map[string]models.DiscoveredDevice{}
	})
}

func TestIsDiscoverableAndroidSerial(t *testing.T) {
	tests := []struct {
		serial       string
		discoverable bool
	}{
		{serial: "R58M123ABC", discoverable: true},
		// A console port, not an identity - emulators have their own lane
		{serial: "emulator-5554", discoverable: false},
		// Network devices are added by an admin
		{serial: "10.30.50.107:5555", discoverable: false},
		{serial: "adb-R58M123ABC-AbCdEf._adb-tls-connect._tcp", discoverable: false},
	}
	for _, test := range tests {
		t.Run(test.serial, func(t *testing.T) {
			assert.Equal(t, test.discoverable, isDiscoverableAndroidSerial(test.serial))
		})
	}
}

func TestUpdateDiscoveredDevices(t *testing.T) {
	t.Run("reports connected devices the provider has no configuration for", func(t *testing.T) {
		setupDiscoveryTest(t, models.Provider{ProvideAndroid: true, ProvideIOS: true})
		// A device the hub already handed to this provider
		DevManager.Set("KNOWN-ANDROID", &AndroidDevice{})

		updateDiscoveredDevices(connectedDeviceLists{
			android: []string{"KNOWN-ANDROID", "NEW-ANDROID", "emulator-5554", "10.30.50.107:5555"},
			ios:     []string{"NEW-IOS"},
		})

		assert.Equal(t, []models.DiscoveredDevice{
			{UDID: "NEW-ANDROID", OS: "android", Name: "Google Pixel 8", OSVersion: "14"},
			{UDID: "NEW-IOS", OS: "ios", Name: "iPhone 15 Pro", OSVersion: "17.5"},
		}, discoveredDevicesSnapshot())
	})

	t.Run("only platforms the provider provides are discovered", func(t *testing.T) {
		// The adb listing is also fetched for Android TVs and emulators
		setupDiscoveryTest(t, models.Provider{ProvideAndroidTv: true, ProvideIOS: true})

		updateDiscoveredDevices(connectedDeviceLists{android: []string{"NEW-ANDROID"}, ios: []string{"NEW-IOS"}})

		discovered := discoveredDevicesSnapshot()
		require.Len(t, discovered, 1)
		assert.Equal(t, "NEW-IOS", discovered[0].UDID)
	})

	t.Run("device properties are read once per connection", func(t *testing.T) {
		setupDiscoveryTest(t, models.Provider{ProvideAndroid: true})
		factReads := 0
		readAndroidDiscoveryFacts = func(serial string) (string, string, error) {
			factReads++
			return "Google Pixel 8", "14", nil
		}

		connected := connectedDeviceLists{android: []string{"NEW-ANDROID"}}
		updateDiscoveredDevices(connected)
		updateDiscoveredDevices(connected)
		assert.Equal(t, 1, factReads)

		// Unplugged and plugged back in - it may be a different OS version by now
		updateDiscoveredDevices(connectedDeviceLists{})
		assert.Empty(t, discoveredDevicesSnapshot())
		updateDiscoveredDevices(connected)
		assert.Equal(t, 2, factReads)
	})

	t.Run("an Android device is not reported until its properties can be read", func(t *testing.T) {
		setupDiscoveryTest(t, models.Provider{ProvideAndroid: true})
		deviceReady := false
		readAndroidDiscoveryFacts = func(serial string) (string, string, error) {
			if !deviceReady {
				return "", "", errors.New("device still booting")
			}
			return "Google Pixel 8", "14", nil
		}

		connected := connectedDeviceLists{android: []string{"NEW-ANDROID"}}
		updateDiscoveredDevices(connected)
		assert.Empty(t, discoveredDevicesSnapshot())

		deviceReady = true
		updateDiscoveredDevices(connected)
		assert.Len(t, discoveredDevicesSnapshot(), 1)
	})

	t.Run("an unpaired iOS device is reported by its UDID alone", func(t *testing.T) {
		setupDiscoveryTest(t, models.Provider{ProvideIOS: true})
		readIOSDiscoveryFacts = func(udid string) (string, string) { return "", "" }

		updateDiscoveredDevices(connectedDeviceLists{ios: []string{"NEW-IOS"}})

		assert.Equal(t, []models.DiscoveredDevice{{UDID: "NEW-IOS", OS: "ios"}}, discoveredDevicesSnapshot())
	})

	t.Run("a device stops being reported once the provider has its configuration", func(t *testing.T) {
		setupDiscoveryTest(t, models.Provider{ProvideAndroid: true})

		connected := connectedDeviceLists{android: []string{"NEW-ANDROID"}}
		updateDiscoveredDevices(connected)
		require.Len(t, discoveredDevicesSnapshot(), 1)

		// The hub registered it and the configuration refresh added it to the provider
		DevManager.Set("NEW-ANDROID", &AndroidDevice{})
		updateDiscoveredDevices(connected)
		assert.Empty(t, discoveredDevicesSnapshot())
	})
}

func TestCreatePlatformDeviceWithoutOSVersion(t *testing.T) {
	setupDiscoveryTest(t, models.Provider{ProviderFolder: t.TempDir()})

	// An iOS device registered before it was paired has no OS version yet
	platformDevice, err := createPlatformDevice(&models.DBDevice{UDID: "NEW-IOS", OS: "ios", Usage: "disabled"})
	require.NoError(t, err)

	iosDevice, ok := platformDevice.(*IOSDevice)
	require.True(t, ok)
	assert.Nil(t, iosDevice.SemVer, "the version is read from the device when it is set up")

	_, err = createPlatformDevice(&models.DBDevice{UDID: "BAD-VERSION", OS: "android", OSVersion: "not a version"})
	assert.Error(t, err)
}

func TestApplyLiveOSVersion(t *testing.T) {
	// Ephemeral, so nothing is sent to the hub
	runtimeState := &RuntimeState{Ephemeral: true}
	runtimeState.DBDevice.OSVersion = "17.4"

	require.NoError(t, runtimeState.applyLiveOSVersion("18.1"))
	assert.Equal(t, "18.1", runtimeState.DBDevice.OSVersion)
	assert.Equal(t, int64(18), runtimeState.SemVer.Major())

	assert.Error(t, runtimeState.applyLiveOSVersion("Baklava"))
	assert.Equal(t, "18.1", runtimeState.DBDevice.OSVersion, "an unusable version keeps the previous one")
}

func TestPointsFromPixels(t *testing.T) {
	// iPhone 15 Pro: 1179x2556 pixels at 3x is 393x852 points
	assert.Equal(t, "393", pointsFromPixels(1179, 3))
	assert.Equal(t, "852", pointsFromPixels(2556, 3))

	number, err := lockdownNumber("ScreenWidth", uint64(1179))
	require.NoError(t, err)
	assert.Equal(t, float64(1179), number)

	_, err = lockdownNumber("ScreenWidth", "1179")
	assert.Error(t, err)
	_, err = lockdownNumber("ScreenScaleFactor", uint64(0))
	assert.Error(t, err)
}
