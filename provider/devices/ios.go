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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"GADS/common/constants"
	"GADS/common/models"
	"GADS/provider/config"
	"GADS/provider/devices/ios/ax"
	"GADS/provider/logger"
	"GADS/provider/providerutil"

	"github.com/Masterminds/semver"
	"github.com/danielpaulus/go-ios/ios"
	"github.com/danielpaulus/go-ios/ios/forward"
	"github.com/danielpaulus/go-ios/ios/imagemounter"
	"github.com/danielpaulus/go-ios/ios/installationproxy"
	"github.com/danielpaulus/go-ios/ios/instruments"
	"github.com/danielpaulus/go-ios/ios/testmanagerd"
	"github.com/danielpaulus/go-ios/ios/tunnel"
	"github.com/danielpaulus/go-ios/ios/zipconduit"
	"golang.org/x/sync/errgroup"
)

// IOSDevice holds iOS-specific runtime state alongside the shared RuntimeState.
type IOSDevice struct {
	RuntimeState
	WDAPort          string          // host port for WebDriverAgent server (device port 8100)
	WDAStreamPort    string          // host port for WebDriverAgent MJPEG stream (device port 9100)
	StreamPort       string          // host port for device video stream (device port 8765)
	GadsAppPort      string          // host port for the GADS app HTTP server (device port 7777)
	gadsAppMutex     sync.Mutex      // serializes file uploads through the GADS app, each one opens and closes the app
	TunnelPort       string          // host port reserved for the go-ios userspace tunnel
	WDASessionID     string          // current WebDriverAgent session ID
	GoIOSDeviceEntry ios.DeviceEntry // go-ios library device entry for USB communication
	GoIOSTunnel      tunnel.Tunnel   // userspace tunnel for iOS 17.4+
	WdaReadyChan     chan bool       // signals WebDriverAgent is up after start

	controllersMutex     sync.Mutex               // guards the lazy creation of the controllers below
	hidController        *IOSHIDController        // CoreDevice HID remote control, created on first use
	pasteboardController *IOSPasteboardController // CoreDevice pasteboard access, created on first use
	axReader             *ax.Reader               // accessibility tree reader (iOS 26+), created on first use
}

// Port accessors for router access via type assertion.
func (d *IOSDevice) GetStreamPort() string    { return d.StreamPort }
func (d *IOSDevice) GetWDAPort() string       { return d.WDAPort }
func (d *IOSDevice) GetWDAStreamPort() string { return d.WDAStreamPort }
func (d *IOSDevice) GetWDASessionID() string  { return d.WDASessionID }

// Setup runs the full iOS device provisioning sequence.
func (d *IOSDevice) Setup() (retErr error) {
	d.SetupMutex.Lock()
	defer d.SetupMutex.Unlock()
	ctx := d.GetContext()

	if time.Now().Before(d.setupBackoffUntil) {
		return nil
	}

	defer func() {
		switch {
		case retErr == nil:
			d.setupBackoffNext = 0
			d.setupBackoffUntil = time.Time{}
		case errors.Is(retErr, context.Canceled), errors.Is(retErr, context.DeadlineExceeded):
			// external cancellation — do not apply backoff
		default:
			if d.setupBackoffNext == 0 {
				d.setupBackoffNext = setupBackoffBase
			} else {
				d.setupBackoffNext = min(d.setupBackoffNext*2, setupBackoffMax)
			}
			d.setupBackoffUntil = time.Now().Add(d.setupBackoffNext)
		}
	}()

	d.SetProviderState("preparing")
	logger.ProviderLogger.LogInfof("ios_device_setup", "Running setup for device `%v`", d.GetUDID())

	if err := d.initGoIOSDevice(); err != nil {
		return resetWithError(d, "get go-ios DeviceEntry", err)
	}
	if err := d.pair(); err != nil {
		return resetWithError(d, "pair device", err)
	}
	if err := d.refreshOSVersion(); err != nil {
		return resetWithError(d, "read the OS version", err)
	}
	// Needs the OS version read above: it decides whether the device runs WebDriverAgent
	if err := d.checkWebDriverAgentRequirements(); err != nil {
		return err // already reset inside
	}
	if err := d.checkDeveloperMode(); err != nil {
		return resetWithError(d, "check developer mode status", err)
	}
	if err := d.mountDeveloperImage(); err != nil {
		return resetWithError(d, "mount Developer Disk Image (DDI)", err)
	}
	if err := d.getDeviceInfoAndScreenSize(); err != nil {
		return err // already reset inside
	}
	if err := d.setupTunnelIfNeeded(); err != nil {
		return err // already reset inside
	}

	d.logInteractionMethod()

	if err := d.allocateAndForwardPorts(); err != nil {
		return resetWithError(d, "allocate or forward ports", err)
	}

	if d.UsesWebDriverAgent() {
		if err := d.startWebDriverAgent(); err != nil {
			return err // already reset inside
		}
		if err := d.waitForWebDriverAgent(); err != nil {
			return err // already reset inside
		}
	}

	if d.DBDevice.StreamType == models.IOSWebRTCBroadcastExtensionId {
		if err := d.setupBroadcastStream(); err != nil {
			return resetWithError(d, "set up the iOS broadcast stream", err)
		}
	}

	if err := d.applyStreamConfig(); err != nil {
		return resetWithError(d, "apply device stream settings", err)
	}
	if err := d.setupAppiumIfNeeded(); err != nil {
		return err
	}

	d.InstalledApps = d.GetInstalledAppBundleIDs()
	if err := d.setLiveUnlessReset(ctx); err != nil {
		logger.ProviderLogger.LogWarnf("ios_device_setup", "Setup for device `%v` stopped - %v", d.GetUDID(), err)
		return err
	}
	return nil
}

func (d *IOSDevice) initGoIOSDevice() error {
	goIosDeviceEntry, err := ios.GetDevice(d.GetUDID())
	if err != nil {
		return fmt.Errorf("could not get go-ios DeviceEntry for device `%s` - %w", d.GetUDID(), err)
	}
	d.GoIOSDeviceEntry = goIosDeviceEntry
	return nil
}

// refreshOSVersion reads the iOS version from the device, which is possible now that
// it is paired. The registered version is only a fallback - it is missing when the
// device was registered unpaired and outdated when iOS was updated since. Setup fails
// only when there is no version to work with at all.
func (d *IOSDevice) refreshOSVersion() error {
	var liveOSVersion string
	allValues, err := ios.GetValues(d.GoIOSDeviceEntry)
	if err == nil {
		liveOSVersion = allValues.Value.ProductVersion
		err = d.applyLiveOSVersion(liveOSVersion)
	}
	if err != nil {
		if d.SemVer == nil {
			return err
		}
		logger.ProviderLogger.LogWarnf("ios_device_setup", "Could not refresh the OS version of device `%s`, using the registered one `%s` - %s", d.GetUDID(), d.DBDevice.OSVersion, err)
	}
	return nil
}

func (d *IOSDevice) checkDeveloperMode() error {
	if d.SemVer.Major() < 16 {
		return nil
	}
	devModeEnabled, err := imagemounter.IsDevModeEnabled(d.GoIOSDeviceEntry)
	if err != nil {
		return fmt.Errorf("could not check developer mode status on device `%s` - %w", d.GetUDID(), err)
	}
	if !devModeEnabled {
		return fmt.Errorf("device `%s` is iOS 16+ but developer mode is not enabled", d.GetUDID())
	}
	return nil
}

func (d *IOSDevice) getDeviceInfoAndScreenSize() error {
	plistValues, err := ios.GetValuesPlist(d.GoIOSDeviceEntry)
	if err != nil {
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Could not get info plist values with go-ios for device `%v` - %v", d.GetUDID(), err)
		d.Reset("Failed to get info plist values with go-ios.")
		return err
	}
	d.HardwareModel = plistValues["HardwareModel"].(string)

	if d.DBDevice.ScreenHeight == "" || d.DBDevice.ScreenWidth == "" {
		if err := d.updateScreenSize(plistValues["ProductType"].(string)); err != nil {
			logger.ProviderLogger.LogErrorf("ios_device_setup", "Failed to update screen dimensions for device `%s` - %s", d.GetUDID(), err)
			d.Reset("Failed to update screen dimensions for device.")
			return err
		}
	}
	return nil
}

func (d *IOSDevice) setupTunnelIfNeeded() error {
	// Free a tunnel port still held from a previous run: Reset is a no-op once the device is
	// already in `init` (e.g. reset concurrently mid-setup), so a port allocated later stays held
	providerutil.ReleasePorts(&d.TunnelPort)

	tunnelPort, err := providerutil.GetFreePort()
	if err != nil {
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Could not allocate free tunnel port for device `%v` - %v", d.GetUDID(), err)
		d.Reset("Failed to allocate free tunnel port for device.")
		return err
	}
	d.TunnelPort = tunnelPort
	intTunnelPort, _ := strconv.Atoi(tunnelPort)
	d.GoIOSDeviceEntry.UserspaceTUNPort = intTunnelPort

	if d.SemVer.Compare(semver.MustParse("17.4.0")) < 0 {
		return nil
	}

	deviceTunnel, err := d.createTunnel()
	if err != nil {
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Failed to create userspace tunnel for device `%s` - %v", d.GetUDID(), err)
		d.Reset("Failed to create userspace tunnel for device.")
		return err
	}
	d.GoIOSTunnel = deviceTunnel

	d.GoIOSDeviceEntry.UserspaceTUNPort = d.GoIOSTunnel.UserspaceTUNPort
	d.GoIOSDeviceEntry.UserspaceTUN = d.GoIOSTunnel.UserspaceTUN

	if err := d.deviceWithRsdProvider(); err != nil {
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Failed to create go-ios device entry with rsd provider for device `%s` - %v", d.GetUDID(), err)
		d.Reset("Failed to create go-ios device entry with rsd provider for device.")
		return err
	}
	return nil
}

func (d *IOSDevice) allocateAndForwardPorts() error {
	// Free ports still held from a previous run: Reset is a no-op once the device is already
	// in `init` (e.g. reset concurrently mid-setup), so ports allocated later in that run stay held
	providerutil.ReleasePorts(&d.WDAPort, &d.StreamPort, &d.WDAStreamPort, &d.GadsAppPort)

	// The WebDriverAgent server and MJPEG stream ports exist only on a device that runs it
	if d.UsesWebDriverAgent() {
		wdaPort, err := providerutil.GetFreePort()
		if err != nil {
			return fmt.Errorf("could not allocate free WebDriverAgent port - %w", err)
		}
		d.WDAPort = wdaPort

		wdaStreamPort, err := providerutil.GetFreePort()
		if err != nil {
			return fmt.Errorf("could not allocate free WebDriverAgent stream port - %w", err)
		}
		d.WDAStreamPort = wdaStreamPort

		go d.goIosForward(d.WDAPort, "8100")
		go d.goIosForward(d.WDAStreamPort, "9100")
	}

	streamPort, err := providerutil.GetFreePort()
	if err != nil {
		return fmt.Errorf("could not allocate free iOS stream port - %w", err)
	}
	d.StreamPort = streamPort
	go d.goIosForward(d.StreamPort, gadsIOSBroadcastStreamDevicePort)

	// The GADS app server is used to start the broadcast and to upload files
	gadsAppPort, err := providerutil.GetFreePort()
	if err != nil {
		return fmt.Errorf("could not allocate free GADS app port - %w", err)
	}
	d.GadsAppPort = gadsAppPort
	go d.goIosForward(d.GadsAppPort, gadsIOSAppDevicePort)
	return nil
}

func (d *IOSDevice) startWebDriverAgent() error {
	// iOS 17.0-17.3 cannot run WDA: DVTSecureSocketProxy was removed in the DDI shipped
	// with Xcode 15.4+, and testmanagerd (Xcode 15 path) requires an RSD tunnel that is
	// only available from iOS 17.4. Upgrading the device to iOS 17.4+ resolves this.
	if d.SemVer.Major() == 17 && d.SemVer.Compare(semver.MustParse("17.4.0")) < 0 {
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Device `%s` runs iOS 17.0-17.3 which is not supported - upgrade to iOS 17.4+", d.GetUDID())
		d.Reset("iOS 17.0-17.3 is not supported. Please upgrade the device to iOS 17.4 or newer.")
		return fmt.Errorf("iOS 17.0-17.3 is not supported - upgrade the device to iOS 17.4+")
	}

	if err := d.installApp(fmt.Sprintf("%s/WebDriverAgent.ipa", config.ProviderConfig.ProviderFolder)); err != nil {
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Could not install WebDriverAgent on device `%s` - %s", d.GetUDID(), err)
		d.Reset("Failed to install WebDriverAgent on device.")
		return err
	}
	go d.runWDA()
	return nil
}

func (d *IOSDevice) waitForWebDriverAgent() error {
	go d.checkWebDriverAgentUp()

	select {
	case <-d.WdaReadyChan:
		logger.ProviderLogger.LogInfof("ios_device_setup", "Successfully started WebDriverAgent for device `%v` forwarded on port %v", d.GetUDID(), d.WDAPort)
		return nil
	case <-time.After(60 * time.Second):
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Did not successfully start WebDriverAgent on device `%v` in 60 seconds", d.GetUDID())
		d.Reset("Failed to start WebDriverAgent on device.")
		return fmt.Errorf("WDA did not start in time")
	}
}

func (d *IOSDevice) applyStreamConfig() error {
	if err := d.ApplyStreamSettings(); err != nil {
		return fmt.Errorf("could not apply device stream settings - %w", err)
	}
	if err := d.UpdateStreamSettingsOnDevice(); err != nil {
		return fmt.Errorf("could not create WebDriverAgent session or update its stream settings - %w", err)
	}
	return nil
}

func (d *IOSDevice) setupAppiumIfNeeded() error {
	if !config.ProviderConfig.SetupAppiumServers {
		return nil
	}
	return setupAppiumForDevice(d)
}

// Reset overrides RuntimeState.Reset to close iOS tunnels and free iOS-specific ports.
func (d *IOSDevice) Reset(reason string) {
	if d.ResetBase(reason) {
		// The controllers hold connections that go through the tunnel closed below
		d.closeControllers()
		if d.GoIOSTunnel.Address != "" {
			d.GoIOSTunnel.Close()
		}
		inUse := providerutil.ReleasePorts(&d.WDAPort, &d.StreamPort, &d.WDAStreamPort, &d.GadsAppPort, &d.TunnelPort)
		logger.ProviderLogger.LogInfof("provider", "Released host ports for device `%v`, %d ports still allocated on the provider", d.GetUDID(), inUse)
	}
}

// AppiumCapabilities returns the iOS-specific Appium server capabilities.
func (d *IOSDevice) AppiumCapabilities() models.AppiumServerCapabilities {
	return models.AppiumServerCapabilities{
		UDID:                  d.GetUDID(),
		WdaURL:                "http://localhost:" + d.WDAPort,
		WdaLocalPort:          d.WDAPort,
		WdaLaunchTimeout:      "120000",
		WdaConnectionTimeout:  "240000",
		ClearSystemFiles:      "false",
		PreventWdaAttachments: "true",
		SimpleIsVisibleCheck:  "false",
		AutomationName:        "XCUITest",
		PlatformName:          "iOS",
		DeviceName:            d.DBDevice.Name,
	}
}

func (d *IOSDevice) goIosForward(hostPort string, devicePort string) {
	hostPortInt, _ := strconv.Atoi(hostPort)
	devicePortInt, _ := strconv.Atoi(devicePort)

	cl, err := forward.Forward(d.GoIOSDeviceEntry, uint16(hostPortInt), uint16(devicePortInt))
	if err != nil {
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Failed to forward device port %s to host port %s for device `%s` - %s", devicePort, hostPort, d.GetUDID(), err)
		d.Reset("Failed to forward device port to host port due to an error.")
		return
	}

	<-d.Context.Done()
	cl.Close()
}

// UpdateStreamSettingsOnDevice updates WebDriverAgent stream settings. They configure
// the WebDriverAgent MJPEG stream, so there is nothing to update on a device without it.
func (d *IOSDevice) UpdateStreamSettingsOnDevice() error {
	if !d.UsesWebDriverAgent() {
		return nil
	}
	mjpegSettings := models.WDAMjpegSettingsNew{
		Framerate:         d.StreamTargetFPS,
		ScreenshotQuality: d.StreamJpegQuality,
		ScalingFactor:     d.StreamScalingFactor,
	}
	requestBody, err := json.Marshal(mjpegSettings)
	if err != nil {
		return err
	}

	var url = fmt.Sprintf("http://localhost:%v/gads-update-stream-settings", d.WDAPort)
	response, err := http.Post(url, "application/json", bytes.NewBuffer(requestBody))
	if err != nil {
		return err
	}
	if response.StatusCode != 200 {
		return fmt.Errorf("could not successfully update WDA stream settings, status code=%v", response.StatusCode)
	}
	return nil
}

const (
	ddiDownloadBaseURL = "https://raw.githubusercontent.com/doronz88/DeveloperDiskImage/main/DeveloperDiskImages"
	ddiImageFile       = "DeveloperDiskImage.dmg"
	ddiSignatureFile   = "DeveloperDiskImage.dmg.signature"
)

// DDI versions available in doronz88/DeveloperDiskImage under DeveloperDiskImages/.
var ddiAvailableVersions = []string{
	"11.4",
	"12.0", "12.1", "12.2", "12.3", "12.4",
	"13.0", "13.1", "13.2", "13.3", "13.4", "13.5", "13.6", "13.7",
	"14.0", "14.1", "14.2", "14.3", "14.4", "14.5", "14.6", "14.7", "14.8",
	"15.0", "15.1", "15.2", "15.3", "15.4", "15.5", "15.6", "15.7", "15.8",
	"16.0", "16.1", "16.2", "16.3", "16.4", "16.5", "16.6", "16.7",
}

// Serializes DDI downloads so concurrent setups of same-version devices
// don't race on the same files.
var ddiDownloadMu sync.Mutex

// matchAvailableDDIVersion returns the closest available DDI version that is
// not newer than the device version (e.g. 16.7.8 -> 16.7, 15.7.2 -> 15.7).
func matchAvailableDDIVersion(deviceVersion *semver.Version) (string, error) {
	var best *semver.Version
	var bestString string
	for _, available := range ddiAvailableVersions {
		parsed := semver.MustParse(available)
		if parsed.GreaterThan(deviceVersion) {
			continue
		}
		if best == nil || parsed.GreaterThan(best) {
			best = parsed
			bestString = available
		}
	}
	if bestString == "" {
		return "", fmt.Errorf("no Developer Disk Image available for iOS %s, oldest available is %s", deviceVersion, ddiAvailableVersions[0])
	}
	return bestString, nil
}

// downloadDeveloperImage downloads the DDI for the device version from
// doronz88/DeveloperDiskImage, keeping the same on-disk layout as go-ios
// (<baseDir>/<version>/DeveloperDiskImage.dmg + .signature) so previously
// downloaded images keep being reused. Returns the path to the .dmg.
// The version is read live from the device - the DB
// OSVersion (d.SemVer) can be stale or truncated (e.g. `15` for a 15.8.x
// device) which would resolve to a wrong image.
func (d *IOSDevice) downloadDeveloperImage(baseDir string) (string, error) {
	allValues, err := ios.GetValues(d.GoIOSDeviceEntry)
	if err != nil {
		return "", fmt.Errorf("could not get device values to determine iOS version - %w", err)
	}
	deviceVersion, err := semver.NewVersion(allValues.Value.ProductVersion)
	if err != nil {
		return "", fmt.Errorf("failed parsing device ProductVersion `%s` - %w", allValues.Value.ProductVersion, err)
	}

	version, err := matchAvailableDDIVersion(deviceVersion)
	if err != nil {
		return "", err
	}

	ddiDownloadMu.Lock()
	defer ddiDownloadMu.Unlock()

	versionDir := filepath.Join(baseDir, version)
	imagePath := filepath.Join(versionDir, ddiImageFile)
	signaturePath := filepath.Join(versionDir, ddiSignatureFile)

	if fileExistsNonEmpty(imagePath) && fileExistsNonEmpty(signaturePath) {
		return imagePath, nil
	}

	if err := os.MkdirAll(versionDir, 0o755); err != nil {
		return "", fmt.Errorf("could not create DDI directory `%s` - %w", versionDir, err)
	}

	logger.ProviderLogger.LogInfof("ios_device_setup", "Downloading iOS %s DDI from doronz88/DeveloperDiskImage for device `%s`", version, d.GetUDID())
	for _, file := range []struct{ url, dest string }{
		{fmt.Sprintf("%s/%s/%s", ddiDownloadBaseURL, version, ddiImageFile), imagePath},
		{fmt.Sprintf("%s/%s/%s", ddiDownloadBaseURL, version, ddiSignatureFile), signaturePath},
	} {
		if err := downloadFileToPath(file.url, file.dest); err != nil {
			return "", fmt.Errorf("failed to download `%s` - %w", file.url, err)
		}
	}

	return imagePath, nil
}

func fileExistsNonEmpty(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Size() > 0
}

// downloadFileToPath streams a URL to a file, writing to a temp file first so
// a failed download never leaves a partial file at the destination.
func downloadFileToPath(url string, dest string) error {
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s returned status %d", url, resp.StatusCode)
	}

	tmp := dest + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dest)
}

func (d *IOSDevice) mountDeveloperImage() error {
	basedir := fmt.Sprintf("%s/devimages", config.ProviderConfig.ProviderFolder)

	var imagePath string
	var err error
	if d.SemVer.Major() >= 17 {
		imagePath = filepath.Join(config.ProviderConfig.ProviderFolder, "ios-ddi")
	} else {
		imagePath, err = d.downloadDeveloperImage(basedir)
	}
	if err != nil {
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Failed to download DDI for device `%s` - %s", d.GetUDID(), err)
		return fmt.Errorf("failed to download DDI: %w", err)
	}

	err = imagemounter.MountImage(d.GoIOSDeviceEntry, imagePath)
	if err != nil {
		if strings.Contains(err.Error(), "already mounted") || strings.Contains(err.Error(), "AlreadyMounted") {
			return nil
		}
		// Some devices mount the image and then reject the closing HangUp command, so
		// go-ios reports a failure for a mount that worked. Ask the device which images
		// it has mounted before treating it as one. The device can need a few seconds
		// before it lists the image, so the check is retried with a growing wait.
		if strings.Contains(err.Error(), "HangUp command failed") {
			logger.ProviderLogger.LogWarnf("ios_device_setup", "DDI mount for device `%s` ended with a rejected HangUp command, verifying the mount through the mounted images list", d.GetUDID())
			for attempt := 1; attempt <= ddiVerifyAttempts; attempt++ {
				time.Sleep(time.Duration(attempt*2) * time.Second)
				verifyErr := d.verifyDDIMounted()
				if verifyErr == nil {
					return nil
				}
				logger.ProviderLogger.LogWarnf("ios_device_setup", "DDI verification attempt %d of %d failed for device `%s` - %s", attempt, ddiVerifyAttempts, d.GetUDID(), verifyErr)
			}
		}
		return fmt.Errorf("failed to mount DDI: %w", err)
	}
	return nil
}

// ddiVerifyAttempts is how many times the mounted images list is checked after a
// mount that ended with a rejected HangUp command
const ddiVerifyAttempts = 3

// verifyDDIMounted returns nil when the device reports at least one mounted developer image
func (d *IOSDevice) verifyDDIMounted() error {
	mounter, err := imagemounter.NewImageMounter(d.GoIOSDeviceEntry)
	if err != nil {
		return fmt.Errorf("failed to create image mounter: %w", err)
	}
	defer mounter.Close()

	imageSignatures, err := mounter.ListImages()
	if err != nil {
		return fmt.Errorf("failed to list mounted images: %w", err)
	}
	if len(imageSignatures) == 0 {
		return fmt.Errorf("no developer images mounted on the device")
	}
	logger.ProviderLogger.LogInfof("ios_device_setup", "DDI verified as mounted on device `%s`", d.GetUDID())
	return nil
}

func (d *IOSDevice) pair() (pairErr error) {
	if config.ProviderConfig.UseIOSPairCache {
		if err := restorePairRecordToUsbmuxd(d.GetUDID()); err == nil {
			logger.ProviderLogger.LogInfof("ios_device_setup", "Restored cached pairing record for device `%s`, skipping pairing", d.GetUDID())
			return nil
		}
	}

	// Skip when a pairing record already exists - re-pairing is unnecessary and
	// go-ios Pair() can panic mid-flow depending on the device lockdown state.
	if _, err := ios.ReadPairRecord(d.GetUDID()); err == nil {
		logger.ProviderLogger.LogInfof("ios_device_setup", "Device `%s` already paired, skipping pair flow", d.GetUDID())
		return nil
	}

	logger.ProviderLogger.LogInfof("ios_device_setup", "Pairing device `%s`", d.GetUDID())

	defer func() {
		if pairErr == nil && config.ProviderConfig.UseIOSPairCache {
			cachePairRecord(d.GetUDID())
		}
	}()

	p12, err := os.ReadFile(fmt.Sprintf("%s/supervision.p12", config.ProviderConfig.ProviderFolder))
	if err != nil {
		logger.ProviderLogger.LogWarnf("ios_device_setup", "Could not read supervision.p12 file when pairing device with UDID: %s, falling back to unsupervised pairing - %s", d.GetUDID(), err)
		err = ios.Pair(d.GoIOSDeviceEntry)
		if err != nil {
			return fmt.Errorf("Could not perform unsupervised pairing successfully - %s", err)
		}
		return nil
	}

	if config.ProviderConfig.SupervisionPassword == "" {
		err = ios.Pair(d.GoIOSDeviceEntry)
		if err != nil {
			return fmt.Errorf("Could not perform unsupervised pairing successfully - %s", err)
		}
		return nil
	}
	err = ios.PairSupervised(d.GoIOSDeviceEntry, p12, config.ProviderConfig.SupervisionPassword)
	if err != nil {
		logger.ProviderLogger.LogWarnf("ios_device_setup", "Failed to perform supervised pairing on device `%s`, falling back to unsupervised - %s", d.GetUDID(), err)
		err = ios.Pair(d.GoIOSDeviceEntry)
		if err != nil {
			return fmt.Errorf("Could not perform unsupervised pairing successfully - %s", err)
		}
		return nil
	}
	return nil
}

func (d *IOSDevice) getAllApps() ([]installationproxy.AppInfo, error) {
	svc, err := installationproxy.New(d.GoIOSDeviceEntry)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to installation proxy for all apps: %w", err)
	}
	defer svc.Close()
	return svc.BrowseAllApps()
}

func (d *IOSDevice) getUserApps() ([]installationproxy.AppInfo, error) {
	svc, err := installationproxy.New(d.GoIOSDeviceEntry)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to installation proxy for user apps: %w", err)
	}
	defer svc.Close()
	return svc.BrowseUserApps()
}

// isGadsManagedIOSApp reports whether the app is one GADS itself depends on
// (WebDriverAgent, the GADS app), which users should not uninstall or kill.
func isGadsManagedIOSApp(app installationproxy.AppInfo) bool {
	return strings.Contains(app.CFBundleExecutable(), "WebDriverAgentRunner") || app.CFBundleIdentifier() == gadsIOSAppBundleID
}

// GetInstalledApps returns detailed info about installed apps.
func (d *IOSDevice) GetInstalledApps() ([]models.DeviceApp, error) {
	var installedApps = make([]models.DeviceApp, 0)
	var allApps, userApps []installationproxy.AppInfo

	g, _ := errgroup.WithContext(context.Background())
	g.Go(func() error {
		var err error
		allApps, err = d.getAllApps()
		return err
	})
	g.Go(func() error {
		var err error
		userApps, err = d.getUserApps()
		return err
	})
	if err := g.Wait(); err != nil {
		return installedApps, err
	}

	bundleIdToExecutable := make(map[string]string, len(allApps))
	for _, app := range allApps {
		bundleIdToExecutable[app.CFBundleIdentifier()] = app.CFBundleExecutable()
	}

	for _, userApp := range userApps {
		if !isGadsManagedIOSApp(userApp) {
			installedApps = append(installedApps, models.DeviceApp{AppName: userApp.CFBundleExecutable(), BundleIdentifier: userApp.CFBundleIdentifier(), CanUninstall: true})
		}
	}

	for _, bundleId := range constants.IOSSystemAppsBundleIds {
		appName := bundleIdToExecutable[bundleId]
		if appName == "" {
			appName = "Unknown name"
		}
		installedApps = append(installedApps, models.DeviceApp{AppName: appName, BundleIdentifier: bundleId, CanUninstall: false})
	}

	return installedApps, nil
}

// GetInstalledAppBundleIDs returns the bundle identifiers of all installed apps.
func (d *IOSDevice) GetInstalledAppBundleIDs() []string {
	var bundleIdentifiers = make([]string, 0)
	installedAppsInfo, err := d.GetInstalledApps()
	if err != nil {
		return bundleIdentifiers
	}
	for _, installedApp := range installedAppsInfo {
		bundleIdentifiers = append(bundleIdentifiers, installedApp.BundleIdentifier)
	}
	return bundleIdentifiers
}

// UninstallApp uninstalls an app by bundle ID.
func (d *IOSDevice) UninstallApp(bundleID string) error {
	svc, err := installationproxy.New(d.GoIOSDeviceEntry)
	if err != nil {
		return fmt.Errorf("failed creating installation proxy connection - %v", err)
	}
	return svc.Uninstall(bundleID)
}

// InstallApp installs an app from a file in the provider folder.
func (d *IOSDevice) InstallApp(appName string) error {
	appPath := fmt.Sprintf("%s/%s", config.ProviderConfig.ProviderFolder, appName)
	return d.installApp(appPath)
}

func (d *IOSDevice) installApp(appPath string) error {
	if config.ProviderConfig.OS == "windows" {
		appPath = strings.TrimPrefix(appPath, "./")
	}

	logger.ProviderLogger.LogInfof("install_app_ios", "Attempting to install app `%s` on device `%s`", appPath, d.GetUDID())
	conn, err := zipconduit.New(d.GoIOSDeviceEntry)
	if err != nil {
		logger.ProviderLogger.LogInfof("install_app_ios", "Failed to create zipconduit connection when installing app `%s` on device `%s`", appPath, d.GetUDID())
		d.Reset("Failed to create zipconduit connection for app installation.")
		return err
	}
	if err := conn.SendFile(appPath); err != nil {
		logger.ProviderLogger.LogInfof("install_app_ios", "Failed to send app file when installing app `%s` on device `%s`", appPath, d.GetUDID())
		d.Reset("Failed to send app file for installation.")
		return err
	}
	return nil
}

func (d *IOSDevice) launchApp(bundleID string, killExisting bool) error {
	pControl, err := instruments.NewProcessControl(d.GoIOSDeviceEntry)
	if err != nil {
		return fmt.Errorf("failed to initiate process control - %s", err)
	}

	opts := map[string]any{}
	if killExisting {
		opts["KillExisting"] = 1
	}
	_, err = pControl.LaunchAppWithArgs(bundleID, nil, nil, opts)
	if err != nil {
		d.Reset("Failed to launch app with bundleID due to process control error.")
		return fmt.Errorf("failed to launch app with bundleID `%s` - %s", bundleID, err)
	}
	return nil
}

// startAppProcess launches an app like launchApp but leaves the device alone when
// the launch fails, for callers where a failed launch should not re-provision it.
func (d *IOSDevice) startAppProcess(bundleID string, killExisting bool) error {
	pControl, err := instruments.NewProcessControl(d.GoIOSDeviceEntry)
	if err != nil {
		return fmt.Errorf("failed to initiate process control - %w", err)
	}
	defer pControl.Close()

	launchOptions := map[string]any{}
	if killExisting {
		launchOptions["KillExisting"] = 1
	}
	if _, err := pControl.LaunchAppWithArgs(bundleID, nil, nil, launchOptions); err != nil {
		return fmt.Errorf("failed to launch app with bundleID `%s` - %w", bundleID, err)
	}
	return nil
}

// LaunchApp launches an app by bundle ID (for the PlatformDevice interface).
func (d *IOSDevice) LaunchApp(bundleID string) error {
	return d.launchApp(bundleID, true)
}

func (d *IOSDevice) checkWebDriverAgentUp() {
	var netClient = &http.Client{Timeout: time.Second * 30}
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://localhost:%v/status", d.WDAPort), nil)

	loops := 0
	for {
		if loops >= 30 {
			d.Reset("WebDriverAgent did not respond within the expected time.")
			return
		}
		resp, err := netClient.Do(req)
		if err != nil {
			time.Sleep(1 * time.Second)
		} else {
			if resp.StatusCode == http.StatusOK {
				d.WdaReadyChan <- true
				return
			}
		}
		loops++
	}
}

func (d *IOSDevice) createTunnel() (tunnel.Tunnel, error) {
	tun, err := tunnel.ConnectUserSpaceTunnelLockdown(d.GoIOSDeviceEntry, d.GoIOSDeviceEntry.UserspaceTUNPort)
	tun.UserspaceTUN = true
	tun.UserspaceTUNPort = d.GoIOSDeviceEntry.UserspaceTUNPort
	return tun, err
}

func (d *IOSDevice) deviceWithRsdProvider() error {
	rsdService, err := ios.NewWithAddrPortDevice(d.GoIOSTunnel.Address, d.GoIOSTunnel.RsdPort, d.GoIOSDeviceEntry)
	if err != nil {
		return err
	}
	defer rsdService.Close()
	rsdProvider, err := rsdService.Handshake()
	if err != nil {
		return err
	}
	newEntry, err := ios.GetDeviceWithAddress(d.GetUDID(), d.GoIOSTunnel.Address, rsdProvider)
	if err != nil {
		return err
	}
	newEntry.UserspaceTUN = d.GoIOSDeviceEntry.UserspaceTUN
	newEntry.UserspaceTUNPort = d.GoIOSDeviceEntry.UserspaceTUNPort
	d.GoIOSDeviceEntry = newEntry

	return nil
}

func (d *IOSDevice) runWDA() {
	testConfig := testmanagerd.TestConfig{
		BundleId:           config.ProviderConfig.WdaBundleID,
		TestRunnerBundleId: config.ProviderConfig.WdaBundleID,
		XctestConfigName:   "WebDriverAgentRunner.xctest",
		Device:             d.GoIOSDeviceEntry,
		Listener:           testmanagerd.NewTestListener(io.Discard, io.Discard, os.TempDir()),
	}
	_, err := testmanagerd.RunTestWithConfig(d.Context, testConfig)
	if err != nil {
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Failed to run WebDriverAgent via testmanagerd on device `%s` - %s", d.GetUDID(), err)
		d.Reset("Failed to run WebDriverAgent due to an error.")
	}
}

func (d *IOSDevice) updateScreenSize(deviceMachineCode string) error {
	if dimensions, ok := constants.IOSDeviceInfoMap[deviceMachineCode]; ok {
		d.DBDevice.ScreenHeight = dimensions.Height
		d.DBDevice.ScreenWidth = dimensions.Width
	} else {
		// A model newer than the map - ask the device itself
		screenWidth, screenHeight, err := d.readScreenSizeFromDevice()
		if err != nil {
			return fmt.Errorf("device machine code `%s` is not in the IOSDeviceInfoMap map and the screen size could not be read from the device - %w", deviceMachineCode, err)
		}
		logger.ProviderLogger.LogInfof("ios_device_setup", "Device machine code `%s` of device `%s` is not in the IOSDeviceInfoMap map, using the screen size `%sx%s` reported by the device", deviceMachineCode, d.GetUDID(), screenWidth, screenHeight)
		d.DBDevice.ScreenWidth = screenWidth
		d.DBDevice.ScreenHeight = screenHeight
	}

	return persistDeviceFacts(d.GetUDID(), models.ProviderDeviceFacts{ScreenWidth: d.DBDevice.ScreenWidth, ScreenHeight: d.DBDevice.ScreenHeight})
}

// lockdownScreenDomain is the lockdown domain that holds the display properties of a device.
const lockdownScreenDomain = "com.apple.mobile.iTunes"

// readScreenSizeFromDevice returns the screen size in points as reported by lockdown.
// Lockdown reports the size in pixels together with the scale factor - GADS works
// with points, like the IOSDeviceInfoMap map.
func (d *IOSDevice) readScreenSizeFromDevice() (screenWidth string, screenHeight string, err error) {
	lockdownConnection, err := ios.ConnectLockdownWithSession(d.GoIOSDeviceEntry)
	if err != nil {
		return "", "", err
	}
	defer lockdownConnection.Close()

	// The three display properties, read one by one from the same connection
	readScreenProperty := func(propertyName string) (float64, error) {
		propertyValue, err := lockdownConnection.GetValueForDomain(propertyName, lockdownScreenDomain)
		if err != nil {
			return 0, fmt.Errorf("failed to read `%s` - %w", propertyName, err)
		}
		return lockdownNumber(propertyName, propertyValue)
	}

	pixelWidth, err := readScreenProperty("ScreenWidth")
	if err != nil {
		return "", "", err
	}
	pixelHeight, err := readScreenProperty("ScreenHeight")
	if err != nil {
		return "", "", err
	}
	scaleFactor, err := readScreenProperty("ScreenScaleFactor")
	if err != nil {
		return "", "", err
	}

	return pointsFromPixels(pixelWidth, scaleFactor), pointsFromPixels(pixelHeight, scaleFactor), nil
}

// lockdownNumber converts a numeric lockdown value, which the plist decoder returns
// as an integer or a float depending on how the device encoded it.
func lockdownNumber(propertyName string, propertyValue any) (float64, error) {
	var number float64
	switch typedValue := propertyValue.(type) {
	case uint64:
		number = float64(typedValue)
	case int64:
		number = float64(typedValue)
	case float64:
		number = typedValue
	default:
		return 0, fmt.Errorf("lockdown value `%s` is not a number - %v", propertyName, propertyValue)
	}
	if number <= 0 {
		return 0, fmt.Errorf("lockdown value `%s` is not a positive number - %v", propertyName, propertyValue)
	}
	return number, nil
}

// pointsFromPixels converts a screen dimension from pixels to points.
func pointsFromPixels(pixels, scaleFactor float64) string {
	return strconv.Itoa(int(math.Round(pixels / scaleFactor)))
}

func (d *IOSDevice) getProcessPid(processName string) (uint64, error) {
	svc, err := instruments.NewDeviceInfoService(d.GoIOSDeviceEntry)
	if err != nil {
		return 0, fmt.Errorf("failed to create device info service for device `%s`", d.GetUDID())
	}
	defer svc.Close()

	processList, err := svc.ProcessList()
	if err != nil {
		return 0, fmt.Errorf("failed to get process list for device `%s` - %s", d.GetUDID(), err)
	}

	for _, process := range processList {
		if process.Pid > 1 && process.Name == processName {
			return process.Pid, nil
		}
	}
	return 0, fmt.Errorf("no process with name `%s` found on device `%s`", processName, d.GetUDID())
}

func (d *IOSDevice) disableProcessMemoryLimit(pid uint64) error {
	pControl, err := instruments.NewProcessControl(d.GoIOSDeviceEntry)
	if err != nil {
		return fmt.Errorf("failed to create process control instance for device `%s` - %s", d.GetUDID(), err)
	}

	disabled, err := pControl.DisableMemoryLimit(pid)
	if err != nil {
		return fmt.Errorf("failed to disable memory limit for pid `%v` for device `%s` - %s", pid, d.GetUDID(), err)
	}
	if !disabled {
		return fmt.Errorf("failed to disable memory limit for pid `%v` for device `%s` without explicit error", pid, d.GetUDID())
	}
	return nil
}

// GetRunningApps returns a list of running apps on the device that are killable.
func (d *IOSDevice) GetRunningApps() ([]models.RunningApp, error) {
	var runningApps = make([]models.RunningApp, 0)

	var allApps, userApps []installationproxy.AppInfo
	var procList []instruments.ProcessInfo

	g, _ := errgroup.WithContext(context.Background())
	g.Go(func() error {
		svc, err := installationproxy.New(d.GoIOSDeviceEntry)
		if err != nil {
			return fmt.Errorf("failed to connect to installation proxy for all apps: %w", err)
		}
		defer svc.Close()
		allApps, err = svc.BrowseAllApps()
		return err
	})
	g.Go(func() error {
		svc, err := installationproxy.New(d.GoIOSDeviceEntry)
		if err != nil {
			return fmt.Errorf("failed to connect to installation proxy for user apps: %w", err)
		}
		defer svc.Close()
		userApps, err = svc.BrowseUserApps()
		return err
	})
	g.Go(func() error {
		svc, err := instruments.NewDeviceInfoService(d.GoIOSDeviceEntry)
		if err != nil {
			return fmt.Errorf("failed to create device info service: %w", err)
		}
		defer svc.Close()
		procList, err = svc.ProcessList()
		return err
	})

	if err := g.Wait(); err != nil {
		return runningApps, err
	}

	execToBundleId := make(map[string]string, len(allApps))
	for _, app := range allApps {
		execToBundleId[app.CFBundleExecutable()] = app.CFBundleIdentifier()
	}

	appsAllowList := make(map[string]bool)
	for _, bundleId := range constants.IOSSystemAppsBundleIds {
		appsAllowList[bundleId] = true
	}
	for _, userApp := range userApps {
		if !isGadsManagedIOSApp(userApp) {
			appsAllowList[userApp.CFBundleIdentifier()] = true
		}
	}

	for _, proc := range procList {
		bundleID, found := execToBundleId[proc.Name]
		if !found {
			continue
		}
		if appsAllowList[bundleID] {
			runningApps = append(runningApps, models.RunningApp{AppName: proc.Name, BundleIdentifier: bundleID})
		}
	}

	return runningApps, nil
}

// killAppWithGoIOS kills a running app by bundle identifier through the go-ios
// instruments services. It does not need WebDriverAgent.
func (d *IOSDevice) killAppWithGoIOS(bundleIdentifier string) error {
	var allApps []installationproxy.AppInfo
	var processList []instruments.ProcessInfo

	g, _ := errgroup.WithContext(context.Background())
	g.Go(func() error {
		svc, err := installationproxy.New(d.GoIOSDeviceEntry)
		if err != nil {
			return fmt.Errorf("failed to connect to installation proxy: %w", err)
		}
		defer svc.Close()
		allApps, err = svc.BrowseAllApps()
		return err
	})
	g.Go(func() error {
		infoService, err := instruments.NewDeviceInfoService(d.GoIOSDeviceEntry)
		if err != nil {
			return fmt.Errorf("failed to create device info service - %w", err)
		}
		defer infoService.Close()
		processList, err = infoService.ProcessList()
		return err
	})

	if err := g.Wait(); err != nil {
		return err
	}

	pControl, err := instruments.NewProcessControl(d.GoIOSDeviceEntry)
	if err != nil {
		return fmt.Errorf("failed to create process control service - %w", err)
	}
	defer pControl.Close()

	var appProcessName string
	for _, app := range allApps {
		if app.CFBundleIdentifier() == bundleIdentifier {
			appProcessName = app.CFBundleExecutable()
		}
	}
	if appProcessName == "" {
		return fmt.Errorf("app with bundle identifier `%s` is not installed on device", bundleIdentifier)
	}

	for _, p := range processList {
		if p.Name == appProcessName {
			return pControl.KillProcess(p.Pid)
		}
	}
	return fmt.Errorf("app with bundle id `%s` is not running", bundleIdentifier)
}

func (d *IOSDevice) KillApp(bundleId string) error {
	if !d.UsesWebDriverAgent() {
		return d.killAppWithGoIOS(bundleId)
	}
	url := fmt.Sprintf("http://localhost:%v/wda/apps/terminate", d.GetWDAPort())
	body := strings.NewReader(fmt.Sprintf(`{"bundleId":%q}`, bundleId))
	client := &http.Client{Timeout: 20 * time.Second}

	resp, err := client.Post(url, "application/json", body)
	if err != nil {
		return fmt.Errorf("KillAppWDA: POST %s failed - %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("KillAppWDA: POST %s returned %d: %s", url, resp.StatusCode, string(respBody))
	}
	return nil
}

// GetScreenSize returns the device screen dimensions.
func (d *IOSDevice) GetScreenSize() (width, height string, err error) {
	return d.DBDevice.ScreenWidth, d.DBDevice.ScreenHeight, nil
}

// GetHardwareModel returns the hardware model string.
func (d *IOSDevice) GetHardwareModel() (string, error) {
	return d.HardwareModel, nil
}

// GetCurrentRotation returns "portrait" or "landscape" based on the interface
// orientation of the foreground application reported by WebDriverAgent.
//
// Without WebDriverAgent there is nothing to read the orientation from, so the
// device is reported as portrait.
func (d *IOSDevice) GetCurrentRotation() (string, error) {
	if !d.UsesWebDriverAgent() {
		return "portrait", nil
	}
	url := fmt.Sprintf("http://localhost:%v/orientation", d.GetWDAPort())
	client := &http.Client{Timeout: 20 * time.Second}

	resp, err := client.Get(url)
	if err != nil {
		return "portrait", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "portrait", err
	}
	if resp.StatusCode != http.StatusOK {
		return "portrait", fmt.Errorf("WebDriverAgent returned status %d - %s", resp.StatusCode, string(body))
	}

	var orientationResp struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(body, &orientationResp); err != nil {
		return "portrait", err
	}
	if strings.EqualFold(orientationResp.Value, "landscape") {
		return "landscape", nil
	}
	return "portrait", nil
}

// ChangeRotation changes the device rotation to "portrait" or "landscape" via
// WebDriverAgent, which waits for the interface to reach the requested
// orientation and reverts the pending device orientation when the foreground
// app does not support it. A non-OK status only means the rotation was not
// applied - the caller reads the rotation back to report the effective one.
func (d *IOSDevice) ChangeRotation(rotation string) error {
	if !d.UsesWebDriverAgent() {
		return fmt.Errorf("changing the rotation is not supported for iOS devices that run without WebDriverAgent")
	}
	url := fmt.Sprintf("http://localhost:%v/orientation", d.GetWDAPort())
	body := strings.NewReader(fmt.Sprintf(`{"orientation":%q}`, strings.ToUpper(rotation)))
	client := &http.Client{Timeout: 20 * time.Second}

	resp, err := client.Post(url, "application/json", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		d.Logger.LogDebugf("ios_rotation", "WebDriverAgent did not rotate device `%s` to `%s` - the foreground app may not support this orientation", d.GetUDID(), rotation)
	}
	return nil
}

// ApplyStreamSettings applies stream settings from DB to the device runtime state.
func (d *IOSDevice) ApplyStreamSettings() error {
	return applyDeviceStreamSettings(d)
}

// Gets the connected iOS devices using the `go-ios` library
func getConnectedDevicesIOS() []string {
	var connectedDevices []string

	deviceList, err := ios.ListDevices()
	if err != nil {
		return connectedDevices
	}

	for _, connDevice := range deviceList.DeviceList {
		connectedDevices = append(connectedDevices, connDevice.Properties.SerialNumber)
	}
	return connectedDevices
}
