/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package hubclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"GADS/common/constants"
	"GADS/common/models"
)

// writeEnvelope answers the way the hub API does - the payload wrapped in the standard response envelope.
func writeEnvelope[T any](t *testing.T, w http.ResponseWriter, status int, message string, result T) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	require.NoError(t, json.NewEncoder(w).Encode(models.APIResponse[T]{Success: status == http.StatusOK, Message: message, Result: result}))
}

func TestClientSendsCredentialsAndDecodesResult(t *testing.T) {
	var receivedAuthorization, receivedNickname string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuthorization = r.Header.Get("Authorization")
		receivedNickname = r.Header.Get(constants.ProviderNicknameHeader)
		assert.Equal(t, "/provider-api/config", r.URL.Path)
		writeEnvelope(t, w, http.StatusOK, "", models.ProviderBootstrap{
			Provider:           models.Provider{Nickname: "provider-a", ProvideAndroid: true},
			Devices:            []models.DBDevice{{UDID: "device-1"}},
			DefaultWorkspaceID: "workspace-1",
			ConfigVersion:      42,
		})
	}))
	defer hub.Close()

	// A trailing slash on the hub address must not produce a double slash in the request path
	client := New(hub.URL+"/", "provider-a", "gadsp_secret")
	bootstrap, err := client.FetchConfig(context.Background())
	require.NoError(t, err)

	assert.Equal(t, "Bearer gadsp_secret", receivedAuthorization)
	assert.Equal(t, "provider-a", receivedNickname)
	assert.Equal(t, "provider-a", bootstrap.Provider.Nickname)
	assert.True(t, bootstrap.Provider.ProvideAndroid)
	assert.Equal(t, "device-1", bootstrap.Devices[0].UDID)
	assert.Equal(t, "workspace-1", bootstrap.DefaultWorkspaceID)
	assert.Equal(t, int64(42), bootstrap.ConfigVersion)
}

func TestClientSendUpdateReturnsConfigVersion(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/provider-update", r.URL.Path)

		var received models.ProviderData
		require.NoError(t, json.NewDecoder(r.Body).Decode(&received))
		assert.Equal(t, "device-1", received.DeviceData[0].UDID)

		writeEnvelope(t, w, http.StatusOK, "", models.ProviderUpdateResult{ConfigVersion: 7})
	}))
	defer hub.Close()

	client := New(hub.URL, "provider-a", "gadsp_secret")
	configVersion, err := client.SendUpdate(context.Background(), models.ProviderData{
		DeviceData: []models.ProviderDeviceSync{{UDID: "device-1"}},
	})
	require.NoError(t, err)
	assert.Equal(t, int64(7), configVersion)
}

func TestClientSurfacesHubErrorMessage(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope[any](t, w, http.StatusUnauthorized, "Invalid provider credentials", nil)
	}))
	defer hub.Close()

	client := New(hub.URL, "provider-a", "wrong")
	_, err := client.FetchConfig(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	assert.Contains(t, err.Error(), "Invalid provider credentials")
}

func TestClientEscapesDeviceUDIDInPath(t *testing.T) {
	var receivedPath string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// EscapedPath keeps the encoding the client sent
		receivedPath = r.URL.EscapedPath()
		writeEnvelope[any](t, w, http.StatusOK, "", nil)
	}))
	defer hub.Close()

	client := New(hub.URL, "provider-a", "gadsp_secret")
	// Network device identifiers can contain characters that are not path safe
	require.NoError(t, client.UpdateDeviceFacts(context.Background(), "192.168.1.5:5555/x", models.ProviderDeviceFacts{ScreenWidth: "1080", ScreenHeight: "2400"}))
	assert.Equal(t, "/provider-api/devices/192.168.1.5:5555%2Fx/facts", receivedPath)
}

func TestClientDownloadFile(t *testing.T) {
	fileContents := []byte("ipa file contents")

	t.Run("writes the file under the local name", func(t *testing.T) {
		hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/provider-api/files/id/abc123", r.URL.Path)
			w.Write(fileContents)
		}))
		defer hub.Close()

		destinationDir := t.TempDir()
		// A stale copy from a previous run must be replaced
		require.NoError(t, os.WriteFile(filepath.Join(destinationDir, "WebDriverAgent.ipa"), []byte("stale"), 0644))

		client := New(hub.URL, "provider-a", "gadsp_secret")
		require.NoError(t, client.DownloadFileByID(context.Background(), "abc123", destinationDir, "WebDriverAgent.ipa"))

		downloaded, err := os.ReadFile(filepath.Join(destinationDir, "WebDriverAgent.ipa"))
		require.NoError(t, err)
		assert.Equal(t, fileContents, downloaded)

		entries, err := os.ReadDir(destinationDir)
		require.NoError(t, err)
		assert.Len(t, entries, 1, "no temporary download file may be left behind")
	})

	t.Run("a failed download leaves the previous file untouched", func(t *testing.T) {
		hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeEnvelope[any](t, w, http.StatusNotFound, "File could not be opened", nil)
		}))
		defer hub.Close()

		destinationDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(destinationDir, "supervision.p12"), []byte("previous"), 0644))

		client := New(hub.URL, "provider-a", "gadsp_secret")
		err := client.DownloadFileByName(context.Background(), "supervision.p12", destinationDir)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "File could not be opened")

		previous, err := os.ReadFile(filepath.Join(destinationDir, "supervision.p12"))
		require.NoError(t, err)
		assert.Equal(t, []byte("previous"), previous)

		entries, err := os.ReadDir(destinationDir)
		require.NoError(t, err)
		assert.Len(t, entries, 1)
	})
}
