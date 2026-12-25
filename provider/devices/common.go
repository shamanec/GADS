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
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/Masterminds/semver"

	"GADS/common"
	"GADS/common/models"
	"GADS/provider/config"
	"GADS/provider/hubclient"
	"GADS/provider/logger"
	"GADS/provider/providerutil"
)

var netClient = &http.Client{
	Timeout: time.Second * 120,
}

// DevManager is the primary device store holding PlatformDevice instances.
var DevManager = NewDeviceStore()

func Listener() {
	setupDevices()

	Setup()

	// Start updating devices in a goroutine
	go updateDevices()
	// Start updating the local devices data to the hub in a goroutine
	go updateProviderHub()
}

// applySetupTimeConfig copies the configuration that is only wired while the device
// is being set up and reports whether the device has to be reprovisioned for the
// change to take effect.
func applySetupTimeConfig(dbDevice *models.DBDevice, updatedDevice *models.DBDevice) bool {
	if dbDevice.StreamType == updatedDevice.StreamType &&
		dbDevice.AudioStreamEnabled == updatedDevice.AudioStreamEnabled &&
		dbDevice.AudioInputType == updatedDevice.AudioInputType {
		return false
	}

	dbDevice.StreamType = updatedDevice.StreamType
	dbDevice.AudioStreamEnabled = updatedDevice.AudioStreamEnabled
	dbDevice.AudioInputType = updatedDevice.AudioInputType
	return true
}

// syncDevicesFromHub reconciles DevManager with the device configuration last fetched
// from the hub: updates configuration fields on existing devices, removes deleted
// devices, adds new ones. It only reads the cached configuration, which
// updateProviderHub refreshes when the hub reports a change.
func syncDevicesFromHub() {
	updatedDevices := getHubProviderDevices()

	var devicesToRemove []string
	var devicesToReset []string
	var devicesToResetForControlMethod []string

	allDevs := DevManager.All()
	for _, platDev := range allDevs {
		// Ephemeral devices have no DB record to reconcile against - their
		// lifecycle is driven purely by discovery (reconcileAndroidEmulators)
		if platDev.IsEphemeral() {
			continue
		}
		udid := platDev.GetUDID()
		dbDevice := platDev.GetDBDevice()
		updatedDevice, ok := updatedDevices[udid]
		if !ok {
			devicesToRemove = append(devicesToRemove, udid)
			continue
		}

		// Update configuration fields from DB
		if dbDevice.ScreenWidth != updatedDevice.ScreenWidth {
			dbDevice.ScreenWidth = updatedDevice.ScreenWidth
		}
		if dbDevice.ScreenHeight != updatedDevice.ScreenHeight {
			dbDevice.ScreenHeight = updatedDevice.ScreenHeight
		}
		if dbDevice.Name != updatedDevice.Name {
			dbDevice.Name = updatedDevice.Name
		}
		if dbDevice.OSVersion != updatedDevice.OSVersion {
			dbDevice.OSVersion = updatedDevice.OSVersion
		}
		if dbDevice.Usage != updatedDevice.Usage {
			dbDevice.Usage = updatedDevice.Usage
		}
		if dbDevice.WorkspaceID != updatedDevice.WorkspaceID {
			dbDevice.WorkspaceID = updatedDevice.WorkspaceID
		}
		// The interaction method is read on every remote control action, so a change
		// normally applies right away without reprovisioning the device. The exception
		// is a change that decides whether WebDriverAgent runs on the device at all
		// (iOS 18+ on a provider without Appium servers) - WebDriverAgent is installed
		// and started only during setup, so that device has to be set up again
		if dbDevice.InteractionMethod != updatedDevice.InteractionMethod {
			iosDevice, isIOSDevice := platDev.(*IOSDevice)
			usedWebDriverAgent := isIOSDevice && iosDevice.UsesWebDriverAgent()
			dbDevice.InteractionMethod = updatedDevice.InteractionMethod
			if isIOSDevice && iosDevice.UsesWebDriverAgent() != usedWebDriverAgent {
				devicesToResetForControlMethod = append(devicesToResetForControlMethod, udid)
			}
		}
		if applySetupTimeConfig(dbDevice, updatedDevice) {
			devicesToReset = append(devicesToReset, udid)
		}

		// If the provider does not set up Appium servers, force usage to `control`
		if !config.ProviderConfig.SetupAppiumServers {
			if dbDevice.Usage != "disabled" {
				dbDevice.Usage = "control"
			}
		}
	}

	// Process resets and removals
	for _, udid := range devicesToReset {
		if platDev, ok := DevManager.Get(udid); ok {
			platDev.Reset("Stream configuration changed, reprovisioning device")
		}
	}
	for _, udid := range devicesToResetForControlMethod {
		if platDev, ok := DevManager.Get(udid); ok {
			platDev.Reset("Remote control method changed, reprovisioning device with or without WebDriverAgent")
		}
	}
	for _, udid := range devicesToRemove {
		if platDev, ok := DevManager.Get(udid); ok {
			platDev.Reset("Device removed from DB")
			DevManager.Delete(udid)
		}
	}

	// Add new devices from DB
	for udid, updatedDevice := range updatedDevices {
		if _, exists := DevManager.Get(udid); !exists {
			logger.ProviderLogger.LogInfof("device_sync", "New device `%s` detected in DB, adding to provider", udid)
			if err := initializeDevice(updatedDevice); err != nil {
				logger.ProviderLogger.LogErrorf("device_sync", "Failed to initialize new device `%s` - %s", udid, err)
			}
		}
	}
}

// updateProviderHub sends the current device state to the hub every second.
//
// The provider keeps running when the hub is unreachable - devices stay provisioned
// and the loop picks up where it left off once the hub is back. The hub answers each
// update with its configuration version; when it differs from the one the provider
// applied, the provider fetches its configuration again.
func updateProviderHub() {
	// Hub failures in a row - the first one is logged, then one every failureLogInterval,
	// so an hour of hub downtime does not produce an hour of identical log lines
	const failureLogInterval = 30
	consecutiveFailures := 0

	for {
		time.Sleep(1 * time.Second)

		var syncPayload models.ProviderData
		syncPayload.ProviderData = *config.ProviderConfig

		allDevs := DevManager.All()
		for _, platDev := range allDevs {
			syncPayload.DeviceData = append(syncPayload.DeviceData, platDev.ToSyncUpdate())
		}
		// Connected devices this provider has no configuration for - the hub registers
		// them and they come back with the next configuration refresh
		syncPayload.DiscoveredDevices = discoveredDevicesSnapshot()

		updateCtx, cancelUpdate := context.WithTimeout(context.Background(), hubUpdateTimeout)
		hubConfigVersion, err := hubclient.Default.SendUpdate(updateCtx, syncPayload)
		cancelUpdate()
		if err != nil {
			consecutiveFailures++
			if consecutiveFailures == 1 || consecutiveFailures%failureLogInterval == 0 {
				logger.ProviderLogger.LogErrorf("hub_sync", "Failed to update provider data in hub, `%v` failed attempts in a row, will keep retrying - %s", consecutiveFailures, err)
			}
			continue
		}
		if consecutiveFailures > 0 {
			logger.ProviderLogger.LogInfof("hub_sync", "Updating provider data in hub works again after `%v` failed attempts", consecutiveFailures)
			consecutiveFailures = 0
		}

		if hubConfigVersion != config.AppliedConfigVersion() {
			refreshConfigFromHub()
		}
	}
}

// hubUpdateTimeout bounds a single device state update to the hub
const hubUpdateTimeout = 5 * time.Second

// refreshConfigFromHub fetches the provider configuration again after the hub
// signalled a change. The device sync loop applies the new device configuration on
// its next tick. A failure is only logged - the next hub update retries, because the
// applied version still differs from the hub's.
func refreshConfigFromHub() {
	refreshCtx, cancelRefresh := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelRefresh()

	providerRecordChanged, err := config.RefreshBootstrap(refreshCtx)
	if err != nil {
		logger.ProviderLogger.LogErrorf("hub_sync", "Failed to refresh provider configuration from hub - %s", err)
		return
	}
	if providerRecordChanged {
		// Provider-level settings (provided platforms, Appium setup, WebDriverAgent and so on)
		// are wired during startup and cannot be swapped on a running provider
		logger.ProviderLogger.LogWarn("hub_sync", "The provider configuration was changed in the hub, restart the provider to apply it")
	}
}

// initializeDevice initializes a single device: sets up DB-level fields, creates a
// PlatformDevice with Logger/SemVer on RuntimeState, and stores it in DevManager.
func initializeDevice(dbDevice *models.DBDevice) error {
	platDev, err := createPlatformDevice(dbDevice)
	if err != nil {
		return err
	}

	DevManager.Set(dbDevice.UDID, platDev)

	return nil
}

// createPlatformDevice builds a fully initialized PlatformDevice without registering
// it in DevManager. Split from initializeDevice so callers that need to adjust runtime
// state first (e.g. mark discovered emulators ephemeral) can do so before the device
// becomes visible to the other device loops.
func createPlatformDevice(dbDevice *models.DBDevice) (PlatformDevice, error) {
	// A device registered before its OS version could be read (e.g. an unpaired iOS
	// device) has none - it is read from the device when it is set up
	var sv *semver.Version
	if dbDevice.OSVersion != "" {
		var err error
		sv, err = semver.NewVersion(dbDevice.OSVersion)
		if err != nil {
			return nil, fmt.Errorf("failed to get semver for device `%s` - %s", dbDevice.UDID, err)
		}
	}

	// Create logs directory for the device if it doesn't already exist
	if _, err := os.Stat(fmt.Sprintf("%s/device_%s", config.ProviderConfig.ProviderFolder, dbDevice.UDID)); os.IsNotExist(err) {
		err = os.Mkdir(fmt.Sprintf("%s/device_%s", config.ProviderConfig.ProviderFolder, dbDevice.UDID), os.ModePerm)
		if err != nil {
			return nil, fmt.Errorf("could not create logs folder for device `%s` - %s", dbDevice.UDID, err)
		}
	}

	// Create a custom logger
	deviceLogger, err := logger.CreateCustomLogger(fmt.Sprintf("%s/device_%s/device.log", config.ProviderConfig.ProviderFolder, dbDevice.UDID), dbDevice.UDID)
	if err != nil {
		return nil, fmt.Errorf("could not create custom logger for device `%s` - %s", dbDevice.UDID, err)
	}

	// Create PlatformDevice with runtime fields on RuntimeState
	platDev := newPlatformDevice(dbDevice, *deviceLogger, sv)
	if platDev == nil {
		return nil, fmt.Errorf("unsupported OS `%s` for device `%s`", dbDevice.OS, dbDevice.UDID)
	}

	// Initialize runtime state
	platDev.SetProviderState("init")
	platDev.SetConnected(false)

	return platDev, nil
}

// When provider is started and respective devices are taken from the DB, we do the initial device data setup here
func setupDevices() {
	dbDevices := getHubProviderDevices()
	for _, dbDevice := range dbDevices {
		if err := initializeDevice(dbDevice); err != nil {
			logger.ProviderLogger.LogErrorf("device_setup", "setupDevices: device `%s` - %s", dbDevice.UDID, err)
		}
	}
}

// newPlatformDevice creates a PlatformDevice wrapping the given *models.DBDevice
// with Logger and SemVer set on RuntimeState.
func newPlatformDevice(dbDevice *models.DBDevice, deviceLogger models.CustomLogger, sv *semver.Version) PlatformDevice {
	// Each case builds RuntimeState inline to avoid copying sync.Mutex via struct assignment.
	switch dbDevice.OS {
	case "ios":
		d := &IOSDevice{WdaReadyChan: make(chan bool, 1)}
		d.DBDevice = *dbDevice
		d.Logger = deviceLogger
		d.SemVer = sv
		d.InitialSetupDone = true
		return d
	case "android":
		d := &AndroidDevice{}
		d.DBDevice = *dbDevice
		d.Logger = deviceLogger
		d.SemVer = sv
		d.InitialSetupDone = true
		return d
	case "tizen":
		d := &TizenDevice{}
		d.DBDevice = *dbDevice
		d.Logger = deviceLogger
		d.SemVer = sv
		d.InitialSetupDone = true
		return d
	case "webos":
		d := &WebOSDevice{}
		d.DBDevice = *dbDevice
		d.Logger = deviceLogger
		d.SemVer = sv
		d.InitialSetupDone = true
		return d
	case "androidtv":
		d := &AndroidTvDevice{}
		d.DBDevice = *dbDevice
		d.Logger = deviceLogger
		d.SemVer = sv
		d.InitialSetupDone = true
		return d
	case "roku":
		d := &RokuDevice{}
		d.DBDevice = *dbDevice
		d.Logger = deviceLogger
		d.SemVer = sv
		d.InitialSetupDone = true
		return d
	default:
		return nil
	}
}

func updateDevices() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	var tizenTicker *time.Ticker
	var tizenChan <-chan time.Time

	if config.ProviderConfig.ProvideTizen {
		tizenTicker = time.NewTicker(30 * time.Second)
		tizenChan = tizenTicker.C
		defer tizenTicker.Stop()
	}

	var androidTvTicker *time.Ticker
	var androidTvChan <-chan time.Time

	if config.ProviderConfig.ProvideAndroidTv {
		androidTvTicker = time.NewTicker(30 * time.Second)
		androidTvChan = androidTvTicker.C
		defer androidTvTicker.Stop()
	}

	for {
		select {
		case <-ticker.C:
			syncDevicesFromHub()
			connectedByPlatform := listConnectedDevices()
			updateDiscoveredDevices(connectedByPlatform)
			connectedDevices := connectedByPlatform.all()
			if config.ProviderConfig.ProvideAndroidEmulators {
				connectedDevices = reconcileAndroidEmulators(connectedDevices)
			}

			// Create a snapshot of devices to iterate over
			allDevices := DevManager.All()

			for _, platDev := range allDevices {
				dbDevice := platDev.GetDBDevice()
				udid := platDev.GetUDID()
				if dbDevice.Usage == "disabled" {
					continue
				}
				if slices.Contains(connectedDevices, udid) {
					platDev.SetConnected(true)
					state := platDev.GetProviderState()
					if state != "preparing" && state != "live" {
						// Validate device configuration before setup
						err := models.ValidateDeviceUsageForOS(dbDevice.OS, dbDevice.Usage)
						if err != nil {
							logger.ProviderLogger.LogWarnf("device_setup_validation", "Device %s has invalid configuration: %s. Skipping setup.", udid, err.Error())
							continue
						}

						startSetup(platDev)
					}
				} else {
					platDev.Reset("Device is no longer connected.")
					platDev.SetConnected(false)
				}
			}

		case <-tizenChan:
			if tizenChan != nil {
				handleTizenAutoConnection(GetConnectedDevicesCommon())
			}

		case <-androidTvChan:
			if androidTvChan != nil {
				handleAndroidTvAutoConnection(GetConnectedDevicesCommon())
			}
		}
	}
}

func Setup() {
	if config.ProviderConfig.ProvideTizen || config.ProviderConfig.ProvideWebOS {
		err := providerutil.CheckChromeDriverAndDownload()
		if err != nil {
			log.Fatalf("Setup: Failed to download and extract ChromeDriver - %s", err)
		}
	}
}

// connectedDeviceLists holds the identifiers of the devices currently connected to the
// host, by the tool that listed them. Device discovery needs to know where an
// identifier came from - on its own it does not tell what kind of device it is.
type connectedDeviceLists struct {
	// Everything `adb devices` lists as ready - phones, Android TVs and emulators
	android []string
	ios     []string
	tizen   []string
	webos   []string
	roku    []string
}

// all returns the identifiers of every connected device, whatever its platform.
func (lists connectedDeviceLists) all() []string {
	var connectedDevices []string
	connectedDevices = append(connectedDevices, lists.ios...)
	connectedDevices = append(connectedDevices, lists.android...)
	connectedDevices = append(connectedDevices, lists.tizen...)
	connectedDevices = append(connectedDevices, lists.webos...)
	connectedDevices = append(connectedDevices, lists.roku...)
	return connectedDevices
}

// listConnectedDevices lists the devices connected to the host for every platform the
// provider provides.
func listConnectedDevices() connectedDeviceLists {
	var lists connectedDeviceLists

	// Android TV devices connect over ADB just like Android mobile devices, so the same
	// `adb devices` listing is used; the concrete device type is resolved from the DB OS field.
	// Emulators also appear in that listing, so providing only emulators needs it too.
	if config.ProviderConfig.ProvideAndroid || config.ProviderConfig.ProvideAndroidTv || config.ProviderConfig.ProvideAndroidEmulators {
		lists.android = getConnectedDevicesAndroid()
	}

	if config.ProviderConfig.ProvideIOS {
		lists.ios = getConnectedDevicesIOS()
	}

	if config.ProviderConfig.ProvideTizen {
		lists.tizen = getConnectedDevicesTizen()
	}

	if config.ProviderConfig.ProvideWebOS {
		lists.webos = getConnectedDevicesWebOS()
	}

	if config.ProviderConfig.ProvideRoku {
		lists.roku = getConnectedDevicesRoku()
	}

	return lists
}

// Gets all connected iOS and Android devices to the host
func GetConnectedDevicesCommon() []string {
	return listConnectedDevices().all()
}

// startSetup runs Setup in the background on a fresh context. It does nothing while the previous
// run has not returned: replacing the context under it would let a run cancelled by Reset carry on
// with the new one, using the ports that Reset released.
func startSetup(platDev PlatformDevice) {
	done, ok := platDev.TryBeginSetup()
	if !ok {
		return
	}
	setContext(platDev)
	go func() {
		defer done()
		platDev.Setup()
	}()
}

// setContext creates a new context for a device and stores it on the PlatformDevice's RuntimeState.
func setContext(platDev PlatformDevice) {
	ctx, cancelFunc := context.WithCancel(context.Background())
	platDev.SetNewContext(ctx, cancelFunc)
}

func updateDeviceWithGlobalSettings(rcDev RemoteControllable) {
	globalSettings := config.GlobalStreamSettings()

	rcDev.SetStreamTargetFPS(globalSettings.TargetFPS)
	rcDev.SetStreamJpegQuality(globalSettings.JpegQuality)

	// Check the device OS before assigning the scaling factor
	if rcDev.GetOS() == "android" {
		rcDev.SetStreamScalingFactor(globalSettings.ScalingFactorAndroid)
	} else if rcDev.GetOS() == "ios" {
		rcDev.SetStreamScalingFactor(globalSettings.ScalingFactoriOS)
	}
}

func applyDeviceStreamSettings(rcDev RemoteControllable) error {
	common.MutexManager.StreamSettings.Lock()
	defer common.MutexManager.StreamSettings.Unlock()
	// Get the DeviceStreamSettings for the current device
	udid := rcDev.GetUDID()
	deviceStreamSettings, hasOwnSettings := config.DeviceStreamSettings(udid)

	if !hasOwnSettings {
		// The device has no stream settings of its own - use the global ones
		updateDeviceWithGlobalSettings(rcDev)
	} else {
		// Apply the retrieved stream settings
		rcDev.SetStreamTargetFPS(deviceStreamSettings.StreamTargetFPS)
		rcDev.SetStreamJpegQuality(deviceStreamSettings.StreamJpegQuality)
		rcDev.SetStreamScalingFactor(deviceStreamSettings.StreamScalingFactor)
	}

	return nil
}
