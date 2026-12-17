/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package config

import (
	"GADS/common/models"
	"GADS/provider/hubclient"
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var ProviderConfig = &models.Provider{}

// fileDownloadTimeout bounds the download of provider setup files (WebDriverAgent,
// supervision profile) from the hub
const fileDownloadTimeout = 10 * time.Minute

// The latest configuration fetched from the hub. ProviderConfig is derived from it
// once at startup; the rest (devices, stream settings) is read through the accessors
// below so a refresh takes effect without a provider restart.
var (
	bootstrapMutex sync.RWMutex
	bootstrap      models.ProviderBootstrap
)

// localAPIURL is the base URL of the provider's loopback-only HTTP listener
var localAPIURL atomic.Value

// SetLocalAPIURL records where the provider's loopback-only HTTP listener is
// reachable. It is set once at startup, before any device is set up.
func SetLocalAPIURL(baseURL string) {
	localAPIURL.Store(baseURL)
}

// LocalAPIURL returns the base URL processes on the provider host use to call the
// provider, e.g. `http://127.0.0.1:53211`. The port is picked by the OS at startup.
func LocalAPIURL() string {
	baseURL, _ := localAPIURL.Load().(string)
	return baseURL
}

// SetupConfig fetches the provider configuration from the hub and prepares ProviderConfig.
func SetupConfig(nickname, folder, hubAddress string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	fetchedBootstrap, err := hubclient.Default.FetchConfig(ctx)
	if err != nil {
		log.Fatalf("Failed to get provider configuration from the hub at `%s` - %s", hubAddress, err)
	}
	if fetchedBootstrap.Provider.Nickname == "" {
		log.Fatal("Provider with this nickname is not registered in the hub")
	}

	bootstrapMutex.Lock()
	bootstrap = fetchedBootstrap
	bootstrapMutex.Unlock()

	provider := fetchedBootstrap.Provider
	provider.ProviderFolder = folder
	provider.HubAddress = strings.TrimSuffix(hubAddress, "/")
	// An empty bundle ID stays empty - a provider without Appium servers may have no
	// WebDriverAgent at all, and the suffix alone would look like a configured one
	if provider.WdaBundleID != "" && !strings.HasSuffix(provider.WdaBundleID, ".xctrunner") {
		provider.WdaBundleID = fmt.Sprintf("%s.xctrunner", provider.WdaBundleID)
	}

	ProviderConfig = &provider
}

// RefreshBootstrap fetches the configuration from the hub again and replaces the
// cached copy. It reports whether the provider's own record differs from the one
// the provider started with - those settings are only applied at startup, so the
// caller should tell the operator a restart is needed.
func RefreshBootstrap(ctx context.Context) (providerRecordChanged bool, err error) {
	fetchedBootstrap, err := hubclient.Default.FetchConfig(ctx)
	if err != nil {
		return false, err
	}

	bootstrapMutex.Lock()
	defer bootstrapMutex.Unlock()

	// The hub stamps the record every second - not a configuration change
	previousRecord := bootstrap.Provider
	previousRecord.LastUpdatedTimestamp = 0
	fetchedRecord := fetchedBootstrap.Provider
	fetchedRecord.LastUpdatedTimestamp = 0
	providerRecordChanged = previousRecord != fetchedRecord

	bootstrap = fetchedBootstrap
	return providerRecordChanged, nil
}

// AppliedConfigVersion returns the hub configuration version of the cached configuration.
func AppliedConfigVersion() int64 {
	bootstrapMutex.RLock()
	defer bootstrapMutex.RUnlock()
	return bootstrap.ConfigVersion
}

// ProviderDevices returns a copy of the devices registered to this provider in the hub.
func ProviderDevices() []models.DBDevice {
	bootstrapMutex.RLock()
	defer bootstrapMutex.RUnlock()
	providerDevices := make([]models.DBDevice, len(bootstrap.Devices))
	copy(providerDevices, bootstrap.Devices)
	return providerDevices
}

// DefaultWorkspaceID returns the id of the workspace devices without one belong to.
func DefaultWorkspaceID() string {
	bootstrapMutex.RLock()
	defer bootstrapMutex.RUnlock()
	return bootstrap.DefaultWorkspaceID
}

// GlobalStreamSettings returns the stream settings applied to devices without their own.
func GlobalStreamSettings() models.StreamSettings {
	bootstrapMutex.RLock()
	defer bootstrapMutex.RUnlock()
	return bootstrap.GlobalStreamSettings
}

// TURNConfig returns the TURN relay settings configured in the hub.
func TURNConfig() models.TURNConfig {
	bootstrapMutex.RLock()
	defer bootstrapMutex.RUnlock()
	return bootstrap.TURNConfig
}

// DeviceStreamSettings returns the stream settings saved for a specific device, if any.
func DeviceStreamSettings(udid string) (models.DeviceStreamSettings, bool) {
	bootstrapMutex.RLock()
	defer bootstrapMutex.RUnlock()
	settings, ok := bootstrap.DeviceStreamSettings[udid]
	return settings, ok
}

// CacheDeviceFacts records device properties the provider just saved to the hub.
// The device sync loop copies configuration from the cached device records onto the
// live devices, so without this the freshly read values would be overwritten by the
// stale cached ones until the next configuration refresh. Empty facts are unknown
// and keep the cached value.
func CacheDeviceFacts(udid string, facts models.ProviderDeviceFacts) {
	bootstrapMutex.Lock()
	defer bootstrapMutex.Unlock()
	for deviceIndex := range bootstrap.Devices {
		cachedDevice := &bootstrap.Devices[deviceIndex]
		if cachedDevice.UDID != udid {
			continue
		}
		if facts.OSVersion != "" {
			cachedDevice.OSVersion = facts.OSVersion
		}
		if facts.ScreenWidth != "" {
			cachedDevice.ScreenWidth = facts.ScreenWidth
		}
		if facts.ScreenHeight != "" {
			cachedDevice.ScreenHeight = facts.ScreenHeight
		}
		return
	}
}

// CacheDeviceStreamSettings records stream settings the provider just saved to the
// hub, so a device reprovisioned before the next configuration refresh keeps them.
func CacheDeviceStreamSettings(settings models.DeviceStreamSettings) {
	bootstrapMutex.Lock()
	defer bootstrapMutex.Unlock()
	if bootstrap.DeviceStreamSettings == nil {
		bootstrap.DeviceStreamSettings = make(map[string]models.DeviceStreamSettings)
	}
	bootstrap.DeviceStreamSettings[settings.UDID] = settings
}

func SetupIOSSupervisionProfileFile() error {
	ctx, cancel := context.WithTimeout(context.Background(), fileDownloadTimeout)
	defer cancel()
	return hubclient.Default.DownloadFileByName(ctx, "supervision.p12", ProviderConfig.ProviderFolder)
}

// webDriverAgentAvailable is true once the WebDriverAgent IPA was downloaded and a
// bundle ID to run it with is configured. Set once at startup, read during device setup.
var webDriverAgentAvailable atomic.Bool

// WebDriverAgentAvailable reports whether the provider can install and run
// WebDriverAgent on its iOS devices.
func WebDriverAgentAvailable() bool {
	return webDriverAgentAvailable.Load()
}

// SetupWebDriverAgentFile downloads the WebDriverAgent IPA from the hub when the
// provider has one. A provider that requires WebDriverAgent (iOS devices with Appium
// servers) fails without it. For any other provider it is optional: when none is
// assigned the provider goes on without it, and only devices that cannot work
// without WebDriverAgent fail their setup.
func SetupWebDriverAgentFile() error {
	ctx, cancel := context.WithTimeout(context.Background(), fileDownloadTimeout)
	defer cancel()

	var downloadErr error
	if ProviderConfig.WebDriverAgentIPA != "" {
		// A provider references a specific uploaded WebDriverAgent IPA by its file id.
		// Download that one, but always write it under the fixed local name the install
		// step expects. An assigned IPA that cannot be downloaded is always an error.
		downloadErr = hubclient.Default.DownloadFileByID(ctx, ProviderConfig.WebDriverAgentIPA, ProviderConfig.ProviderFolder, "WebDriverAgent.ipa")
		if downloadErr != nil {
			return downloadErr
		}
	} else {
		// Fall back to the legacy fixed-filename lookup for providers configured before
		// the per-provider selection existed
		downloadErr = hubclient.Default.DownloadFileByName(ctx, "WebDriverAgent.ipa", ProviderConfig.ProviderFolder)
	}

	if ProviderConfig.RequiresWebDriverAgent() {
		if downloadErr != nil {
			return downloadErr
		}
		if ProviderConfig.WdaBundleID == "" {
			return fmt.Errorf("the provider has no WebDriverAgent bundle ID configured")
		}
	}

	webDriverAgentAvailable.Store(downloadErr == nil && ProviderConfig.WdaBundleID != "")
	return nil
}
