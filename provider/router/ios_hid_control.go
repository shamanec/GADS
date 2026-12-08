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
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"GADS/provider/devices"
)

// hidControlDevice returns the iOS device behind dev when its remote control actions
// go through CoreDevice HID instead of WebDriverAgent.
func hidControlDevice(dev devices.PlatformDevice) (*devices.IOSDevice, bool) {
	iosDev, ok := dev.(*devices.IOSDevice)
	if !ok || !iosDev.UsesHIDControl() {
		return nil, false
	}
	return iosDev, true
}

// hidActionResponse adapts the result of a HID action to the response shape of the
// control functions. They hand back the HTTP response of the device-side server
// (WebDriverAgent, the GADS Android app) for the route handlers to relay, and a HID
// action has no such response - success is reported as an empty 200.
func hidActionResponse(actionErr error) (*http.Response, error) {
	if actionErr != nil {
		return nil, actionErr
	}
	return hidResponseWithBody(""), nil
}

func hidResponseWithBody(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func hidTap(iosDev *devices.IOSDevice, x, y float64) (*http.Response, error) {
	normalizedX, normalizedY, err := iosDev.NormalizeHIDCoordinates(x, y)
	if err != nil {
		return nil, err
	}
	return hidActionResponse(iosDev.HIDController().Tap(normalizedX, normalizedY))
}

func hidDoubleTap(iosDev *devices.IOSDevice, x, y float64) (*http.Response, error) {
	normalizedX, normalizedY, err := iosDev.NormalizeHIDCoordinates(x, y)
	if err != nil {
		return nil, err
	}
	return hidActionResponse(iosDev.HIDController().DoubleTap(normalizedX, normalizedY))
}

func hidTouchAndHold(iosDev *devices.IOSDevice, x, y, durationMilliseconds float64) (*http.Response, error) {
	normalizedX, normalizedY, err := iosDev.NormalizeHIDCoordinates(x, y)
	if err != nil {
		return nil, err
	}
	holdDuration := time.Duration(durationMilliseconds) * time.Millisecond
	return hidActionResponse(iosDev.HIDController().TouchAndHold(normalizedX, normalizedY, holdDuration))
}

// hidSwipe drags a finger from the start to the end point. A duration of zero or less
// selects the HID default, which is a quick flick.
func hidSwipe(iosDev *devices.IOSDevice, x, y, endX, endY, durationMilliseconds float64) (*http.Response, error) {
	normalizedX, normalizedY, err := iosDev.NormalizeHIDCoordinates(x, y)
	if err != nil {
		return nil, err
	}
	normalizedEndX, normalizedEndY, err := iosDev.NormalizeHIDCoordinates(endX, endY)
	if err != nil {
		return nil, err
	}
	swipeDuration := time.Duration(durationMilliseconds) * time.Millisecond
	return hidActionResponse(iosDev.HIDController().Swipe(normalizedX, normalizedY, normalizedEndX, normalizedEndY, swipeDuration))
}

// hidGetClipboard reads the device clipboard through the CoreDevice pasteboard service.
// The value is base64 encoded inside a `value` field, the same shape WebDriverAgent
// answers with, so the route handler decodes both the same way. A clipboard that holds
// something other than text reads as empty.
func hidGetClipboard(iosDev *devices.IOSDevice) (*http.Response, error) {
	clipboardText, _, err := iosDev.PasteboardController().GetText()
	if err != nil {
		return nil, fmt.Errorf("failed to read the device pasteboard - %w", err)
	}
	responseBody, err := json.Marshal(struct {
		Value string `json:"value"`
	}{
		Value: base64.StdEncoding.EncodeToString([]byte(clipboardText)),
	})
	if err != nil {
		return nil, err
	}
	return hidResponseWithBody(string(responseBody)), nil
}
