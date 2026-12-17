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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"GADS/provider/config"
	"GADS/provider/logger"
)

// File upload to iOS devices goes through the HTTP server of the GADS iOS app,
// which only runs while the app is in the foreground. The app saves photos and
// videos to the Photos library and anything else to its Documents folder, shown
// in the Files app. It is upload only - the app cannot list, read or delete files.

const (
	IOSUploadDestinationPhotos = "photos"
	IOSUploadDestinationFiles  = "files"
)

// gadsIOSAppMediaExtensions are the file types the app can save to Photos. This is
// the same list the app's own web page uses to pick between Photos and Files.
var gadsIOSAppMediaExtensions = map[string]bool{
	".jpg":  true,
	".jpeg": true,
	".png":  true,
	".gif":  true,
	".heic": true,
	".heif": true,
	".mp4":  true,
	".m4v":  true,
	".mov":  true,
}

// Uploads can be gigabytes over USB, so no overall timeout - they are bound to
// the request context instead and stop when the caller goes away
var gadsIOSAppUploadHTTPClient = &http.Client{}

// IOSFileUploadResult describes where an uploaded file ended up on the device.
type IOSFileUploadResult struct {
	Name        string `json:"name"`        // name the app saved the file under, it sanitizes and de-duplicates names
	Destination string `json:"destination"` // `photos` or `files`
	Size        int64  `json:"size"`
	// Set when a photo or video ended up in the Files app because Photos would
	// not take it - the reason the app gave, to show to the user
	PhotosRejection string `json:"photos_rejection,omitempty"`
}

// GadsIOSAppError is an error response of the GADS iOS app server.
type GadsIOSAppError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *GadsIOSAppError) Error() string {
	return fmt.Sprintf("GADS app responded with %d (%s): %s", e.StatusCode, e.Code, e.Message)
}

// IOSUploadsDir is where files wait on the provider host while they are being
// uploaded to an iOS device.
func IOSUploadsDir() string {
	return filepath.Join(config.ProviderConfig.ProviderFolder, "ios-uploads")
}

// PrepareIOSUploadsDir creates the uploads folder and removes anything left in
// it by a previous run that was stopped in the middle of an upload.
func PrepareIOSUploadsDir() error {
	uploadsDir := IOSUploadsDir()
	if err := os.RemoveAll(uploadsDir); err != nil {
		return err
	}
	return os.MkdirAll(uploadsDir, 0755)
}

// iosUploadDestination picks where the app should save a file based on its extension.
func iosUploadDestination(fileName string) string {
	if gadsIOSAppMediaExtensions[strings.ToLower(filepath.Ext(fileName))] {
		return IOSUploadDestinationPhotos
	}
	return IOSUploadDestinationFiles
}

// UploadFile uploads a file from the provider host to the device through the GADS
// iOS app. It opens the app so its server starts, sends the file and closes the
// app again. Uploads to the same device run one at a time.
func (d *IOSDevice) UploadFile(ctx context.Context, localFilePath string, fileName string) (IOSFileUploadResult, error) {
	d.gadsAppMutex.Lock()
	defer d.gadsAppMutex.Unlock()

	installed, err := d.isAppInstalled(gadsIOSAppBundleID)
	if err != nil {
		return IOSFileUploadResult{}, fmt.Errorf("could not check if the GADS app is installed - %w", err)
	}
	if !installed {
		return IOSFileUploadResult{}, &GadsIOSAppError{
			StatusCode: http.StatusPreconditionFailed,
			Code:       "app_not_installed",
			Message:    "The GADS app is not installed on the device, install it from the App Store and allow Photos access once",
		}
	}

	// Bring the app to the foreground without restarting it if it is already running
	if err := d.startAppProcess(gadsIOSAppBundleID, false); err != nil {
		return IOSFileUploadResult{}, err
	}
	// The app is only needed for the upload, close it whatever the outcome
	defer func() {
		if err := d.killAppWithGoIOS(gadsIOSAppBundleID); err != nil {
			logger.ProviderLogger.LogWarnf("ios_file_upload", "Could not close the GADS app on device `%s` - %s", d.GetUDID(), err)
		}
	}()

	if err := d.waitForGadsIOSAppServer(); err != nil {
		return IOSFileUploadResult{}, fmt.Errorf("the GADS app did not start on the device, make sure the device is unlocked - %w", err)
	}

	appURL := fmt.Sprintf("http://localhost:%s", d.GadsAppPort)
	return sendFileToGadsIOSApp(ctx, appURL, localFilePath, fileName)
}

// sendFileToGadsIOSApp sends a local file to the app, to Photos or the Files app
// depending on its extension. Photos only takes media the device can actually
// decode, so a photo or video it rejects is saved to the Files app instead - the
// user asked for the file to be on the device, and Files accepts anything.
func sendFileToGadsIOSApp(ctx context.Context, appURL string, localFilePath string, fileName string) (IOSFileUploadResult, error) {
	destination := iosUploadDestination(fileName)
	result, err := postFileToGadsIOSApp(ctx, appURL, destination, localFilePath, fileName)
	if err == nil || destination != IOSUploadDestinationPhotos {
		return result, err
	}

	// 415 covers an unrecognized format, an image that does not decode and a
	// video that is not playable on the device. Anything else (no Photos access,
	// no storage left) would fail the same way for Files or needs the user.
	var appError *GadsIOSAppError
	if !errors.As(err, &appError) || appError.StatusCode != http.StatusUnsupportedMediaType {
		return result, err
	}

	result, err = postFileToGadsIOSApp(ctx, appURL, IOSUploadDestinationFiles, localFilePath, fileName)
	if err != nil {
		return result, err
	}
	result.PhotosRejection = appError.Message
	return result, nil
}

// postFileToGadsIOSApp sends a local file to the app's Photos or Files endpoint
// as the raw request body.
func postFileToGadsIOSApp(ctx context.Context, appURL string, destination string, localFilePath string, fileName string) (IOSFileUploadResult, error) {
	result := IOSFileUploadResult{Destination: destination}

	localFile, err := os.Open(localFilePath)
	if err != nil {
		return result, fmt.Errorf("could not open `%s` - %w", localFilePath, err)
	}
	defer localFile.Close()

	fileInfo, err := localFile.Stat()
	if err != nil {
		return result, fmt.Errorf("could not read the size of `%s` - %w", localFilePath, err)
	}

	appEndpoint := "/files"
	if destination == IOSUploadDestinationPhotos {
		appEndpoint = "/media"
	}
	uploadURL := fmt.Sprintf("%s%s?name=%s", appURL, appEndpoint, url.QueryEscape(fileName))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, localFile)
	if err != nil {
		return result, err
	}
	// The app rejects chunked bodies, it needs the size up front
	req.ContentLength = fileInfo.Size()
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := gadsIOSAppUploadHTTPClient.Do(req)
	if err != nil {
		return result, fmt.Errorf("upload to the GADS app failed - %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return result, fmt.Errorf("could not read the GADS app response - %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		appError := &GadsIOSAppError{StatusCode: resp.StatusCode, Code: "unknown", Message: strings.TrimSpace(string(respBody))}
		var errorBody struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if json.Unmarshal(respBody, &errorBody) == nil && errorBody.Error != "" {
			appError.Code = errorBody.Error
			appError.Message = errorBody.Message
		}
		return result, appError
	}

	var savedFile struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if err := json.Unmarshal(respBody, &savedFile); err != nil {
		return result, fmt.Errorf("the GADS app returned an unexpected response - %w", err)
	}
	result.Name = savedFile.Name
	result.Size = savedFile.Size
	return result, nil
}
