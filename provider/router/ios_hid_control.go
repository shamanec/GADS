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

	"GADS/common/models"
	"GADS/provider/devices"
	"GADS/provider/hid"
)

// hidActionResponse adapts the result of a HID action to the response shape of the
// control functions. They hand back the HTTP response of the device-side server
// (the GADS Android app) for the route handlers to relay, and a HID action has no
// such response - success is reported as an empty 200.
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

// hidPinch pinches two fingers around a point by the given scale with the default
// duration and no rotation.
func hidPinch(iosDev *devices.IOSDevice, x, y, scale float64) (*http.Response, error) {
	screenWidth, screenHeight, err := iosDev.HIDScreenSize()
	if err != nil {
		return nil, err
	}
	plan, err := hid.PlanPinch(pinchSpec(models.PinchData{X: &x, Y: &y, Scale: &scale}, screenWidth, screenHeight))
	if err != nil {
		return nil, fmt.Errorf("cannot pinch - %w", err)
	}
	return hidActionResponse(iosDev.HIDController().Pinch(plan))
}

// hidGetClipboard reads the device clipboard through the CoreDevice pasteboard service.
// The value is base64 encoded inside a `value` field, which the route handler decodes.
// A clipboard that holds something other than text reads as empty.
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
