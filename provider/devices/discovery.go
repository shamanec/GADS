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
	"sort"
	"strings"
	"sync"

	"github.com/danielpaulus/go-ios/ios"

	"GADS/common/constants"
	"GADS/common/models"
	"GADS/provider/config"
	"GADS/provider/logger"
)

// Device discovery: USB Android and iOS devices connected to the host that the
// provider has no configuration for are reported to the hub with every update. The
// hub registers them (disabled, until an admin enables them) or moves them to this
// provider, and they come back as regular devices with the next configuration refresh.
//
// Network devices (Android TV, Tizen, WebOS, Roku) are never discovered - the
// provider initiates the connection to them, so an admin has to add them. Android
// emulators have their own lane (reconcileAndroidEmulators).

// discoveredDevices holds the devices to report, keyed by UDID. It is written by the
// device update loop and read by the hub update loop.
var (
	discoveredDevicesMutex sync.Mutex
	discoveredDevices      = map[string]models.DiscoveredDevice{}
)

// adbWirelessSerialMarker is part of the serial adb gives a device paired over
// wireless debugging (e.g. `adb-R58M123ABC-AbCdEf._adb-tls-connect._tcp`).
const adbWirelessSerialMarker = "._adb-tls-connect."

// Readers of the device properties sent along with a discovered device. Variables so
// tests can run discovery without adb or a connected iOS device.
var (
	readAndroidDiscoveryFacts = readAndroidDiscoveryFactsADB
	readIOSDiscoveryFacts     = readIOSDiscoveryFactsLockdown
)

// updateDiscoveredDevices refreshes the list of devices to report to the hub from
// the devices currently connected to the host.
func updateDiscoveredDevices(connected connectedDeviceLists) {
	// UDIDs that are connected and unknown to the provider in this tick
	stillDiscovered := map[string]bool{}

	if config.ProviderConfig.ProvideAndroid {
		for _, serial := range connected.android {
			if !isDiscoverableAndroidSerial(serial) || isKnownDevice(serial) {
				continue
			}
			stillDiscovered[serial] = true
			if isAlreadyDiscovered(serial) {
				continue
			}

			deviceName, osVersion, err := readAndroidDiscoveryFacts(serial)
			if err != nil {
				// Not reported without its facts - the device may still be booting,
				// the next tick tries again
				logger.ProviderLogger.LogDebugf("device_discovery", "Could not read the properties of connected Android device `%s`, will retry - %s", serial, err)
				delete(stillDiscovered, serial)
				continue
			}
			addDiscoveredDevice(models.DiscoveredDevice{UDID: serial, OS: "android", Name: deviceName, OSVersion: osVersion})
		}
	}

	if config.ProviderConfig.ProvideIOS {
		for _, udid := range connected.ios {
			if isKnownDevice(udid) {
				continue
			}
			stillDiscovered[udid] = true
			if isAlreadyDiscovered(udid) {
				continue
			}

			// An iOS device is reported even when nothing could be read from it (it
			// may not be paired yet) - the hub registers it by its UDID and the rest
			// is filled in when the device is set up
			deviceName, osVersion := readIOSDiscoveryFacts(udid)
			addDiscoveredDevice(models.DiscoveredDevice{UDID: udid, OS: "ios", Name: deviceName, OSVersion: osVersion})
		}
	}

	// Drop devices that were unplugged or that the provider got configuration for
	discoveredDevicesMutex.Lock()
	defer discoveredDevicesMutex.Unlock()
	for udid := range discoveredDevices {
		if !stillDiscovered[udid] {
			delete(discoveredDevices, udid)
		}
	}
}

// isDiscoverableAndroidSerial reports whether an adb serial identifies a USB device.
// Emulator serials are console ports and network serials are addresses - neither is
// a stable identity of a device connected to this host.
func isDiscoverableAndroidSerial(serial string) bool {
	if emulatorSerialRegex.MatchString(serial) {
		return false
	}
	if models.IsNetworkADBSerial(serial) || strings.Contains(serial, adbWirelessSerialMarker) {
		return false
	}
	return true
}

// isKnownDevice reports whether the provider already has configuration for the device.
func isKnownDevice(udid string) bool {
	_, known := DevManager.Get(udid)
	return known
}

func isAlreadyDiscovered(udid string) bool {
	discoveredDevicesMutex.Lock()
	defer discoveredDevicesMutex.Unlock()
	_, discovered := discoveredDevices[udid]
	return discovered
}

func addDiscoveredDevice(discoveredDevice models.DiscoveredDevice) {
	discoveredDevicesMutex.Lock()
	defer discoveredDevicesMutex.Unlock()
	discoveredDevices[discoveredDevice.UDID] = discoveredDevice
	logger.ProviderLogger.LogInfof("device_discovery", "Discovered %s device `%s` (name `%s`, OS version `%s`), reporting it to the hub", discoveredDevice.OS, discoveredDevice.UDID, discoveredDevice.Name, discoveredDevice.OSVersion)
}

// discoveredDevicesSnapshot returns the devices to report to the hub, ordered by UDID.
func discoveredDevicesSnapshot() []models.DiscoveredDevice {
	discoveredDevicesMutex.Lock()
	defer discoveredDevicesMutex.Unlock()

	snapshot := make([]models.DiscoveredDevice, 0, len(discoveredDevices))
	for _, discoveredDevice := range discoveredDevices {
		snapshot = append(snapshot, discoveredDevice)
	}
	sort.Slice(snapshot, func(first, second int) bool {
		return snapshot[first].UDID < snapshot[second].UDID
	})
	return snapshot
}

// readAndroidDiscoveryFactsADB reads the name and Android version of a device over
// adb. The version is required - the hub shows it to the admin configuring the device.
func readAndroidDiscoveryFactsADB(serial string) (deviceName string, osVersion string, err error) {
	osVersion, err = getAndroidOSVersion(serial)
	if err != nil {
		return "", "", err
	}

	// The name is a convenience - the hub falls back to the UDID without one
	brand, _ := getAndroidProp(serial, "ro.product.brand")
	model, _ := getAndroidProp(serial, "ro.product.model")
	deviceName = strings.TrimSpace(fmt.Sprintf("%s %s", brand, model))

	return deviceName, osVersion, nil
}

// readIOSDiscoveryFactsLockdown reads the name and iOS version of a device from
// lockdown. Either can come back empty: a device that is not paired with this host
// answers only a limited set of lockdown keys, or none at all.
func readIOSDiscoveryFactsLockdown(udid string) (deviceName string, osVersion string) {
	lockdownValues, err := readIOSLockdownValues(udid)
	if err != nil {
		logger.ProviderLogger.LogDebugf("device_discovery", "Could not read the properties of connected iOS device `%s`, reporting it by UDID only - %s", udid, err)
		return "", ""
	}

	// The model is the better name for a farm device than the name its user gave it
	deviceName = lockdownValues.deviceName
	if modelData, modelKnown := constants.IOSDeviceInfoMap[lockdownValues.productType]; modelKnown {
		deviceName = modelData.Model
	}
	return deviceName, lockdownValues.productVersion
}

// iosLockdownValues are the lockdown values read from an iOS device at discovery.
type iosLockdownValues struct {
	deviceName     string
	productVersion string
	productType    string
}

// readIOSLockdownValues reads the identifying lockdown values of an iOS device,
// through a lockdown session when the device is paired with this host and without
// one when it is not.
func readIOSLockdownValues(udid string) (lockdownValues iosLockdownValues, err error) {
	// go-ios can panic on unexpected lockdown replies - a device that misbehaves at
	// discovery must not take the provider down
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("reading lockdown values panicked - %v", recovered)
		}
	}()

	deviceEntry, err := ios.GetDevice(udid)
	if err != nil {
		return iosLockdownValues{}, fmt.Errorf("could not get go-ios DeviceEntry - %w", err)
	}

	if _, pairRecordErr := ios.ReadPairRecord(udid); pairRecordErr == nil {
		allValues, err := ios.GetValues(deviceEntry)
		if err == nil {
			return iosLockdownValues{
				deviceName:     allValues.Value.DeviceName,
				productVersion: allValues.Value.ProductVersion,
				productType:    allValues.Value.ProductType,
			}, nil
		}
		// A pair record the device no longer accepts - try without a session
	}

	muxConnection, err := ios.NewUsbMuxConnectionSimple()
	if err != nil {
		return iosLockdownValues{}, fmt.Errorf("could not connect to usbmuxd - %w", err)
	}
	lockdownConnection, err := muxConnection.ConnectLockdown(deviceEntry.DeviceID)
	if err != nil {
		muxConnection.Close()
		return iosLockdownValues{}, fmt.Errorf("could not connect to lockdown - %w", err)
	}
	// The lockdown connection took over the usbmuxd connection and closes it
	muxConnection.ReleaseDeviceConnection()
	defer lockdownConnection.Close()

	return iosLockdownValues{
		deviceName:     readLockdownString(lockdownConnection, "DeviceName"),
		productVersion: readLockdownString(lockdownConnection, "ProductVersion"),
		productType:    readLockdownString(lockdownConnection, "ProductType"),
	}, nil
}

// readLockdownString returns a lockdown value as a string, or an empty string when
// lockdown did not answer the key (it refuses most keys without a pairing session).
func readLockdownString(lockdownConnection *ios.LockDownConnection, key string) string {
	lockdownValue, err := lockdownConnection.GetValue(key)
	if err != nil {
		return ""
	}
	stringValue, _ := lockdownValue.(string)
	return stringValue
}
