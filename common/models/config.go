/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package models

import (
	"fmt"
	"strings"
)

type Provider struct {
	OS               string `json:"os" bson:"os"`
	Nickname         string `json:"nickname" bson:"nickname"`
	ProvideAndroid   bool   `json:"provide_android" bson:"provide_android"`
	ProvideAndroidTv bool   `json:"provide_androidtv" bson:"provide_androidtv"`
	// Provide running Android emulators as ephemeral devices - discovered from `adb devices`,
	// never registered in the DB, identity derived from the AVD name.
	ProvideAndroidEmulators bool   `json:"provide_android_emulators" bson:"provide_android_emulators"`
	ProvideIOS              bool   `json:"provide_ios" bson:"provide_ios"`
	ProvideTizen            bool   `json:"provide_tizen" bson:"provide_tizen"`
	ProvideWebOS            bool   `json:"provide_webos" bson:"provide_webos"`
	ProvideRoku             bool   `json:"provide_roku" bson:"provide_roku"`
	WdaBundleID             string `json:"wda_bundle_id" bson:"wda_bundle_id"`
	WebDriverAgentIPA       string `json:"web_driver_agent_ipa" bson:"web_driver_agent_ipa"`
	SupervisionPassword     string `json:"supervision_password" bson:"supervision_password"`
	ProviderFolder          string `json:"-" bson:"-"`
	LastUpdatedTimestamp    int64  `json:"last_updated" bson:"last_updated"`
	UseGadsIosStream        bool   `json:"use_gads_ios_stream" bson:"use_gads_ios_stream"`
	HubAddress              string `json:"hub_address" bson:"-"`
	SetupAppiumServers      bool   `json:"setup_appium_servers" bson:"setup_appium_servers"`
	TURNUsernameSuffix      string `json:"-" bson:"-"`
	UseIOSPairCache         bool   `json:"-" bson:"-"`
	// SHA-256 hex of the secret the provider authenticates to the hub with. Never
	// serialized to JSON. `omitempty` keeps a provider update coming from the admin
	// form (which carries no hash) from wiping the stored value on upsert.
	SecretHash string `json:"-" bson:"secret_hash,omitempty"`
	// Whether the provider instance currently has its tunnel to the hub open. Runtime
	// state filled in by the hub when it lists providers, never persisted.
	Connected bool `json:"connected" bson:"-"`
}

// ProviderBootstrap is everything a provider needs from the hub to configure itself
// and its devices. The provider fetches it on startup and again whenever the hub
// reports a new ConfigVersion in the `/provider-update` response.
type ProviderBootstrap struct {
	Provider             Provider       `json:"provider"`
	Devices              []DBDevice     `json:"devices"`
	DefaultWorkspaceID   string         `json:"default_workspace_id"`
	GlobalStreamSettings StreamSettings `json:"global_stream_settings"`
	// Per-device stream setting overrides keyed by UDID - devices without an entry use the global settings
	DeviceStreamSettings map[string]DeviceStreamSettings `json:"device_stream_settings"`
	// TURN relay settings the provider uses to build the ICE servers of its WebRTC streams
	TURNConfig    TURNConfig `json:"turn_config"`
	ConfigVersion int64      `json:"config_version"`
}

// ProviderUpdateResult is the hub response to a `/provider-update` request.
type ProviderUpdateResult struct {
	// Changes whenever configuration a provider depends on was modified in the hub
	ConfigVersion int64 `json:"config_version"`
}

// ProviderLogBatch carries buffered provider and Appium logs from a provider to the hub.
type ProviderLogBatch struct {
	// Keyed by the log collection name - the provider nickname or a device UDID
	ProviderLogs map[string][]ProviderLog `json:"provider_logs,omitempty"`
	// Keyed by device UDID
	AppiumLogs map[string][]AppiumPluginLog `json:"appium_logs,omitempty"`
}

// ProviderSecretResponse returns a freshly generated provider secret - the only time it is readable.
type ProviderSecretResponse struct {
	Nickname string `json:"nickname"`
	Secret   string `json:"secret"`
}

// ProviderDeviceSync is the lightweight struct sent from provider to hub each second
// for each device. It carries only the runtime fields the hub needs.
type ProviderDeviceSync struct {
	UDID          string `json:"udid"`
	Connected     bool   `json:"connected"`
	ProviderState string `json:"provider_state"`
	// Appium session truth as reported by the device's appium-plugin. The marker
	// field distinguishes a provider that reports these from an older one whose
	// zero values would be indistinguishable from "no session" - the hub must not
	// act on the session fields unless the marker is true
	ReportsAppiumSessionState bool   `json:"reports_appium_session_state"`
	HasAppiumSession          bool   `json:"has_appium_session"`
	AppiumSessionID           string `json:"appium_session_id"`
	AppiumLastCommandTS       int64  `json:"appium_last_command_ts"`
	// Ephemeral device descriptor - set only for devices that exist solely in
	// provider memory (e.g. Android emulators) and have no DB record. The hub
	// upserts its device store entry from EphemeralDevice instead of the DB.
	// Both fields are omitted for regular devices so their payload is unchanged.
	Ephemeral       bool      `json:"ephemeral,omitempty"`
	EphemeralDevice *DBDevice `json:"ephemeral_device,omitempty"`
}

// DiscoveredDevice describes a USB device connected to a provider host that the
// provider has no configuration for. The hub registers it (or moves it to the
// reporting provider when it is already registered elsewhere) and hands it back
// through the provider configuration.
type DiscoveredDevice struct {
	UDID string `json:"udid"`
	// `android` or `ios`
	OS string `json:"os"`
	// Device name or model, used as the initial name of a newly registered device
	Name string `json:"name,omitempty"`
	// Empty when the provider could not read it yet (e.g. an unpaired iOS device)
	OSVersion string `json:"os_version,omitempty"`
}

// ProviderDeviceFacts are properties a provider reads from a device itself. Empty
// fields are unknown and leave the stored values untouched.
type ProviderDeviceFacts struct {
	OSVersion    string `json:"os_version,omitempty"`
	ScreenWidth  string `json:"screen_width,omitempty"`
	ScreenHeight string `json:"screen_height,omitempty"`
}

type ProviderData struct {
	ProviderData Provider             `json:"provider"`
	DeviceData   []ProviderDeviceSync `json:"device_data"`
	// Connected devices the provider has no configuration for. Omitted when there are
	// none, so the payload of a provider with nothing new is unchanged.
	DiscoveredDevices []DiscoveredDevice `json:"discovered_devices,omitempty"`
}

type HubConfig struct {
	HostAddress        string `json:"host_address"`
	Port               string `json:"port"`
	DataDir            string `json:"data_dir"`
	OSTempDir          string `json:"-"`
	FilesTempDir       string `json:"-"`
	OS                 string `json:"os"`
	AuthEnabled        bool   `json:"auth_enabled"`
	TURNUsernameSuffix string `json:"-"`
}

type MinioConfig struct {
	Endpoint        string `json:"endpoint" bson:"endpoint"`
	AccessKeyID     string `json:"access_key_id" bson:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key" bson:"secret_access_key"`
	UseSSL          bool   `json:"use_ssl" bson:"use_ssl"`
	Enabled         bool   `json:"enabled" bson:"enabled"`
}

type TURNConfig struct {
	Server       string `json:"server" bson:"server"`
	Port         int    `json:"port" bson:"port"`
	TLSPort      int    `json:"tls_port" bson:"tls_port"` // Optional turns: (TURN over TLS) port; 0 (default) disables TLS
	SharedSecret string `json:"shared_secret" bson:"shared_secret"`
	TTL          int    `json:"ttl" bson:"ttl"` // Time-to-live in seconds (default: 3600)
	Enabled      bool   `json:"enabled" bson:"enabled"`
}

// RequiresWebDriverAgent reports whether the provider cannot work without a WebDriverAgent
// IPA and bundle ID: it sets up iOS devices and runs Appium servers, and Appium drives
// iOS only through WebDriverAgent. A provider without Appium servers needs WebDriverAgent
// only for devices on the MJPEG stream type, so there it is optional.
func (p *Provider) RequiresWebDriverAgent() bool {
	return p.ProvideIOS && p.SetupAppiumServers
}

// ValidateWebDriverAgent rejects a provider that requires WebDriverAgent but has no
// IPA or no bundle ID assigned.
func (p *Provider) ValidateWebDriverAgent() error {
	if !p.RequiresWebDriverAgent() {
		return nil
	}
	if strings.TrimSpace(p.WebDriverAgentIPA) == "" {
		return fmt.Errorf("a WebDriverAgent IPA is required when the provider sets up iOS devices and Appium servers")
	}
	if strings.TrimSpace(p.WdaBundleID) == "" {
		return fmt.Errorf("the WebDriverAgent bundle ID is required when the provider sets up iOS devices and Appium servers")
	}
	return nil
}

// RegularizeProviderState applies business rules to ensure provider configuration is consistent
// If SetupAppiumServers is false, ProvideTizen, ProvideWebOS, ProvideAndroidTv and ProvideRoku must also be false since they require Appium servers
func (p *Provider) RegularizeProviderState() {
	if !p.SetupAppiumServers {
		p.ProvideTizen = false
		p.ProvideWebOS = false
		p.ProvideAndroidTv = false
		p.ProvideRoku = false
	}
}
