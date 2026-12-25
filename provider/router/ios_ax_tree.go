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
	"context"
	"errors"
	"fmt"
	"time"

	"GADS/common/api"
	"GADS/provider/devices"
	"GADS/provider/devices/ios/ax"

	"github.com/gin-gonic/gin"
)

// axTreeReadTimeout bounds a single read of the accessibility tree. A still screen
// answers in about a second and a half, an animating one can take several.
const axTreeReadTimeout = 15 * time.Second

// DeviceAXTree returns the accessibility tree of an iOS device: the elements on its
// screen with their labels, values, identifiers and frames. It needs neither
// WebDriverAgent nor Appium and works on devices running iOS 26 or newer.
//
// Query parameters, each enabled with `true`:
//   - fast: return after the first pass of the device, about half a second sooner
//     and without the accessibility identifiers
//   - all: include the elements that lie outside the screen
//   - raw: attach every numbered attribute the device sent to each element
func DeviceAXTree(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	iosDev, ok := platDev.(*devices.IOSDevice)
	if !ok {
		api.BadRequest(c, "The accessibility tree is only available for iOS devices")
		return
	}
	if !iosDev.AXTreeAvailable() {
		api.BadRequest(c, ax.ErrUnavailable.Error())
		return
	}

	readOptions := ax.ReadOptions{
		Fast:             c.Query("fast") == "true",
		IncludeOffscreen: c.Query("all") == "true",
		Raw:              c.Query("raw") == "true",
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), axTreeReadTimeout)
	defer cancel()

	screen, err := iosDev.AXReader().Read(ctx, readOptions)
	if err != nil {
		platDev.GetLogger().LogErrorf("ax_tree", "Failed to read the accessibility tree - %s", err)
		if errors.Is(err, ax.ErrUnavailable) {
			api.BadRequest(c, err.Error())
			return
		}
		api.InternalError(c, fmt.Sprintf("Failed to read the accessibility tree - %s", err))
		return
	}
	api.OK(c, "Accessibility tree read", screen)
}
