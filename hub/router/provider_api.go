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
	"GADS/common/api"
	"GADS/common/db"
	"GADS/common/models"
	"GADS/hub/auth"
	"GADS/hub/devices"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

// providerConfigVersion changes whenever configuration that providers depend on is
// modified through the hub. Providers receive it with every `/provider-update`
// response and re-fetch their configuration when it differs from the one they applied.
// It starts from the clock so a hub restart always produces a new value.
var providerConfigVersion atomic.Int64

func init() {
	providerConfigVersion.Store(time.Now().UnixMilli())
}

// WatchProviderConfigChanges bumps the provider config version whenever the store
// reports a change to records that end up in a provider's configuration. It runs until
// the store is closed, so it is started once in its own goroutine at hub startup.
//
// The version is deliberately global and coarse - an unnecessary re-fetch by a provider
// is cheap. Because it follows the store and not the HTTP handlers, a new endpoint that
// modifies configuration cannot forget to signal the change.
func WatchProviderConfigChanges(store *db.Store) {
	changes, unsubscribe := store.Subscribe(db.TopicDevices, db.TopicProviders, db.TopicSettings, db.TopicWorkspaces)
	defer unsubscribe()

	for {
		select {
		case <-changes:
			providerConfigVersion.Add(1)
		case <-store.Done():
			return
		}
	}
}

// providerOwnsDevice reports whether the device is registered to the provider.
// Ephemeral devices are covered as well - their store entry carries the provider
// that reported them.
func providerOwnsDevice(providerNickname, udid string) bool {
	hubDevice, ok := devices.HubDeviceStore.Get(udid)
	if !ok {
		return false
	}
	hubDevice.Mu.RLock()
	defer hubDevice.Mu.RUnlock()
	return hubDevice.Device.Provider == providerNickname
}

// providerMayWriteLogCollection reports whether a provider is allowed to write logs
// under the given collection name. A provider writes its own logs under its nickname
// and device logs under the device UDID. Names the hub does not know yet (a device in
// its first second, before the hub store picked it up) are accepted so no early setup
// logs are lost - only names that belong to someone else are refused.
func providerMayWriteLogCollection(providerNickname, collectionName string) bool {
	if collectionName == providerNickname {
		return true
	}

	if hubDevice, ok := devices.HubDeviceStore.Get(collectionName); ok {
		hubDevice.Mu.RLock()
		defer hubDevice.Mu.RUnlock()
		return hubDevice.Device.Provider == providerNickname
	}

	// Not a known device - refuse it if it is another provider's nickname
	otherProvider, err := db.GlobalStore.GetProvider(collectionName)
	if err == nil && otherProvider.Nickname != "" {
		return false
	}
	return true
}

// GetProviderBootstrap returns the configuration of the authenticated provider
// together with its devices and the stream settings that apply to them.
func GetProviderBootstrap(c *gin.Context) {
	nickname := auth.AuthenticatedProviderNickname(c)

	// Read the version before the data - if configuration changes while this handler
	// runs the provider ends up with an older version number and simply fetches again
	configVersion := providerConfigVersion.Load()

	provider, err := db.GlobalStore.GetProvider(nickname)
	if err != nil {
		api.InternalError(c, fmt.Sprintf("Failed to get provider data - %s", err))
		return
	}

	defaultWorkspace, err := db.GlobalStore.GetDefaultWorkspace()
	if err != nil {
		api.InternalError(c, fmt.Sprintf("Failed to get default workspace - %s", err))
		return
	}

	providerDevices, err := db.GlobalStore.GetProviderDevices(nickname)
	if err != nil {
		api.InternalError(c, fmt.Sprintf("Failed to get provider devices - %s", err))
		return
	}

	deviceStreamSettings := make(map[string]models.DeviceStreamSettings)
	for deviceIndex := range providerDevices {
		dbDevice := &providerDevices[deviceIndex]

		// The GetStream WebRTC integration was removed - fall back to GADS H264 WebRTC
		needsPersisting := false
		if dbDevice.StreamType == models.AndroidWebRTCGetStreamStreamTypeId {
			dbDevice.StreamType = models.AndroidWebRTCGadsH264StreamTypeId
			needsPersisting = true
		}
		// Devices without a workspace belong to the default one
		if dbDevice.WorkspaceID == "" {
			dbDevice.WorkspaceID = defaultWorkspace.ID
			needsPersisting = true
		}
		if needsPersisting {
			if err := db.GlobalStore.AddOrUpdateDevice(dbDevice); err != nil {
				api.InternalError(c, fmt.Sprintf("Failed to update device `%s` - %s", dbDevice.UDID, err))
				return
			}
		}

		// Only devices with their own settings get an entry - a lookup error means there are none
		settings, err := db.GlobalStore.GetDeviceStreamSettings(dbDevice.UDID)
		if err == nil {
			deviceStreamSettings[dbDevice.UDID] = settings
		}
	}

	globalStreamSettings, err := db.GlobalStore.GetGlobalStreamSettings()
	if err != nil {
		api.InternalError(c, fmt.Sprintf("Failed to get global stream settings - %s", err))
		return
	}

	// Providers build their WebRTC ICE servers from the TURN settings - they have no database to read them from
	turnConfig, err := db.GlobalStore.GetTURNConfig()
	if err != nil {
		api.InternalError(c, fmt.Sprintf("Failed to get TURN config - %s", err))
		return
	}

	api.OK(c, "Provider configuration", models.ProviderBootstrap{
		TURNConfig:           turnConfig,
		Provider:             provider,
		Devices:              providerDevices,
		DefaultWorkspaceID:   defaultWorkspace.ID,
		GlobalStreamSettings: globalStreamSettings,
		DeviceStreamSettings: deviceStreamSettings,
		ConfigVersion:        configVersion,
	})
}

// ProviderUpdateDeviceScreenSize stores the screen dimensions a provider detected on a device.
func ProviderUpdateDeviceScreenSize(c *gin.Context) {
	nickname := auth.AuthenticatedProviderNickname(c)
	udid := c.Param("udid")

	var screenSize models.ProviderScreenSizeUpdate
	if err := c.ShouldBindJSON(&screenSize); err != nil {
		api.BadRequest(c, "Invalid payload")
		return
	}

	if !providerOwnsDevice(nickname, udid) {
		api.Forbidden(c, fmt.Sprintf("Device `%s` is not registered to this provider", udid))
		return
	}

	screenFacts := models.ProviderDeviceFacts{ScreenWidth: screenSize.ScreenWidth, ScreenHeight: screenSize.ScreenHeight}
	if err := db.GlobalStore.UpdateDeviceFacts(udid, screenFacts); err != nil {
		api.InternalError(c, fmt.Sprintf("Failed to update device screen size - %s", err))
		return
	}
	api.OKMessage(c, "Device screen size updated")
}

// ProviderUpdateDeviceFacts stores the properties a provider read from a device it
// hosts - OS version and screen dimensions.
func ProviderUpdateDeviceFacts(c *gin.Context) {
	nickname := auth.AuthenticatedProviderNickname(c)
	udid := c.Param("udid")

	var facts models.ProviderDeviceFacts
	if err := c.ShouldBindJSON(&facts); err != nil {
		api.BadRequest(c, "Invalid payload")
		return
	}

	if !providerOwnsDevice(nickname, udid) {
		api.Forbidden(c, fmt.Sprintf("Device `%s` is not registered to this provider", udid))
		return
	}

	if err := db.GlobalStore.UpdateDeviceFacts(udid, facts); err != nil {
		api.InternalError(c, fmt.Sprintf("Failed to update device facts - %s", err))
		return
	}
	api.OKMessage(c, "Device facts updated")
}

// maxDiscoveredDevicesPerUpdate bounds how many devices a single provider update can
// register. Far above what one host has connected, it only keeps a misbehaving
// provider from flooding the device table.
const maxDiscoveredDevicesPerUpdate = 100

// discoveredDeviceUsage is the usage a device is registered with. It is not
// provisioned until an admin configured and enabled it.
const discoveredDeviceUsage = "disabled"

// registerDiscoveredDevices makes the provider that reported the devices their host.
// A device the hub does not know is registered disabled with default configuration.
// A device registered to another provider (or to none) moves to the reporting one -
// it was plugged into that provider's host. Both end up in the reporting provider's
// configuration, which it fetches again because the store change bumps the config version.
//
// Failures are logged and skipped - the provider reports the device again a second later.
func registerDiscoveredDevices(store *db.Store, providerNickname string, discoveredDevices []models.DiscoveredDevice) {
	if len(discoveredDevices) > maxDiscoveredDevicesPerUpdate {
		slog.Warn(fmt.Sprintf("Provider `%s` reported %d discovered devices, only the first %d are handled", providerNickname, len(discoveredDevices), maxDiscoveredDevicesPerUpdate))
		discoveredDevices = discoveredDevices[:maxDiscoveredDevicesPerUpdate]
	}

	defaultWorkspace, err := store.GetDefaultWorkspace()
	if err != nil {
		slog.Warn(fmt.Sprintf("Could not register devices discovered by provider `%s`, failed to get the default workspace - %s", providerNickname, err))
		return
	}

	for discoveredIndex := range discoveredDevices {
		discoveredDevice := &discoveredDevices[discoveredIndex]
		if err := models.ValidateDiscoveredDevice(discoveredDevice); err != nil {
			slog.Warn(fmt.Sprintf("Ignoring device discovered by provider `%s` - %s", providerNickname, err))
			continue
		}

		deviceName := discoveredDevice.Name
		if deviceName == "" {
			deviceName = discoveredDevice.UDID
		}
		registered, err := store.RegisterDeviceIfAbsent(&models.DBDevice{
			UDID:        discoveredDevice.UDID,
			OS:          discoveredDevice.OS,
			Name:        deviceName,
			OSVersion:   discoveredDevice.OSVersion,
			Provider:    providerNickname,
			Usage:       discoveredDeviceUsage,
			DeviceType:  "real",
			StreamType:  models.MJPEGStreamTypeId,
			WorkspaceID: defaultWorkspace.ID,
		})
		if err != nil {
			slog.Warn(fmt.Sprintf("Failed to register device `%s` discovered by provider `%s` - %s", discoveredDevice.UDID, providerNickname, err))
			continue
		}
		if registered {
			slog.Info(fmt.Sprintf("Registered device `%s` discovered by provider `%s`", discoveredDevice.UDID, providerNickname))
			continue
		}

		// Already registered - make the reporting provider its host if it is not
		registeredDevice, err := store.GetDevice(discoveredDevice.UDID)
		if err != nil {
			slog.Warn(fmt.Sprintf("Failed to get device `%s` discovered by provider `%s` - %s", discoveredDevice.UDID, providerNickname, err))
			continue
		}
		if registeredDevice.Provider == providerNickname {
			// The provider has not fetched the configuration that includes the device yet
			continue
		}
		if !models.IsUSBDeviceOS(registeredDevice.OS) {
			// The UDID belongs to a network device an admin assigned to a provider
			continue
		}
		if err := store.SetDeviceProvider(discoveredDevice.UDID, providerNickname); err != nil {
			slog.Warn(fmt.Sprintf("Failed to move device `%s` to provider `%s` - %s", discoveredDevice.UDID, providerNickname, err))
			continue
		}
		slog.Info(fmt.Sprintf("Device `%s` moved from provider `%s` to provider `%s`", discoveredDevice.UDID, registeredDevice.Provider, providerNickname))
		releaseDeviceForNewProvider(discoveredDevice.UDID, providerNickname)
	}
}

// releaseDeviceForNewProvider drops everything the hub tracks about a device on its
// previous host - a control lock or automation session there cannot continue on the
// new one. The device shows as disconnected until the new host reports its state.
func releaseDeviceForNewProvider(udid, providerNickname string) {
	hubDevice, ok := devices.HubDeviceStore.Get(udid)
	if !ok {
		return
	}
	hubDevice.Mu.Lock()
	defer hubDevice.Mu.Unlock()

	// Pointing the store entry at the new host right away keeps the previous host
	// from reporting on the device until the store reloads the registered devices
	hubDevice.Device.Provider = providerNickname
	hubDevice.Connected = false
	hubDevice.ProviderState = "init"
	hubDevice.ReleaseFromAutomation()
	hubDevice.ReleaseLock()
	hubDevice.IsAvailableForAutomation = false
}

// ProviderUpdateDeviceStreamSettings stores the stream settings a provider applied on a device.
func ProviderUpdateDeviceStreamSettings(c *gin.Context) {
	nickname := auth.AuthenticatedProviderNickname(c)
	udid := c.Param("udid")

	var settings models.DeviceStreamSettings
	if err := c.ShouldBindJSON(&settings); err != nil {
		api.BadRequest(c, "Invalid payload")
		return
	}
	// The path is authoritative for which device the settings belong to
	settings.UDID = udid

	if !providerOwnsDevice(nickname, udid) {
		api.Forbidden(c, fmt.Sprintf("Device `%s` is not registered to this provider", udid))
		return
	}

	if err := db.GlobalStore.UpdateDeviceStreamSettings(udid, settings); err != nil {
		api.InternalError(c, fmt.Sprintf("Failed to update device stream settings - %s", err))
		return
	}
	api.OKMessage(c, "Device stream settings updated")
}

// ProviderAddLogs stores a batch of provider and Appium logs sent by a provider.
func ProviderAddLogs(c *gin.Context) {
	nickname := auth.AuthenticatedProviderNickname(c)

	var logBatch models.ProviderLogBatch
	if err := c.ShouldBindJSON(&logBatch); err != nil {
		api.BadRequest(c, "Invalid payload")
		return
	}

	for collectionName, providerLogs := range logBatch.ProviderLogs {
		if !providerMayWriteLogCollection(nickname, collectionName) {
			continue
		}
		// The log origin is the authenticated provider, whatever the payload claims
		for logIndex := range providerLogs {
			providerLogs[logIndex].Host = nickname
		}
		if err := db.GlobalStore.AddProviderLogs(collectionName, providerLogs); err != nil {
			api.InternalError(c, fmt.Sprintf("Failed to store provider logs - %s", err))
			return
		}
	}

	for udid, appiumLogs := range logBatch.AppiumLogs {
		if !providerMayWriteLogCollection(nickname, udid) || udid == nickname {
			continue
		}
		if err := db.GlobalStore.AddAppiumLogs(udid, appiumLogs); err != nil {
			api.InternalError(c, fmt.Sprintf("Failed to store Appium logs - %s", err))
			return
		}
	}

	api.OKMessage(c, "Logs stored")
}

// ProviderDownloadFileByID streams a stored file identified by its id to a provider.
func ProviderDownloadFileByID(c *gin.Context) {
	fileID := c.Param("id")

	fileReader, fileSize, err := db.GlobalStore.OpenFileByID(fileID)
	if err != nil {
		api.NotFound(c, fmt.Sprintf("File with id `%s` could not be opened - %s", fileID, err))
		return
	}
	streamFileToProvider(c, fileReader, fileSize)
}

// ProviderDownloadFileByName streams the most recent stored file with the given name to a provider.
func ProviderDownloadFileByName(c *gin.Context) {
	fileName := c.Param("name")

	fileReader, fileSize, err := db.GlobalStore.OpenFileByName(fileName)
	if err != nil {
		api.NotFound(c, fmt.Sprintf("File `%s` could not be opened - %s", fileName, err))
		return
	}
	streamFileToProvider(c, fileReader, fileSize)
}

// streamFileToProvider copies a stored file to the response without buffering it in
// memory - app files can be hundreds of megabytes.
func streamFileToProvider(c *gin.Context, fileReader io.ReadCloser, fileSize int64) {
	defer fileReader.Close()
	c.DataFromReader(http.StatusOK, fileSize, "application/octet-stream", fileReader, nil)
}

// RegenerateProviderSecret godoc
// @Summary      Generate a new provider secret
// @Description  Generate a new secret for a provider, replacing any previous one. The secret is returned only in this response.
// @Tags         Hub - Admin - Providers
// @Produce      json
// @Param        nickname  path      string  true  "Provider nickname"
// @Success      200       {object}  models.ProviderSecretResponse
// @Failure      404       {object}  models.ErrorResponse
// @Failure      500       {object}  models.ErrorResponse
// @Security     BearerAuth
// @Router       /admin/providers/{nickname}/secret [post]
func RegenerateProviderSecret(c *gin.Context) {
	nickname := c.Param("nickname")

	provider, err := db.GlobalStore.GetProvider(nickname)
	if err != nil || provider.Nickname == "" {
		api.NotFound(c, fmt.Sprintf("Provider with nickname `%s` does not exist", nickname))
		return
	}

	secret, secretHash, err := auth.GenerateProviderSecret()
	if err != nil {
		api.InternalError(c, err.Error())
		return
	}

	if err := db.GlobalStore.SetProviderSecretHash(nickname, secretHash); err != nil {
		api.InternalError(c, fmt.Sprintf("Failed to store the provider secret - %s", err))
		return
	}

	api.OK(c, "Provider secret generated, store it now - it cannot be shown again", models.ProviderSecretResponse{
		Nickname: nickname,
		Secret:   secret,
	})
}
