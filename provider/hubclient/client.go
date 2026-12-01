/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

// Package hubclient is the provider's only way to reach persistent GADS state.
// The provider has no database access - configuration, device records, files and
// log storage all live behind the hub and are reached through this client.
package hubclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"GADS/common/constants"
	"GADS/common/models"
)

// requestTimeout bounds every hub call except file downloads, whose duration
// depends on the file size and is left to the caller's context
const requestTimeout = 10 * time.Second

// Client talks to the hub on behalf of one provider instance.
type Client struct {
	hubAddress string
	nickname   string
	secret     string
	httpClient *http.Client
	// No overall timeout - a slow link must not cut off a large app download
	downloadClient *http.Client
}

// Default is the client the provider process uses. It is set once at startup,
// before anything that needs the hub runs.
var Default *Client

// New creates a client for the provider with the given nickname and secret.
func New(hubAddress, nickname, secret string) *Client {
	return &Client{
		hubAddress:     strings.TrimSuffix(hubAddress, "/"),
		nickname:       nickname,
		secret:         secret,
		httpClient:     &http.Client{Timeout: requestTimeout},
		downloadClient: &http.Client{},
	}
}

// newRequest builds a hub request carrying the provider credentials.
func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.hubAddress+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	req.Header.Set(constants.ProviderNicknameHeader, c.nickname)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// hubError turns a non-200 hub response into an error carrying the hub's message.
func hubError(resp *http.Response) error {
	var envelope models.APIResponse[any]
	// Read a bounded amount - an error body is a short JSON message
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err := json.Unmarshal(bodyBytes, &envelope); err == nil && envelope.Message != "" {
		return fmt.Errorf("hub responded with status %d - %s", resp.StatusCode, envelope.Message)
	}
	return fmt.Errorf("hub responded with status %d", resp.StatusCode)
}

// doJSON sends a JSON request and decodes the `result` of the hub response
// envelope into result. Either payload or result may be nil.
func (c *Client) doJSON(ctx context.Context, method, path string, payload any, result any) error {
	var body io.Reader
	if payload != nil {
		payloadBytes, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("failed to marshal request payload - %s", err)
		}
		body = bytes.NewReader(payloadBytes)
	}

	req, err := c.newRequest(ctx, method, path, body)
	if err != nil {
		return err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return hubError(resp)
	}

	if result == nil {
		// Drain so the connection can be reused
		io.Copy(io.Discard, resp.Body)
		return nil
	}

	envelope := models.APIResponse[json.RawMessage]{}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return fmt.Errorf("failed to decode hub response - %s", err)
	}
	if err := json.Unmarshal(envelope.Result, result); err != nil {
		return fmt.Errorf("failed to decode hub response result - %s", err)
	}
	return nil
}

// FetchConfig gets the provider configuration, its devices and their stream settings.
func (c *Client) FetchConfig(ctx context.Context) (models.ProviderBootstrap, error) {
	var bootstrap models.ProviderBootstrap
	err := c.doJSON(ctx, http.MethodGet, "/provider-api/config", nil, &bootstrap)
	return bootstrap, err
}

// SendUpdate reports the current provider and device state and returns the hub's
// configuration version, which changes when the provider should fetch its config again.
func (c *Client) SendUpdate(ctx context.Context, providerData models.ProviderData) (int64, error) {
	var updateResult models.ProviderUpdateResult
	err := c.doJSON(ctx, http.MethodPost, "/provider-update", providerData, &updateResult)
	return updateResult.ConfigVersion, err
}

// UpdateScreenSize persists the screen dimensions detected on a device.
func (c *Client) UpdateScreenSize(ctx context.Context, udid, screenWidth, screenHeight string) error {
	payload := models.ProviderScreenSizeUpdate{ScreenWidth: screenWidth, ScreenHeight: screenHeight}
	return c.doJSON(ctx, http.MethodPost, "/provider-api/devices/"+url.PathEscape(udid)+"/screen-size", payload, nil)
}

// SaveStreamSettings persists the stream settings applied on a device.
func (c *Client) SaveStreamSettings(ctx context.Context, settings models.DeviceStreamSettings) error {
	return c.doJSON(ctx, http.MethodPost, "/provider-api/devices/"+url.PathEscape(settings.UDID)+"/stream-settings", settings, nil)
}

// SendLogs ships a batch of provider and Appium logs for storage.
func (c *Client) SendLogs(ctx context.Context, logBatch models.ProviderLogBatch) error {
	return c.doJSON(ctx, http.MethodPost, "/provider-api/logs", logBatch, nil)
}

// DownloadFileByID downloads the stored file with the given id into destinationDir
// under localName, replacing any previous copy.
func (c *Client) DownloadFileByID(ctx context.Context, fileID, destinationDir, localName string) error {
	return c.downloadFile(ctx, "/provider-api/files/id/"+url.PathEscape(fileID), destinationDir, localName)
}

// DownloadFileByName downloads the most recent stored file with the given name
// into destinationDir under the same name, replacing any previous copy.
func (c *Client) DownloadFileByName(ctx context.Context, fileName, destinationDir string) error {
	return c.downloadFile(ctx, "/provider-api/files/name/"+url.PathEscape(fileName), destinationDir, fileName)
}

func (c *Client) downloadFile(ctx context.Context, path, destinationDir, localName string) error {
	req, err := c.newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}

	resp, err := c.downloadClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to request file from hub - %s", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return hubError(resp)
	}

	// Download next to the destination and rename when complete, so a failed or
	// interrupted download never leaves a truncated file under the final name
	temporaryFile, err := os.CreateTemp(destinationDir, localName+".download-*")
	if err != nil {
		return fmt.Errorf("failed to create temporary download file - %s", err)
	}
	temporaryPath := temporaryFile.Name()

	_, copyErr := io.Copy(temporaryFile, resp.Body)
	closeErr := temporaryFile.Close()
	if copyErr != nil || closeErr != nil {
		os.Remove(temporaryPath)
		if copyErr != nil {
			return fmt.Errorf("failed to download file from hub - %s", copyErr)
		}
		return fmt.Errorf("failed to write downloaded file - %s", closeErr)
	}

	// os.CreateTemp creates the file with 0600 - match what other provider files get
	if err := os.Chmod(temporaryPath, 0644); err != nil {
		os.Remove(temporaryPath)
		return fmt.Errorf("failed to set permissions on downloaded file - %s", err)
	}

	if err := os.Rename(temporaryPath, filepath.Join(destinationDir, localName)); err != nil {
		os.Remove(temporaryPath)
		return fmt.Errorf("failed to move downloaded file into place - %s", err)
	}
	return nil
}
