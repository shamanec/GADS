/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package db

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"GADS/common/models"
	"GADS/hub/auth/clientcredentials"
)

// newTestStore returns a store in a temporary folder that is closed when the test ends.
func newTestStore(t *testing.T) *Store {
	t.Helper()

	store, err := Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { store.Close() })
	return store
}

func TestStoreReopenKeepsData(t *testing.T) {
	dataDir := t.TempDir()
	assert.False(t, Exists(dataDir), "an empty folder holds no store")

	store, err := Open(dataDir)
	require.NoError(t, err)
	require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "device-1", Name: "Pixel"}))
	require.NoError(t, store.Close())

	assert.True(t, Exists(dataDir))

	// Opening again must not run the schema scripts a second time
	reopened, err := Open(dataDir)
	require.NoError(t, err)
	defer reopened.Close()

	devices, err := reopened.GetDevices()
	require.NoError(t, err)
	require.Len(t, devices, 1)
	assert.Equal(t, "Pixel", devices[0].Name)
}

func TestDevices(t *testing.T) {
	store := newTestStore(t)

	devices, err := store.GetDevices()
	require.NoError(t, err)
	assert.Empty(t, devices)

	require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{
		UDID: "device-1", Name: "Pixel", OS: "android", Provider: "provider-1", WorkspaceID: "workspace-1",
		// Runtime state that must never reach the database
		AudioPort: "4321",
	}))
	require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "device-2", Name: "iPhone", OS: "ios", Provider: "provider-2"}))

	t.Run("upsert replaces the stored device", func(t *testing.T) {
		require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{
			UDID: "device-1", Name: "Pixel 8", OS: "android", Provider: "provider-1", WorkspaceID: "workspace-1",
		}))

		devices, err := store.GetDevices()
		require.NoError(t, err)
		require.Len(t, devices, 2)
		assert.Equal(t, "Pixel 8", devices[0].Name)
		assert.Empty(t, devices[0].AudioPort, "runtime fields are not persisted")
	})

	t.Run("devices are listed per provider", func(t *testing.T) {
		providerDevices, err := store.GetProviderDevices("provider-2")
		require.NoError(t, err)
		require.Len(t, providerDevices, 1)
		assert.Equal(t, "device-2", providerDevices[0].UDID)
	})

	t.Run("facts update leaves the rest of the device alone", func(t *testing.T) {
		require.NoError(t, store.UpdateDeviceFacts("device-1", models.ProviderDeviceFacts{OSVersion: "14", ScreenWidth: "1080", ScreenHeight: "2400"}))
		require.NoError(t, store.UpdateDeviceFacts("unknown-device", models.ProviderDeviceFacts{ScreenWidth: "1"}), "an unknown device is not an error")

		// Unknown (empty) facts keep what is stored
		require.NoError(t, store.UpdateDeviceFacts("device-1", models.ProviderDeviceFacts{OSVersion: "15"}))

		providerDevices, err := store.GetProviderDevices("provider-1")
		require.NoError(t, err)
		require.Len(t, providerDevices, 1)
		assert.Equal(t, "15", providerDevices[0].OSVersion)
		assert.Equal(t, "1080", providerDevices[0].ScreenWidth)
		assert.Equal(t, "2400", providerDevices[0].ScreenHeight)
		assert.Equal(t, "Pixel 8", providerDevices[0].Name)
	})

	t.Run("facts update publishes only real changes", func(t *testing.T) {
		deviceChanges, unsubscribe := store.Subscribe(TopicDevices)
		defer unsubscribe()

		require.NoError(t, store.UpdateDeviceFacts("device-1", models.ProviderDeviceFacts{OSVersion: "15", ScreenWidth: "1080"}))
		select {
		case <-deviceChanges:
			t.Fatal("reporting the stored facts again must not publish a change")
		case <-time.After(50 * time.Millisecond):
		}

		require.NoError(t, store.UpdateDeviceFacts("device-1", models.ProviderDeviceFacts{OSVersion: "16"}))
		select {
		case <-deviceChanges:
		case <-time.After(2 * time.Second):
			t.Fatal("a changed fact must publish a change")
		}
	})

	t.Run("registering never overwrites a registered device", func(t *testing.T) {
		registered, err := store.RegisterDeviceIfAbsent(&models.DBDevice{UDID: "device-1", Name: "Discovered again", Provider: "provider-2", Usage: "disabled"})
		require.NoError(t, err)
		assert.False(t, registered)

		storedDevice, err := store.GetDevice("device-1")
		require.NoError(t, err)
		assert.Equal(t, "Pixel 8", storedDevice.Name)
		assert.Equal(t, "provider-1", storedDevice.Provider)

		registered, err = store.RegisterDeviceIfAbsent(&models.DBDevice{UDID: "device-3", OS: "android", Provider: "provider-1", Usage: "disabled"})
		require.NoError(t, err)
		assert.True(t, registered)

		storedDevice, err = store.GetDevice("device-3")
		require.NoError(t, err)
		assert.Equal(t, "disabled", storedDevice.Usage)

		_, err = store.GetDevice("unknown-device")
		assert.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("changing the provider moves only that", func(t *testing.T) {
		require.NoError(t, store.SetDeviceProvider("device-3", "provider-2"))
		assert.ErrorIs(t, store.SetDeviceProvider("unknown-device", "provider-2"), ErrNotFound)

		// The provider column and the record must agree - listings filter by the column
		providerDevices, err := store.GetProviderDevices("provider-2")
		require.NoError(t, err)
		require.Len(t, providerDevices, 2)
		assert.Equal(t, "device-3", providerDevices[1].UDID)
		assert.Equal(t, "provider-2", providerDevices[1].Provider)
		assert.Equal(t, "disabled", providerDevices[1].Usage)

		require.NoError(t, store.DeleteDevice("device-3"))
	})

	t.Run("deleted provider releases its USB devices only", func(t *testing.T) {
		require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "10.0.0.5:5555", OS: "androidtv", Provider: "provider-1"}))

		require.NoError(t, store.ClearProviderFromUSBDevices("provider-1"))

		usbDevice, err := store.GetDevice("device-1")
		require.NoError(t, err)
		assert.Empty(t, usbDevice.Provider)

		networkDevice, err := store.GetDevice("10.0.0.5:5555")
		require.NoError(t, err)
		assert.Equal(t, "provider-1", networkDevice.Provider, "a network device keeps the provider an admin chose")

		require.NoError(t, store.DeleteDevice("10.0.0.5:5555"))
	})

	t.Run("delete", func(t *testing.T) {
		require.NoError(t, store.DeleteDevice("device-2"))
		devices, err := store.GetDevices()
		require.NoError(t, err)
		assert.Len(t, devices, 1)
	})
}

func TestDeviceStreamSettings(t *testing.T) {
	store := newTestStore(t)

	_, err := store.GetDeviceStreamSettings("device-1")
	assert.ErrorIs(t, err, ErrNotFound)

	require.NoError(t, store.UpdateDeviceStreamSettings("device-1", models.DeviceStreamSettings{UDID: "device-1", StreamTargetFPS: 30}))
	require.NoError(t, store.UpdateDeviceStreamSettings("device-1", models.DeviceStreamSettings{UDID: "device-1", StreamTargetFPS: 20, StreamJpegQuality: 80}))

	settings, err := store.GetDeviceStreamSettings("device-1")
	require.NoError(t, err)
	assert.Equal(t, 20, settings.StreamTargetFPS)
	assert.Equal(t, 80, settings.StreamJpegQuality)
}

func TestEnsureDevicesHaveStreamType(t *testing.T) {
	store := newTestStore(t)

	require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "android-mjpeg", OS: "android"}))
	require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "android-webrtc", OS: "android", UseWebRTCVideo: true}))
	require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "ios", OS: "ios"}))
	require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "getstream", OS: "android", StreamType: models.AndroidWebRTCGetStreamStreamTypeId}))
	require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "current", OS: "ios", StreamType: models.MJPEGStreamType.ID}))

	require.NoError(t, store.EnsureDevicesHaveStreamType())

	devices, err := store.GetDevices()
	require.NoError(t, err)
	streamTypes := map[string]models.StreamingType{}
	for _, device := range devices {
		streamTypes[device.UDID] = device.StreamType
	}
	assert.Equal(t, models.MJPEGStreamType.ID, streamTypes["android-mjpeg"])
	assert.Equal(t, models.AndroidWebRTCGadsH264StreamType.ID, streamTypes["android-webrtc"])
	assert.Equal(t, models.MJPEGStreamType.ID, streamTypes["ios"])
	assert.Equal(t, models.AndroidWebRTCGadsH264StreamType.ID, streamTypes["getstream"])
	assert.Equal(t, models.MJPEGStreamType.ID, streamTypes["current"])
}

func TestProviders(t *testing.T) {
	store := newTestStore(t)

	_, err := store.GetProvider("provider-1")
	assert.ErrorIs(t, err, ErrNotFound)

	require.NoError(t, store.AddOrUpdateProvider(models.Provider{
		Nickname: "provider-1", ProvideAndroid: true, SetupAppiumServers: true,
		// Runtime state that must never reach the database
		Connected: true, HubAddress: "http://hub",
	}))

	provider, err := store.GetProvider("provider-1")
	require.NoError(t, err)
	assert.True(t, provider.ProvideAndroid)
	assert.False(t, provider.Connected, "runtime fields are not persisted")
	assert.Empty(t, provider.HubAddress, "runtime fields are not persisted")
	assert.Empty(t, provider.SecretHash)

	t.Run("the secret hash survives a configuration update", func(t *testing.T) {
		require.NoError(t, store.SetProviderSecretHash("provider-1", "secret-hash"))
		// The admin form sends a provider without a hash
		require.NoError(t, store.AddOrUpdateProvider(models.Provider{Nickname: "provider-1", ProvideIOS: true}))

		provider, err := store.GetProvider("provider-1")
		require.NoError(t, err)
		assert.Equal(t, "secret-hash", provider.SecretHash)
		assert.True(t, provider.ProvideIOS)
		assert.False(t, provider.ProvideAndroid)

		allProviders, err := store.GetAllProviders()
		require.NoError(t, err)
		require.Len(t, allProviders, 1)
		assert.Equal(t, "secret-hash", allProviders[0].SecretHash)
	})

	t.Run("the timestamp update leaves the configuration alone", func(t *testing.T) {
		require.NoError(t, store.UpdateProviderTimestamp("provider-1"))
		require.NoError(t, store.UpdateProviderTimestamp("unknown-provider"), "an unknown provider is not an error")

		provider, err := store.GetProvider("provider-1")
		require.NoError(t, err)
		assert.InDelta(t, time.Now().UnixMilli(), provider.LastUpdatedTimestamp, 5000)
		assert.True(t, provider.ProvideIOS)
		assert.Equal(t, "secret-hash", provider.SecretHash)
	})

	t.Run("delete", func(t *testing.T) {
		require.NoError(t, store.DeleteProvider("provider-1"))
		_, err := store.GetProvider("provider-1")
		assert.ErrorIs(t, err, ErrNotFound)
	})
}

func TestUsers(t *testing.T) {
	store := newTestStore(t)

	_, err := store.GetUser("admin")
	assert.ErrorIs(t, err, ErrNotFound)

	require.NoError(t, store.AddAdminUserIfMissing())
	admin, err := store.GetUser("admin")
	require.NoError(t, err)
	assert.Equal(t, "admin", admin.Role)
	assert.Equal(t, "password", admin.Password)
	assert.NotEmpty(t, admin.ID)

	t.Run("the admin user is not recreated", func(t *testing.T) {
		require.NoError(t, store.UpdateUserPassword("admin", "changed"))
		require.NoError(t, store.AddAdminUserIfMissing())

		admin, err := store.GetUser("admin")
		require.NoError(t, err)
		assert.Equal(t, "changed", admin.Password)
	})

	t.Run("an update without a password keeps the password and the id", func(t *testing.T) {
		require.NoError(t, store.AddOrUpdateUser(models.User{Username: "john", Password: "secret", Role: "user"}))
		created, err := store.GetUser("john")
		require.NoError(t, err)

		require.NoError(t, store.AddOrUpdateUser(models.User{Username: "john", Role: "admin", WorkspaceIDs: []string{"workspace-1"}}))
		updated, err := store.GetUser("john")
		require.NoError(t, err)
		assert.Equal(t, "secret", updated.Password)
		assert.Equal(t, "admin", updated.Role)
		assert.Equal(t, created.ID, updated.ID)
		assert.Equal(t, []string{"workspace-1"}, updated.WorkspaceIDs)
	})

	t.Run("workspaces update leaves role and password alone", func(t *testing.T) {
		require.NoError(t, store.UpdateUserWorkspaces("john", []string{"workspace-2", "workspace-3"}))
		user, err := store.GetUser("john")
		require.NoError(t, err)
		assert.Equal(t, []string{"workspace-2", "workspace-3"}, user.WorkspaceIDs)
		assert.Equal(t, "secret", user.Password)
		assert.Equal(t, "admin", user.Role)
	})

	t.Run("list and delete", func(t *testing.T) {
		users, err := store.GetUsers()
		require.NoError(t, err)
		assert.Len(t, users, 2)

		require.NoError(t, store.DeleteUser("john"))
		users, err = store.GetUsers()
		require.NoError(t, err)
		assert.Len(t, users, 1)
	})
}

func TestWorkspaces(t *testing.T) {
	store := newTestStore(t)

	_, err := store.GetDefaultWorkspace()
	assert.ErrorIs(t, err, ErrNotFound)

	defaultWorkspace := models.Workspace{Name: "Default Workspace", Description: "The default one", IsDefault: true, Tenant: "tenant-a"}
	require.NoError(t, store.AddWorkspace(&defaultWorkspace))
	require.Len(t, defaultWorkspace.ID, 24, "a new workspace gets a generated id")

	teamWorkspace := models.Workspace{Name: "QA Team", Description: "100% manual testing", Tenant: "tenant-a"}
	require.NoError(t, store.AddWorkspace(&teamWorkspace))
	otherTenantWorkspace := models.Workspace{Name: "Other", Description: "Another tenant", Tenant: "tenant-b"}
	require.NoError(t, store.AddWorkspace(&otherTenantWorkspace))

	t.Run("lookups", func(t *testing.T) {
		found, err := store.GetDefaultWorkspace()
		require.NoError(t, err)
		assert.Equal(t, defaultWorkspace, found)

		found, err = store.GetWorkspaceByID(teamWorkspace.ID)
		require.NoError(t, err)
		assert.Equal(t, teamWorkspace, found)

		found, err = store.GetWorkspaceByName("Other")
		require.NoError(t, err)
		assert.Equal(t, otherTenantWorkspace.ID, found.ID)

		_, err = store.GetWorkspaceByID("missing")
		assert.ErrorIs(t, err, ErrNotFound)

		all, err := store.GetWorkspaces()
		require.NoError(t, err)
		require.Len(t, all, 3)
		assert.Equal(t, "Default Workspace", all[0].Name, "workspaces are listed in creation order")
	})

	t.Run("update changes name, description and tenant only", func(t *testing.T) {
		teamWorkspace.Name = "QA"
		teamWorkspace.IsDefault = true
		require.NoError(t, store.UpdateWorkspace(&teamWorkspace))

		found, err := store.GetWorkspaceByID(teamWorkspace.ID)
		require.NoError(t, err)
		assert.Equal(t, "QA", found.Name)
		assert.False(t, found.IsDefault, "the default flag cannot be changed by an update")
		teamWorkspace.IsDefault = false
	})

	t.Run("paginated search", func(t *testing.T) {
		page, total := store.GetWorkspacesPaginated(1, 2, "")
		assert.Equal(t, int64(3), total)
		assert.Len(t, page, 2)

		page, total = store.GetWorkspacesPaginated(2, 2, "")
		assert.Equal(t, int64(3), total)
		assert.Len(t, page, 1)

		// Case-insensitive, matches name, description or tenant
		page, total = store.GetWorkspacesPaginated(1, 10, "MANUAL")
		assert.Equal(t, int64(1), total)
		require.Len(t, page, 1)
		assert.Equal(t, teamWorkspace.ID, page[0].ID)

		// LIKE wildcards in the search text are matched literally
		_, total = store.GetWorkspacesPaginated(1, 10, "100%")
		assert.Equal(t, int64(1), total)
		_, total = store.GetWorkspacesPaginated(1, 10, "%")
		assert.Equal(t, int64(1), total, "a percent sign must not match every workspace")
	})

	t.Run("device counts", func(t *testing.T) {
		require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "device-1", WorkspaceID: teamWorkspace.ID}))
		require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "device-2", WorkspaceID: teamWorkspace.ID}))

		withCounts, total, err := store.GetWorkspacesWithDeviceCount(1, 10, "", "tenant-a")
		require.NoError(t, err)
		assert.Equal(t, int64(2), total)
		require.Len(t, withCounts, 2)
		assert.Equal(t, 0, withCounts[0].DeviceCount)
		assert.Equal(t, 2, withCounts[1].DeviceCount)

		_, _, err = store.GetWorkspacesWithDeviceCount(0, 10, "", "")
		assert.ErrorIs(t, err, ErrInvalidPagination)

		assert.True(t, store.WorkspaceHasDevices(teamWorkspace.ID))
		assert.False(t, store.WorkspaceHasDevices(defaultWorkspace.ID))
	})

	t.Run("user assignments", func(t *testing.T) {
		require.NoError(t, store.AddOrUpdateUser(models.User{
			Username: "john", Password: "secret", Role: "user",
			WorkspaceIDs: []string{teamWorkspace.ID, otherTenantWorkspace.ID},
		}))

		assert.True(t, store.WorkspaceHasUsers(teamWorkspace.ID))
		assert.False(t, store.WorkspaceHasUsers(defaultWorkspace.ID))

		userWorkspaces := store.GetUserWorkspaces("john")
		require.Len(t, userWorkspaces, 2)
		assert.Equal(t, teamWorkspace.ID, userWorkspaces[0].ID)
		assert.Empty(t, store.GetUserWorkspaces("unknown-user"))
	})

	t.Run("delete", func(t *testing.T) {
		require.NoError(t, store.DeleteWorkspace(otherTenantWorkspace.ID))
		all, err := store.GetWorkspaces()
		require.NoError(t, err)
		assert.Len(t, all, 2)
	})
}

func TestGlobalSettings(t *testing.T) {
	store := newTestStore(t)

	t.Run("stream settings start with defaults", func(t *testing.T) {
		settings, err := store.GetGlobalStreamSettings()
		require.NoError(t, err)
		assert.Equal(t, models.StreamSettings{TargetFPS: 15, JpegQuality: 75, ScalingFactorAndroid: 50, ScalingFactoriOS: 50}, settings)

		require.NoError(t, store.UpdateGlobalStreamSettings(models.StreamSettings{TargetFPS: 30, JpegQuality: 90, ScalingFactorAndroid: 25, ScalingFactoriOS: 100}))
		settings, err = store.GetGlobalStreamSettings()
		require.NoError(t, err)
		assert.Equal(t, 30, settings.TargetFPS)
		assert.Equal(t, 100, settings.ScalingFactoriOS)
	})

	t.Run("TURN config starts disabled", func(t *testing.T) {
		turnConfig, err := store.GetTURNConfig()
		require.NoError(t, err)
		assert.False(t, turnConfig.Enabled)
		assert.Equal(t, 3478, turnConfig.Port)

		require.NoError(t, store.UpdateTURNConfig(models.TURNConfig{Server: "turn.example.com", Port: 3478, SharedSecret: "shared", TTL: 600, Enabled: true}))
		turnConfig, err = store.GetTURNConfig()
		require.NoError(t, err)
		assert.True(t, turnConfig.Enabled)
		assert.Equal(t, "shared", turnConfig.SharedSecret)
	})

	t.Run("MinIO config starts disabled", func(t *testing.T) {
		minioConfig, err := store.GetMinioConfig()
		require.NoError(t, err)
		assert.False(t, minioConfig.Enabled)
		assert.Equal(t, "localhost:9000", minioConfig.Endpoint)

		require.NoError(t, store.UpdateMinioConfig(models.MinioConfig{Endpoint: "minio:9000", Enabled: true}))
		minioConfig, err = store.GetMinioConfig()
		require.NoError(t, err)
		assert.True(t, minioConfig.Enabled)
	})

	t.Run("the default tenant is generated once", func(t *testing.T) {
		tenant, err := store.GetOrCreateDefaultTenant()
		require.NoError(t, err)
		assert.NotEmpty(t, tenant)

		sameTenant, err := store.GetOrCreateDefaultTenant()
		require.NoError(t, err)
		assert.Equal(t, tenant, sameTenant)

		require.NoError(t, store.SetDefaultTenant("imported-tenant"))
		importedTenant, err := store.GetOrCreateDefaultTenant()
		require.NoError(t, err)
		assert.Equal(t, "imported-tenant", importedTenant)
	})
}

func TestFiles(t *testing.T) {
	store := newTestStore(t)

	readFile := func(t *testing.T, fileID string) []byte {
		t.Helper()
		content, size, err := store.OpenFileByID(fileID)
		require.NoError(t, err)
		defer content.Close()
		contentBytes, err := io.ReadAll(content)
		require.NoError(t, err)
		assert.Equal(t, int64(len(contentBytes)), size)
		return contentBytes
	}

	appMetadata := models.DBFileMetadata{Type: "app", Description: "Build 1", UploadedBy: "admin", OriginalName: "app.apk", Tenant: "tenant-a"}
	appID, err := store.UploadFile(strings.NewReader("apk bytes"), "generated-name", appMetadata, false)
	require.NoError(t, err)

	t.Run("upload stores content and metadata", func(t *testing.T) {
		assert.Equal(t, []byte("apk bytes"), readFile(t, appID))

		file, err := store.GetFileByID(appID)
		require.NoError(t, err)
		assert.Equal(t, "generated-name", file.FileName)
		assert.Equal(t, appMetadata, file.Metadata)
		assert.WithinDuration(t, time.Now(), file.UploadDate, 5*time.Second)

		_, err = store.GetFileByID("missing")
		assert.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("an existing name is rejected without force", func(t *testing.T) {
		_, err := store.UploadFile(strings.NewReader("other"), "generated-name", appMetadata, false)
		require.Error(t, err)
		assert.Equal(t, []byte("apk bytes"), readFile(t, appID), "the rejected upload must not change the stored file")
	})

	t.Run("force replaces every file with the same name", func(t *testing.T) {
		firstID, err := store.UploadFile(strings.NewReader("first profile"), "supervision.p12", models.DBFileMetadata{Type: "supervision"}, true)
		require.NoError(t, err)
		secondID, err := store.UploadFile(strings.NewReader("second profile"), "supervision.p12", models.DBFileMetadata{Type: "supervision"}, true)
		require.NoError(t, err)
		assert.NotEqual(t, firstID, secondID)

		supervisionFiles, err := store.GetFilesByType("supervision")
		require.NoError(t, err)
		require.Len(t, supervisionFiles, 1)
		assert.Equal(t, secondID, supervisionFiles[0].ID)

		_, _, err = store.OpenFileByID(firstID)
		assert.Error(t, err, "the replaced file is gone")
		_, statErr := os.Stat(filepath.Join(store.filesDir, firstID))
		assert.True(t, os.IsNotExist(statErr), "the content of the replaced file is removed from disk")

		content, _, err := store.OpenFileByName("supervision.p12")
		require.NoError(t, err)
		defer content.Close()
		contentBytes, err := io.ReadAll(content)
		require.NoError(t, err)
		assert.Equal(t, "second profile", string(contentBytes))
	})

	t.Run("listing by type", func(t *testing.T) {
		allFiles, err := store.GetFiles()
		require.NoError(t, err)
		assert.Len(t, allFiles, 2)

		appFiles, err := store.GetFilesByType("app")
		require.NoError(t, err)
		require.Len(t, appFiles, 1)
		assert.Equal(t, appID, appFiles[0].ID)
	})

	t.Run("large content is stored intact", func(t *testing.T) {
		largeContent := bytes.Repeat([]byte("0123456789abcdef"), 512*1024) // 8 MiB
		largeID, err := store.UploadFile(bytes.NewReader(largeContent), "large", models.DBFileMetadata{Type: "app"}, false)
		require.NoError(t, err)
		assert.True(t, bytes.Equal(largeContent, readFile(t, largeID)))
	})

	t.Run("import keeps the id and upload date", func(t *testing.T) {
		uploadDate := time.Date(2024, 3, 1, 10, 0, 0, 0, time.UTC)
		imported := models.DBFile{ID: "65e1a2b3c4d5e6f708192a3b", FileName: "imported.ipa", UploadDate: uploadDate, Metadata: models.DBFileMetadata{Type: "wda"}}
		require.NoError(t, store.ImportFile(imported, strings.NewReader("ipa bytes")))

		file, err := store.GetFileByID(imported.ID)
		require.NoError(t, err)
		assert.True(t, uploadDate.Equal(file.UploadDate))
		assert.Equal(t, []byte("ipa bytes"), readFile(t, imported.ID))
	})

	t.Run("an id that could escape the files folder is rejected", func(t *testing.T) {
		_, _, err := store.OpenFileByID("../gads.db")
		assert.Error(t, err)
		err = store.ImportFile(models.DBFile{ID: "../escape", FileName: "escape"}, strings.NewReader("x"))
		assert.Error(t, err)
	})

	t.Run("delete removes record and content", func(t *testing.T) {
		require.NoError(t, store.DeleteFileByID(appID))
		_, err := store.GetFileByID(appID)
		assert.ErrorIs(t, err, ErrNotFound)
		_, statErr := os.Stat(filepath.Join(store.filesDir, appID))
		assert.True(t, os.IsNotExist(statErr))

		assert.ErrorIs(t, store.DeleteFileByID(appID), ErrNotFound, "deleting a missing file reports it")
	})

	t.Run("no temporary files are left behind", func(t *testing.T) {
		entries, err := os.ReadDir(store.filesDir)
		require.NoError(t, err)
		for _, entry := range entries {
			assert.False(t, strings.HasSuffix(entry.Name(), ".tmp"), "leftover temporary file %s", entry.Name())
		}
	})
}

func TestCustomActionsAndFavorites(t *testing.T) {
	store := newTestStore(t)

	action := models.CustomAction{
		Name: "Swipe up", ActionType: "swipe", Tenant: "tenant-a", CreatedBy: "admin",
		Parameters: map[string]any{"x": 100.0, "y": 500.0, "endX": 100.0, "endY": 50.0},
	}
	require.NoError(t, store.CreateCustomAction(&action))
	require.NotEmpty(t, action.ID)
	assert.False(t, action.CreatedAt.IsZero())

	t.Run("actions are isolated per tenant", func(t *testing.T) {
		found, err := store.GetCustomAction(action.ID, "tenant-a")
		require.NoError(t, err)
		assert.Equal(t, "Swipe up", found.Name)
		assert.Equal(t, 500.0, found.Parameters["y"])

		_, err = store.GetCustomAction(action.ID, "tenant-b")
		assert.ErrorIs(t, err, ErrNotFound)

		otherTenantActions, err := store.GetCustomActions("tenant-b")
		require.NoError(t, err)
		assert.Empty(t, otherTenantActions)
	})

	t.Run("update keeps creator and creation time", func(t *testing.T) {
		updates := models.CustomAction{Name: "Swipe down", ActionType: "swipe", Parameters: map[string]any{"x": 1.0}}
		require.NoError(t, store.UpdateCustomAction(action.ID, "tenant-a", &updates))

		found, err := store.GetCustomAction(action.ID, "tenant-a")
		require.NoError(t, err)
		assert.Equal(t, "Swipe down", found.Name)
		assert.Equal(t, "admin", found.CreatedBy)
		assert.True(t, action.CreatedAt.Equal(found.CreatedAt))

		assert.ErrorIs(t, store.UpdateCustomAction(action.ID, "tenant-b", &updates), ErrNotFound)
	})

	t.Run("favorites", func(t *testing.T) {
		require.NoError(t, store.AddUserFavoriteAction("john", "tenant-a", action.ID))
		assert.ErrorIs(t, store.AddUserFavoriteAction("john", "tenant-a", action.ID), ErrAlreadyExists)

		favoriteIDs, err := store.GetUserFavoriteActionIDs("john", "tenant-a")
		require.NoError(t, err)
		assert.Equal(t, []string{action.ID}, favoriteIDs)

		favoriteActions, err := store.GetUserFavoriteActions("john", "tenant-a")
		require.NoError(t, err)
		require.Len(t, favoriteActions, 1)
		assert.Equal(t, action.ID, favoriteActions[0].ID)

		// The limit of favorites per user
		for actionIndex := range maxFavoriteActionsPerUser - 1 {
			extraAction := models.CustomAction{Name: fmt.Sprintf("Action %d", actionIndex), ActionType: "tap", Tenant: "tenant-a"}
			require.NoError(t, store.CreateCustomAction(&extraAction))
			require.NoError(t, store.AddUserFavoriteAction("john", "tenant-a", extraAction.ID))
		}
		overLimitAction := models.CustomAction{Name: "One too many", ActionType: "tap", Tenant: "tenant-a"}
		require.NoError(t, store.CreateCustomAction(&overLimitAction))
		err = store.AddUserFavoriteAction("john", "tenant-a", overLimitAction.ID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "maximum")

		count, err := store.CountUserFavoriteActions("john", "tenant-a")
		require.NoError(t, err)
		assert.Equal(t, int64(maxFavoriteActionsPerUser), count)

		require.NoError(t, store.RemoveUserFavoriteAction("john", "tenant-a", action.ID))
		count, err = store.CountUserFavoriteActions("john", "tenant-a")
		require.NoError(t, err)
		assert.Equal(t, int64(maxFavoriteActionsPerUser-1), count)
	})

	t.Run("deleting an action removes its favorites", func(t *testing.T) {
		require.NoError(t, store.AddUserFavoriteAction("jane", "tenant-a", action.ID))

		// Another tenant cannot delete the action or its favorites
		require.NoError(t, store.DeleteCustomAction(action.ID, "tenant-b"))
		favoriteIDs, err := store.GetUserFavoriteActionIDs("jane", "tenant-a")
		require.NoError(t, err)
		assert.Len(t, favoriteIDs, 1)

		require.NoError(t, store.DeleteCustomAction(action.ID, "tenant-a"))
		favoriteIDs, err = store.GetUserFavoriteActionIDs("jane", "tenant-a")
		require.NoError(t, err)
		assert.Empty(t, favoriteIDs)
	})
}

func TestClientCredentials(t *testing.T) {
	store := newTestStore(t)

	created, err := store.CreateClientCredential("CI", "Pipeline access", "john", "tenant-a")
	require.NoError(t, err)
	plainSecret := created.ClientSecret
	require.NotEmpty(t, plainSecret)
	require.NotEmpty(t, created.ID)

	t.Run("the secret is stored hashed", func(t *testing.T) {
		stored, err := store.GetClientCredential(created.ClientID)
		require.NoError(t, err)
		assert.NotEqual(t, plainSecret, stored.ClientSecret)
		assert.True(t, clientcredentials.ValidateSecret(plainSecret, stored.ClientSecret))
		assert.Equal(t, created.ID, stored.ID)
		assert.Equal(t, "CI", stored.Name)
		assert.True(t, stored.IsActive)

		_, err = store.GetClientCredential("missing")
		assert.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("validation", func(t *testing.T) {
		validated, err := store.ValidateClientCredentials(created.ClientID, plainSecret)
		require.NoError(t, err)
		assert.Equal(t, created.ClientID, validated.ClientID)

		_, err = store.ValidateClientCredentials(created.ClientID, "wrong-secret")
		assert.Error(t, err)
		_, err = store.ValidateClientCredentials("missing", plainSecret)
		assert.Error(t, err)

		bySecret, err := store.GetClientCredentialBySecret(plainSecret)
		require.NoError(t, err)
		assert.Equal(t, created.ClientID, bySecret.ClientID)
		_, err = store.GetClientCredentialBySecret("wrong-secret")
		assert.Error(t, err)
	})

	t.Run("last used is recorded", func(t *testing.T) {
		require.NoError(t, store.UpdateClientCredentialLastUsed(created.ClientID))
		stored, err := store.GetClientCredential(created.ClientID)
		require.NoError(t, err)
		require.NotNil(t, stored.LastUsedAt)
		assert.WithinDuration(t, time.Now(), *stored.LastUsedAt, 5*time.Second)
	})

	t.Run("update changes name and description only", func(t *testing.T) {
		require.NoError(t, store.UpdateClientCredential(created.ClientID, "CI renamed", "New description"))
		stored, err := store.GetClientCredential(created.ClientID)
		require.NoError(t, err)
		assert.Equal(t, "CI renamed", stored.Name)
		assert.Equal(t, "New description", stored.Description)
		assert.True(t, clientcredentials.ValidateSecret(plainSecret, stored.ClientSecret), "the secret must survive an update")

		assert.ErrorIs(t, store.UpdateClientCredential("missing", "a", "b"), ErrNotFound)
	})

	t.Run("listings contain only active credentials", func(t *testing.T) {
		_, err := store.CreateClientCredential("Second", "", "john", "tenant-a")
		require.NoError(t, err)

		byUser, err := store.GetClientCredentialsByUser("john")
		require.NoError(t, err)
		assert.Len(t, byUser, 2)

		require.NoError(t, store.DeactivateClientCredential(created.ClientID))

		byUser, err = store.GetClientCredentialsByUser("john")
		require.NoError(t, err)
		assert.Len(t, byUser, 1)
		byTenant, err := store.GetClientCredentialsByTenant("tenant-a")
		require.NoError(t, err)
		assert.Len(t, byTenant, 1)

		_, err = store.ValidateClientCredentials(created.ClientID, plainSecret)
		assert.Error(t, err, "a deactivated credential must not validate")
		_, err = store.GetClientCredentialBySecret(plainSecret)
		assert.Error(t, err, "a deactivated credential must not be found by its secret")
	})

	t.Run("delete", func(t *testing.T) {
		require.NoError(t, store.DeleteClientCredential(created.ClientID))
		_, err := store.GetClientCredential(created.ClientID)
		assert.ErrorIs(t, err, ErrNotFound)
	})
}

func TestLogs(t *testing.T) {
	store := newTestStore(t)

	t.Run("provider logs are returned newest first per collection", func(t *testing.T) {
		require.NoError(t, store.AddProviderLogs("provider-1", []models.ProviderLog{
			{EventName: "startup", Level: "info", Message: "first", Timestamp: 1000},
			{EventName: "startup", Level: "info", Message: "second", Timestamp: 2000},
			{EventName: "startup", Level: "info", Message: "third", Timestamp: 3000},
		}))
		require.NoError(t, store.AddProviderLogs("provider-2", []models.ProviderLog{{Message: "other provider", Timestamp: 5000}}))
		require.NoError(t, store.AddProviderLogs("provider-1", nil), "an empty batch is not an error")

		logs, err := store.GetProviderLogs("provider-1", 2)
		require.NoError(t, err)
		require.Len(t, logs, 2)
		assert.Equal(t, "third", logs[0].Message)
		assert.Equal(t, "second", logs[1].Message)

		logs, err = store.GetProviderLogs("unknown", 10)
		require.NoError(t, err)
		assert.Empty(t, logs)
	})

	t.Run("Appium logs with the same timestamp are ordered by sequence", func(t *testing.T) {
		require.NoError(t, store.AddAppiumLogs("device-1", []models.AppiumPluginLog{
			{Message: "a", SessionID: "session-1", Timestamp: 1000, SequenceNumber: 1},
			{Message: "b", SessionID: "session-1", Timestamp: 1000, SequenceNumber: 2},
			{Message: "c", SessionID: "session-1", Timestamp: 900, SequenceNumber: 9},
		}))

		logs, err := store.GetAppiumLogs("device-1", 10)
		require.NoError(t, err)
		require.Len(t, logs, 3)
		assert.Equal(t, []string{"b", "a", "c"}, []string{logs[0].Message, logs[1].Message, logs[2].Message})
		assert.Equal(t, "session-1", logs[0].SessionID)
	})

	t.Run("trimming keeps the newest entries of each collection", func(t *testing.T) {
		manyLogs := make([]models.ProviderLog, 50)
		for logIndex := range manyLogs {
			manyLogs[logIndex] = models.ProviderLog{Message: fmt.Sprintf("log %d", logIndex), Timestamp: int64(logIndex)}
		}
		require.NoError(t, store.AddProviderLogs("noisy", manyLogs))
		require.NoError(t, store.AddProviderLogs("quiet", manyLogs[:5]))

		manyAppiumLogs := make([]models.AppiumPluginLog, 30)
		for logIndex := range manyAppiumLogs {
			manyAppiumLogs[logIndex] = models.AppiumPluginLog{Message: fmt.Sprintf("appium %d", logIndex), Timestamp: int64(10000 + logIndex)}
		}
		require.NoError(t, store.AddAppiumLogs("noisy-device", manyAppiumLogs))

		require.NoError(t, store.trimLogs(10))

		noisyLogs, err := store.GetProviderLogs("noisy", 100)
		require.NoError(t, err)
		require.Len(t, noisyLogs, 10)
		assert.Equal(t, "log 49", noisyLogs[0].Message, "the newest entries are the ones kept")
		assert.Equal(t, "log 40", noisyLogs[9].Message)

		quietLogs, err := store.GetProviderLogs("quiet", 100)
		require.NoError(t, err)
		assert.Len(t, quietLogs, 5, "a collection below the limit is left alone")

		appiumLogs, err := store.GetAppiumLogs("noisy-device", 100)
		require.NoError(t, err)
		require.Len(t, appiumLogs, 10)
		assert.Equal(t, "appium 29", appiumLogs[0].Message)
	})
}

func TestEvents(t *testing.T) {
	store := newTestStore(t)

	deviceEvents, unsubscribeDevices := store.Subscribe(TopicDevices)
	settingsEvents, unsubscribeSettings := store.Subscribe(TopicSettings, TopicProviders)
	defer unsubscribeSettings()

	require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "device-1"}))

	select {
	case event := <-deviceEvents:
		assert.Equal(t, Event{Topic: TopicDevices, Key: "device-1"}, event)
	case <-time.After(time.Second):
		t.Fatal("no event for the device change")
	}
	select {
	case event := <-settingsEvents:
		t.Fatalf("a subscriber of other topics received %v", event)
	default:
	}

	require.NoError(t, store.UpdateTURNConfig(models.TURNConfig{Enabled: true}))
	select {
	case event := <-settingsEvents:
		assert.Equal(t, TopicSettings, event.Topic)
	case <-time.After(time.Second):
		t.Fatal("no event for the settings change")
	}

	t.Run("a slow subscriber never blocks writers", func(t *testing.T) {
		// Far more changes than the subscriber buffer holds, with nobody reading
		for range subscriberBufferSize * 3 {
			require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "device-1"}))
		}
		assert.Len(t, deviceEvents, subscriberBufferSize, "the events beyond the buffer are dropped")
	})

	t.Run("no events after unsubscribing", func(t *testing.T) {
		unsubscribeDevices()
		for len(deviceEvents) > 0 {
			<-deviceEvents
		}
		require.NoError(t, store.AddOrUpdateDevice(&models.DBDevice{UDID: "device-2"}))
		assert.Empty(t, deviceEvents)
	})
}

// TestConcurrentAccess writes logs and configuration from many goroutines while others
// read, the way many providers and UI users hit the hub at the same time. Any
// SQLITE_BUSY surfacing as an error fails the test.
func TestConcurrentAccess(t *testing.T) {
	store := newTestStore(t)
	require.NoError(t, store.AddOrUpdateProvider(models.Provider{Nickname: "provider-0"}))

	const (
		providerCount       = 50
		batchesPerProvider  = 10
		logsPerBatch        = 20
		concurrentUIReaders = 8
	)

	errorsFound := make(chan error, 4096)
	var workers sync.WaitGroup

	for providerIndex := range providerCount {
		workers.Add(1)
		go func() {
			defer workers.Done()
			nickname := fmt.Sprintf("provider-%d", providerIndex)
			udid := fmt.Sprintf("device-%d", providerIndex)

			if err := store.AddOrUpdateProvider(models.Provider{Nickname: nickname}); err != nil {
				errorsFound <- err
			}
			for batchIndex := range batchesPerProvider {
				providerLogs := make([]models.ProviderLog, logsPerBatch)
				appiumLogs := make([]models.AppiumPluginLog, logsPerBatch)
				for logIndex := range logsPerBatch {
					providerLogs[logIndex] = models.ProviderLog{Message: "log", Timestamp: int64(batchIndex*logsPerBatch + logIndex)}
					appiumLogs[logIndex] = models.AppiumPluginLog{Message: "log", Timestamp: int64(batchIndex), SequenceNumber: int64(logIndex)}
				}
				if err := store.AddProviderLogs(nickname, providerLogs); err != nil {
					errorsFound <- err
				}
				if err := store.AddAppiumLogs(udid, appiumLogs); err != nil {
					errorsFound <- err
				}
				// What a provider does every second
				if err := store.UpdateProviderTimestamp(nickname); err != nil {
					errorsFound <- err
				}
				if err := store.AddOrUpdateDevice(&models.DBDevice{UDID: udid, Provider: nickname}); err != nil {
					errorsFound <- err
				}
			}
		}()
	}

	for range concurrentUIReaders {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for range 100 {
				if _, err := store.GetDevices(); err != nil {
					errorsFound <- err
				}
				if _, err := store.GetAllProviders(); err != nil {
					errorsFound <- err
				}
				if _, err := store.GetProviderLogs("provider-0", 200); err != nil {
					errorsFound <- err
				}
			}
		}()
	}

	workers.Wait()
	close(errorsFound)
	for err := range errorsFound {
		t.Errorf("concurrent access failed: %v", err)
	}

	devices, err := store.GetDevices()
	require.NoError(t, err)
	assert.Len(t, devices, providerCount)

	logs, err := store.GetProviderLogs("provider-7", 1000)
	require.NoError(t, err)
	assert.Len(t, logs, batchesPerProvider*logsPerBatch, "no log batch may be lost")
}
