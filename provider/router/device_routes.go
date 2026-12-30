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
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"GADS/common/api"
	"GADS/common/models"
	"GADS/provider/devices"

	"github.com/gin-gonic/gin"
)

var netClient = &http.Client{
	Timeout: time.Second * 120,
}

// Copy the headers from the original endpoint to the proxied endpoint
func copyHeaders(destination, source http.Header) {
	for name, values := range source {
		for _, v := range values {
			destination.Add(name, v)
		}
	}
}

// Check the device health by checking Appium and WDA(for iOS)
func DeviceHealth(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}

	if platDev.IsConnected() {
		platDev.GetLogger().LogInfo("device", "Device is healthy")
		api.OKMessage(c, "Device is healthy")
		return
	}

	platDev.GetLogger().LogError("device", "Device is not healthy")
	api.InternalError(c, "Device is not healthy")
}

// Call the respective Appium/WDA endpoint to go to Homescreen
func DeviceHome(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	platDev.GetLogger().LogInfo("appium_interact", "Navigating to Home/Springboard")

	// Send the request
	homeResponse, err := deviceHome(platDev)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to navigate to Home/Springboard - %s", err)
		api.InternalError(c, "Failed to navigate to Home/Springboard")
		return
	}
	defer homeResponse.Body.Close()

	// Read the response body
	homeResponseBody, err := io.ReadAll(homeResponse.Body)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to navigate to Home/Springboard - %s", err)
		api.InternalError(c, "Failed to navigate to Home/Springboard")
		return
	}

	c.JSON(homeResponse.StatusCode, models.APIResponse[any]{Success: homeResponse.StatusCode < 400, Message: string(homeResponseBody)})
}

func DeviceRecents(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	platDev.GetLogger().LogInfo("appium_interact", "Opening Recent Apps/App Switcher")

	if platDev.GetOS() == "ios" {
		_, err := iOSAppSwitcher(platDev)
		if err != nil {
			api.InternalError(c, "Failed to open App Switcher")
			return
		}
	} else if platDev.GetOS() == "android" {
		if err := androidRecents(platDev); err != nil {
			platDev.GetLogger().LogErrorf("appium_interact", "Failed to open Recent Apps/App Switcher - %s", err)
			api.InternalError(c, err.Error())
			return
		}
	}

	api.OKMessage(c, "Recent Apps/App Switcher opened")
}

// DeviceControlCenter opens Control Center on iOS, with the edge pull that matches
// whether the device has a Home button, and the Quick Settings panel on Android.
func DeviceControlCenter(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	platDev.GetLogger().LogInfo("appium_interact", "Opening Control Center/Quick Settings")

	if err := openControlCenter(platDev); err != nil {
		if errors.Is(err, errControlCenterUnsupported) {
			api.BadRequest(c, err.Error())
			return
		}
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to open Control Center/Quick Settings - %s", err)
		api.InternalError(c, "Failed to open Control Center")
		return
	}

	api.OKMessage(c, "Control Center opened")
}

func DeviceGetClipboard(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	platDev.GetLogger().LogInfo("appium_interact", "Getting device clipboard value")

	// Send the request
	clipboardResponse, err := deviceGetClipboard(platDev)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to get device clipboard value - %s", err)
		api.InternalError(c, fmt.Sprintf("Failed to get device clipboard value - %s", err))
		return
	}
	defer clipboardResponse.Body.Close()

	// Read the response body
	clipboardResponseBody, err := io.ReadAll(clipboardResponse.Body)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to read clipboard response body while getting clipboard value - %s", err)
		api.InternalError(c, fmt.Sprintf("Failed to read clipboard response body while getting clipboard value - %s", err))
		return
	}

	// Unmarshal the response body to get the actual value returned
	valueResp := struct {
		Value string `json:"value"`
	}{}
	err = json.Unmarshal(clipboardResponseBody, &valueResp)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to unmarshal clipboard response body - %s", err)
		api.InternalError(c, fmt.Sprintf("Failed to unmarshal clipboard response body - %s", err))
		return
	}

	// Decode the value because Appium returns it as base64 encoded string
	decoded, _ := base64.StdEncoding.DecodeString(valueResp.Value)
	api.OKMessage(c, string(decoded))
}

// Call respective Appium/WDA endpoint to lock the device
func DeviceLock(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	platDev.GetLogger().LogInfo("appium_interact", "Locking device")

	lockResponse, err := deviceLock(platDev, "lock")
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to lock device - %s", err)
		api.InternalError(c, err.Error())
		return
	}
	defer lockResponse.Body.Close()

	// Read the response body
	lockResponseBody, err := io.ReadAll(lockResponse.Body)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to lock device - %s", err)
		api.InternalError(c, err.Error())
		return
	}

	c.JSON(lockResponse.StatusCode, models.APIResponse[any]{Success: lockResponse.StatusCode < 400, Message: string(lockResponseBody)})
}

// Call the respective Appium/WDA endpoint to unlock the device
func DeviceUnlock(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	platDev.GetLogger().LogInfo("appium_interact", "Unlocking device")

	lockResponse, err := deviceLock(platDev, "unlock")
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to unlock device - %s", err)
		api.InternalError(c, err.Error())
		return
	}
	defer lockResponse.Body.Close()

	// Read the response body
	lockResponseBody, err := io.ReadAll(lockResponse.Body)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to unlock device - %s", err)
		api.InternalError(c, err.Error())
		return
	}

	c.JSON(lockResponse.StatusCode, models.APIResponse[any]{Success: lockResponse.StatusCode < 400, Message: string(lockResponseBody)})
}

// Call the respective Appium/WDA endpoint to take a screenshot of the device screen
func DeviceScreenshot(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	platDev.GetLogger().LogInfo("appium_interact", "Getting screenshot from device")

	screenshotResp, err := deviceScreenshot(platDev)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to get screenshot from device - %s", err)
		api.InternalError(c, err.Error())
		return
	}

	api.OKMessage(c, screenshotResp)
}

// DeviceGetDisplays returns the list of physical displays available on an Android device.
// Returns 400 for non-Android devices.
func DeviceGetDisplays(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	andDev, ok := platDev.(*devices.AndroidDevice)
	if !ok {
		api.BadRequest(c, "Multi-display support is only available for Android devices")
		return
	}
	api.OK(c, "Displays retrieved successfully", andDev.GetAvailableDisplays())
}

// DeviceSetActiveDisplay sets the active display used for subsequent screenshots on an Android device.
// Request body: {"display_id": "<id>"}
func DeviceSetActiveDisplay(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	andDev, ok := platDev.(*devices.AndroidDevice)
	if !ok {
		api.BadRequest(c, "Multi-display support is only available for Android devices")
		return
	}

	var body struct {
		DisplayID string `json:"display_id"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.DisplayID == "" {
		api.BadRequest(c, "Missing or invalid display_id in request body")
		return
	}

	// Validate that the requested display is actually available on this device.
	found := false
	for _, d := range andDev.GetAvailableDisplays() {
		if d.ID == body.DisplayID {
			found = true
			break
		}
	}
	if !found {
		api.BadRequest(c, fmt.Sprintf("Display ID %q is not available on this device", body.DisplayID))
		return
	}

	andDev.SetActiveDisplayID(body.DisplayID)
	api.OKMessage(c, fmt.Sprintf("Active display set to %s", body.DisplayID))
}

//======================================
// Appium source

func DeviceAppiumSource(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	platDev.GetLogger().LogInfo("appium_interact", "Getting Appium source from device")

	sourceResp, err := appiumSource(platDev)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to get Appium source from device - %s", err)
		api.InternalError(c, err.Error())
		return
	}

	// Read the response body
	body, err := io.ReadAll(sourceResp.Body)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to get Appium source from device - %s", err)
		api.InternalError(c, err.Error())
		return
	}
	defer sourceResp.Body.Close()

	c.JSON(sourceResp.StatusCode, models.APIResponse[any]{Success: sourceResp.StatusCode < 400, Message: string(body)})
}

//=======================================
// ACTIONS

func DeviceTypeText(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	var requestBody models.ActionData
	if err := json.NewDecoder(c.Request.Body).Decode(&requestBody); err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to type text to active element - %s", err)
		api.InternalError(c, err.Error())
		return
	}

	platDev.GetLogger().LogInfof("appium_interact", "Typing `%s` to active element", requestBody.TextToType)

	typeResp, err := executeTypeText(platDev, requestBody.TextToType)
	if err != nil {
		api.InternalError(c, err.Error())
		return
	}

	var body []byte
	body, err = io.ReadAll(typeResp.Body)

	c.JSON(typeResp.StatusCode, models.APIResponse[any]{Success: typeResp.StatusCode < 400, Message: string(body)})
}

func DeviceTap(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	var requestBody models.ActionData
	if err := json.NewDecoder(c.Request.Body).Decode(&requestBody); err != nil {
		api.InternalError(c, err.Error())
		return
	}

	platDev.GetLogger().LogInfof("appium_interact", "Tapping at coordinates X:%v Y:%v", fmt.Sprintf("%.2f", requestBody.X), fmt.Sprintf("%.2f", requestBody.Y))

	tapResp, err := deviceTap(platDev, requestBody.X, requestBody.Y)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to tap at coordinates X:%v Y:%v - %s", fmt.Sprintf("%.2f", requestBody.X), fmt.Sprintf("%.2f", requestBody.Y), err)
		api.InternalError(c, err.Error())
		return
	}
	defer tapResp.Body.Close()

	// Read the response body
	body, err := io.ReadAll(tapResp.Body)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to tap at coordinates X:%v Y:%v` - %s", fmt.Sprintf("%.2f", requestBody.X), fmt.Sprintf("%.2f", requestBody.Y), err)
		api.InternalError(c, err.Error())
		return
	}

	c.JSON(tapResp.StatusCode, models.APIResponse[any]{Success: tapResp.StatusCode < 400, Message: string(body)})
}

func DeviceTouchAndHold(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	var requestBody models.ActionData
	if err := json.NewDecoder(c.Request.Body).Decode(&requestBody); err != nil {
		api.InternalError(c, err.Error())
		return
	}

	platDev.GetLogger().LogInfof("appium_interact", "Touch and hold at coordinates X:%v Y:%v", fmt.Sprintf("%.2f", requestBody.X), fmt.Sprintf("%.2f", requestBody.Y))

	touchAndHoldResp, err := deviceTouchAndHold(platDev, requestBody.X, requestBody.Y, requestBody.Duration)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to touch and hold at coordinates X:%v Y:%v - %s", fmt.Sprintf("%.2f", requestBody.X), fmt.Sprintf("%.2f", requestBody.Y), err)
		api.InternalError(c, err.Error())
		return
	}
	defer touchAndHoldResp.Body.Close()

	// Read the response body
	body, err := io.ReadAll(touchAndHoldResp.Body)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to touch and hold at coordinates X:%v Y:%v` - %s", fmt.Sprintf("%.2f", requestBody.X), fmt.Sprintf("%.2f", requestBody.Y), err)
		api.InternalError(c, err.Error())
		return
	}

	c.JSON(touchAndHoldResp.StatusCode, models.APIResponse[any]{Success: touchAndHoldResp.StatusCode < 400, Message: string(body)})
}

func DeviceSwipe(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	var requestBody models.ActionData
	if err := json.NewDecoder(c.Request.Body).Decode(&requestBody); err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to decode request body when performing swipe - %s", err)
		api.InternalError(c, err.Error())
		return
	}

	platDev.GetLogger().LogInfof("appium_interact", "Swiping from X:%v Y:%v to X:%v Y:%v", fmt.Sprintf("%.3f", requestBody.X), fmt.Sprintf("%.3f", requestBody.Y), fmt.Sprintf("%.3f", requestBody.EndX), fmt.Sprintf("%.3f", requestBody.EndY))

	swipeResp, err := deviceSwipe(platDev, requestBody.X, requestBody.Y, requestBody.EndX, requestBody.EndY, requestBody.Duration)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to swipe from X:%v Y:%v to X:%v Y:%v - %s", fmt.Sprintf("%.3f", requestBody.X), fmt.Sprintf("%.3f", requestBody.Y), fmt.Sprintf("%.3f", requestBody.EndX), fmt.Sprintf("%.3f", requestBody.EndY), err)
		api.InternalError(c, err.Error())
		return
	}
	defer swipeResp.Body.Close()

	// Read the response body
	body, err := io.ReadAll(swipeResp.Body)
	if err != nil {
		platDev.GetLogger().LogErrorf("appium_interact", "Failed to swipe from X:%v Y:%v to X:%v Y:%v - %s", fmt.Sprintf("%.3f", requestBody.X), fmt.Sprintf("%.3f", requestBody.Y), fmt.Sprintf("%.3f", requestBody.EndX), fmt.Sprintf("%.3f", requestBody.EndY), err)
		api.InternalError(c, err.Error())
		return
	}

	c.JSON(swipeResp.StatusCode, models.APIResponse[any]{Success: swipeResp.StatusCode < 400, Message: string(body)})
}

func DeviceExecuteCustomAction(c *gin.Context) {
	udid := c.Param("udid")
	platDev, ok := devices.DevManager.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with UDID %s not found", udid))
		return
	}
	var requestBody models.ExecuteCustomActionRequest
	if err := json.NewDecoder(c.Request.Body).Decode(&requestBody); err != nil {
		platDev.GetLogger().LogErrorf("device_control", "Failed to decode request body when executing custom action - %s", err)
		api.BadRequest(c, err.Error())
		return
	}

	if requestBody.ActionType == "" {
		platDev.GetLogger().LogError("device_control", "Missing action_type in request")
		api.BadRequest(c, "action_type is required")
		return
	}

	platDev.GetLogger().LogInfof("device_control", "Executing custom action '%s' with parameters: %+v", requestBody.ActionType, requestBody.Parameters)

	actionResp, err := executeCustomAction(platDev, requestBody.ActionType, requestBody.Parameters)
	if err != nil {
		platDev.GetLogger().LogErrorf("device_control", "Failed to execute custom action '%s' - %s", requestBody.ActionType, err)
		api.InternalError(c, err.Error())
		return
	}
	defer actionResp.Body.Close()

	body, err := io.ReadAll(actionResp.Body)
	if err != nil {
		platDev.GetLogger().LogErrorf("device_control", "Failed to read response for custom action '%s' - %s", requestBody.ActionType, err)
		api.InternalError(c, err.Error())
		return
	}

	c.JSON(actionResp.StatusCode, models.APIResponse[any]{Success: actionResp.StatusCode < 400, Message: string(body)})
}
