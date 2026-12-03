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
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"GADS/common/api"
	"GADS/provider/devices"
	"GADS/provider/logger"

	"github.com/gin-gonic/gin"
)

// pushFileToIOSDevice receives a single file, keeps it on the provider host only
// for as long as it takes to send it to the device through the GADS iOS app, and
// answers with where the app saved it.
func pushFileToIOSDevice(c *gin.Context, platDev devices.PlatformDevice) {
	iosDev, ok := platDev.(*devices.IOSDevice)
	if !ok {
		api.BadRequest(c, fmt.Sprintf("Device `%s` is not an iOS device", platDev.GetUDID()))
		return
	}
	if platDev.GetProviderState() != "live" {
		api.Conflict(c, fmt.Sprintf("Files can be uploaded only to devices in `live` state, current state is `%s`", platDev.GetProviderState()))
		return
	}

	fileName, localFilePath, err := saveUploadedFileForIOS(c.Request)
	// Never keep the file on the provider host, whatever happens next
	if localFilePath != "" {
		defer os.Remove(localFilePath)
	}
	if err != nil {
		api.BadRequest(c, err.Error())
		return
	}

	result, err := iosDev.UploadFile(c.Request.Context(), localFilePath, fileName)
	if err != nil {
		logger.ProviderLogger.LogErrorf("ios_file_upload", "Failed to upload file `%s` to device `%s` - %s", fileName, platDev.GetUDID(), err)

		// Problems the user can act on (app missing, Photos access, unsupported
		// media, no storage left) come back from the app with their own message
		var appError *devices.GadsIOSAppError
		if errors.As(err, &appError) && appError.StatusCode >= 400 && appError.StatusCode < 500 {
			api.ErrorResponse(c, http.StatusUnprocessableEntity, appError.Message)
			return
		}
		api.InternalError(c, fmt.Sprintf("Failed to upload file `%s` to the device - %s", fileName, err))
		return
	}

	api.OK(c, fmt.Sprintf("File `%s` successfully uploaded to the device", result.Name), result)
}

// saveUploadedFileForIOS streams the `file` part of a multipart request into the
// iOS uploads folder and returns the original file name and the local path. The
// local path is returned even on failure, so the caller can remove a partial file.
func saveUploadedFileForIOS(request *http.Request) (fileName string, localFilePath string, err error) {
	multipartReader, err := request.MultipartReader()
	if err != nil {
		return "", "", fmt.Errorf("expected multipart form data with a `file` field")
	}

	for {
		part, err := multipartReader.NextPart()
		if err == io.EOF {
			return "", "", fmt.Errorf("missing file in form data")
		}
		if err != nil {
			return "", "", fmt.Errorf("failed to read form data - %s", err)
		}
		if part.FormName() != "file" {
			part.Close()
			continue
		}

		// Only the base name - the name comes from the client and must not be
		// able to point outside of the folder the app saves into
		fileName = filepath.Base(part.FileName())
		if fileName == "." || fileName == string(filepath.Separator) {
			part.Close()
			return "", "", fmt.Errorf("the uploaded file has no name")
		}

		if err := os.MkdirAll(devices.IOSUploadsDir(), 0755); err != nil {
			part.Close()
			return "", "", fmt.Errorf("failed to prepare the uploads folder - %s", err)
		}
		// A generated name, so two uploads of the same file name never collide
		localFile, err := os.CreateTemp(devices.IOSUploadsDir(), "upload-*")
		if err != nil {
			part.Close()
			return "", "", fmt.Errorf("failed to create a temporary file - %s", err)
		}
		localFilePath = localFile.Name()

		_, copyErr := io.Copy(localFile, part)
		closeErr := localFile.Close()
		part.Close()
		if copyErr != nil {
			return fileName, localFilePath, fmt.Errorf("failed to receive file `%s` - %s", fileName, copyErr)
		}
		if closeErr != nil {
			return fileName, localFilePath, fmt.Errorf("failed to store file `%s` - %s", fileName, closeErr)
		}
		return fileName, localFilePath, nil
	}
}
