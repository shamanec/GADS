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
	"encoding/json"
	"fmt"
	"time"

	"GADS/common/api"
	"GADS/common/models"
	"GADS/provider/devices"
	"GADS/provider/hid"

	"github.com/gin-gonic/gin"
)

// pinchSpec turns a pinch request into the gesture to plan for a screen of the given
// size, filling in what the request left out: the middle of the screen as the centre
// and a scale of 1, which keeps the finger span for a pure rotation.
func pinchSpec(request models.PinchData, screenWidth, screenHeight int) hid.PinchSpec {
	spec := hid.PinchSpec{
		ScreenWidth:  float64(screenWidth),
		ScreenHeight: float64(screenHeight),
		CenterX:      float64(screenWidth) / 2,
		CenterY:      float64(screenHeight) / 2,
		Scale:        1,
		Rotation:     request.Rotation,
		Duration:     time.Duration(request.Duration * float64(time.Millisecond)),
	}
	if request.X != nil {
		spec.CenterX = *request.X
	}
	if request.Y != nil {
		spec.CenterY = *request.Y
	}
	if request.Scale != nil {
		spec.Scale = *request.Scale
	}
	return spec
}

// DevicePinch performs a two-finger pinch, rotation or both on an iOS device that is
// controlled through CoreDevice HID. See models.PinchData for the request body.
func DevicePinch(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	var requestBody models.PinchData
	if err := json.NewDecoder(c.Request.Body).Decode(&requestBody); err != nil {
		api.BadRequest(c, fmt.Sprintf("Failed to decode the pinch request - %s", err))
		return
	}
	iosDev, usesHID := hidControlDevice(platDev)
	if !usesHID {
		api.BadRequest(c, "Pinch and rotate are only supported on iOS devices controlled through CoreDevice HID")
		return
	}

	screenWidth, screenHeight, err := iosDev.HIDScreenSize()
	if err != nil {
		platDev.GetLogger().LogErrorf("device_control", "Failed to pinch - %s", err)
		api.InternalError(c, err.Error())
		return
	}
	spec := pinchSpec(requestBody, screenWidth, screenHeight)
	// Planning sends nothing: a request the screen has no room for, or one outside
	// the limits of the gesture, is the fault of the caller.
	plan, err := hid.PlanPinch(spec)
	if err != nil {
		api.BadRequest(c, fmt.Sprintf("Cannot pinch - %s", err))
		return
	}

	platDev.GetLogger().LogInfof("device_control", "Pinching at X:%.1f Y:%.1f with scale %v and rotation %v", spec.CenterX, spec.CenterY, spec.Scale, spec.Rotation)
	if err := iosDev.HIDController().Pinch(plan); err != nil {
		platDev.GetLogger().LogErrorf("device_control", "Failed to pinch at X:%.1f Y:%.1f - %s", spec.CenterX, spec.CenterY, err)
		api.InternalError(c, fmt.Sprintf("Failed to pinch - %s", err))
		return
	}
	api.OKMessage(c, "Pinch performed")
}
