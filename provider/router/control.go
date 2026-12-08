package router

import (
	"GADS/common/models"
	"GADS/common/utils"
	"GADS/provider/config"
	"GADS/provider/devices"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strconv"
	"time"

	"github.com/danielpaulus/go-ios/ios/instruments"
)

var controlNetClient = &http.Client{
	Timeout: time.Second * 120,
}

func androidRemoteServerRequest(dev devices.PlatformDevice, method, endpoint string, requestBody io.Reader) (*http.Response, error) {
	andDev, ok := dev.(*devices.AndroidDevice)
	if !ok {
		return nil, fmt.Errorf("device %s is not an Android device", dev.GetUDID())
	}
	url := fmt.Sprintf("http://localhost:%s/%s", andDev.GetAndroidRemoteServerPort(), endpoint)
	dev.GetLogger().LogDebugf("androidRemoteServerRequest", "Calling `%s` for device `%s`", url, dev.GetUDID())
	req, err := http.NewRequest(method, url, requestBody)
	if err != nil {
		return nil, err
	}
	return controlNetClient.Do(req)
}

func androidRemoteServerRequestJson(dev devices.PlatformDevice, method, endpoint string, requestBody io.Reader) (*http.Response, error) {
	andDev, ok := dev.(*devices.AndroidDevice)
	if !ok {
		return nil, fmt.Errorf("device %s is not an Android device", dev.GetUDID())
	}
	url := fmt.Sprintf("http://localhost:%s/%s", andDev.GetAndroidRemoteServerPort(), endpoint)
	dev.GetLogger().LogDebugf("androidRemoteServerRequest", "Calling `%s` for device `%s`", url, dev.GetUDID())
	req, err := http.NewRequest(method, url, requestBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return controlNetClient.Do(req)
}

func appiumRequest(dev devices.PlatformDevice, method, endpoint string, requestBody io.Reader) (*http.Response, error) {
	url := fmt.Sprintf("http://localhost:%s/session/%s/%s", dev.GetAppiumPort(), dev.GetAppiumSessionID(), endpoint)
	dev.GetLogger().LogDebugf("appium_interact", "Calling `%s` for device `%s`", url, dev.GetUDID())
	req, err := http.NewRequest(method, url, requestBody)
	if err != nil {
		return nil, err
	}
	return controlNetClient.Do(req)
}

func appiumRequestNoSession(dev devices.PlatformDevice, method, endpoint string, requestBody io.Reader) (*http.Response, error) {
	url := fmt.Sprintf("http://localhost:%s/%s", dev.GetAppiumPort(), endpoint)
	dev.GetLogger().LogDebugf("appium_interact", "Calling `%s` for device `%s`", url, dev.GetUDID())
	req, err := http.NewRequest(method, url, requestBody)
	if err != nil {
		return nil, err
	}
	return controlNetClient.Do(req)
}

func wdaRequest(dev devices.PlatformDevice, method, endpoint string, requestBody io.Reader) (*http.Response, error) {
	iosDev, ok := dev.(*devices.IOSDevice)
	if !ok {
		return nil, fmt.Errorf("device %s is not an iOS device", dev.GetUDID())
	}
	url := fmt.Sprintf("http://localhost:%v/%s", iosDev.GetWDAPort(), endpoint)
	dev.GetLogger().LogDebugf("wda_interact", "Calling `%s` for device `%s`", url, dev.GetUDID())
	req, err := http.NewRequest(method, url, requestBody)
	if err != nil {
		return nil, err
	}
	return controlNetClient.Do(req)
}

func deviceLock(dev devices.PlatformDevice, lock string) (*http.Response, error) {
	if iosDev, usesHID := hidControlDevice(dev); usesHID {
		// Lock and unlock are both a single press of the power button, which toggles the
		// screen between asleep and the lock screen
		return hidActionResponse(iosDev.HIDController().PressButton("lock"))
	}
	if dev.GetOS() == "ios" {
		return wdaRequest(dev, http.MethodPost, "wda/"+lock, nil)
	} else {
		return androidRemoteServerRequest(dev, http.MethodPost, lock, nil)
	}
}

func deviceTap(dev devices.PlatformDevice, x float64, y float64) (*http.Response, error) {
	if iosDev, usesHID := hidControlDevice(dev); usesHID {
		return hidTap(iosDev, x, y)
	}
	requestBody := struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}{
		X: x,
		Y: y,
	}
	actionJSON, err := json.MarshalIndent(requestBody, "", "  ")
	if err != nil {
		return nil, err
	}

	if dev.GetOS() == "ios" {
		return wdaRequest(dev, http.MethodPost, "wda/tap", bytes.NewReader(actionJSON))
	} else {
		return androidRemoteServerRequestJson(dev, http.MethodPost, "tap", bytes.NewReader([]byte(actionJSON)))
	}
}

func deviceTouchAndHold(dev devices.PlatformDevice, x float64, y float64, duration float64) (*http.Response, error) {
	if iosDev, usesHID := hidControlDevice(dev); usesHID {
		return hidTouchAndHold(iosDev, x, y, duration)
	}
	if dev.GetOS() == "ios" {
		duration = float64(duration) / 1000
	}
	requestBody := struct {
		X        float64 `json:"x"`
		Y        float64 `json:"y"`
		Duration float64 `json:"duration"`
	}{
		X:        x,
		Y:        y,
		Duration: duration,
	}
	actionJSON, err := json.MarshalIndent(requestBody, "", "  ")
	if err != nil {
		return nil, err
	}

	if dev.GetOS() == "ios" {
		return wdaRequest(dev, http.MethodPost, "wda/touchAndHold", bytes.NewReader(actionJSON))
	} else {
		return androidRemoteServerRequestJson(dev, http.MethodPost, "touchAndHold", bytes.NewReader([]byte(actionJSON)))
	}
}

// androidScreenshot captures a screenshot from the given Android device.
// displayID is the physical display ID to pass via `screencap -d`; pass empty string
// to let screencap choose the default display (single-display devices).
func androidScreenshot(serial, displayID string) ([]byte, error) {
	args := []string{"-s", serial, "exec-out", "screencap", "-p"}
	if displayID != "" {
		args = append(args, "-d", displayID)
	}

	var out bytes.Buffer
	cmd := exec.Command("adb", args...)
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func deviceScreenshot(dev devices.PlatformDevice) (string, error) {
	if dev.GetOS() == "android" {
		andDev, ok := dev.(*devices.AndroidDevice)
		if !ok {
			return "", fmt.Errorf("device %s is not an Android device", dev.GetUDID())
		}
		imageBytes, err := androidScreenshot(andDev.GetSerial(), andDev.GetActiveDisplayID())
		if err != nil {
			return "", err
		}
		return base64.StdEncoding.EncodeToString(imageBytes), nil
	} else {
		iosDev, ok := dev.(*devices.IOSDevice)
		if !ok {
			return "", fmt.Errorf("device %s is not an iOS device", dev.GetUDID())
		}
		screenshotService, err := instruments.NewScreenshotService(iosDev.GoIOSDeviceEntry)
		if err != nil {
			return "", err
		}
		imageBytes, err := screenshotService.TakeScreenshot()
		if err != nil {
			return "", err
		}

		base64Screenshot := base64.StdEncoding.EncodeToString(imageBytes)

		return base64Screenshot, nil
	}
}

// Swipe timing used when the caller does not send its own values
const (
	// iOS - seconds the finger rests on the start point before it moves
	defaultSwipeDelaySeconds = 1
	// Android - milliseconds the finger takes to travel from the start to the end point
	defaultSwipeDurationMilliseconds = 500
)

// deviceSwipe swipes from one point to another.
// delaySeconds applies to iOS and durationMilliseconds to Android - a value of zero or less selects the default.
func deviceSwipe(dev devices.PlatformDevice, x, y, endX, endY, delaySeconds, durationMilliseconds float64) (*http.Response, error) {
	// Checked before the defaults below are applied: a HID swipe is a real finger drag
	// with its own, much shorter, default duration and no resting delay
	if iosDev, usesHID := hidControlDevice(dev); usesHID {
		return hidSwipe(iosDev, x, y, endX, endY, durationMilliseconds)
	}
	if delaySeconds <= 0 {
		delaySeconds = defaultSwipeDelaySeconds
	}
	if durationMilliseconds <= 0 {
		durationMilliseconds = defaultSwipeDurationMilliseconds
	}

	if dev.GetOS() == "ios" {
		requestBody := struct {
			X     float64 `json:"startX"`
			Y     float64 `json:"startY"`
			EndX  float64 `json:"endX"`
			EndY  float64 `json:"endY"`
			Delay float64 `json:"delay"`
		}{
			X:     x,
			Y:     y,
			EndX:  endX,
			EndY:  endY,
			Delay: delaySeconds,
		}
		actionJSON, err := json.MarshalIndent(requestBody, "", "  ")
		if err != nil {
			return nil, err
		}
		return wdaRequest(dev, http.MethodPost, "wda/swipe", bytes.NewReader(actionJSON))
	} else {
		requestBody := struct {
			X     float64 `json:"x1"`
			Y     float64 `json:"y1"`
			EndX  float64 `json:"x2"`
			EndY  float64 `json:"y2"`
			Delay float64 `json:"duration"`
		}{
			X:     x,
			Y:     y,
			EndX:  endX,
			EndY:  endY,
			Delay: durationMilliseconds,
		}
		actionJSON, err := json.MarshalIndent(requestBody, "", "  ")
		if err != nil {
			return nil, err
		}
		return androidRemoteServerRequestJson(dev, http.MethodPost, "swipe", bytes.NewReader([]byte(actionJSON)))
	}
}

func devicePinch(dev devices.PlatformDevice, x, y, scale float64) (*http.Response, error) {
	if _, usesHID := hidControlDevice(dev); usesHID {
		return nil, fmt.Errorf("pinch is not supported for iOS devices using the HID interaction method")
	}
	if dev.GetOS() == "ios" {
		requestBody := struct {
			CenterX    float64 `json:"centerX"`
			CenterY    float64 `json:"centerY"`
			StartScale float64 `json:"startScale"`
			EndScale   float64 `json:"endScale"`
			Duration   float64 `json:"duration"`
		}{
			CenterX:    x,
			CenterY:    y,
			StartScale: 1.0,
			EndScale:   scale,
			Duration:   0.5,
		}

		actionJSON, err := json.MarshalIndent(requestBody, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("failed to marshal iOS pinch payload: %w", err)
		}

		return wdaRequest(dev, http.MethodPost, "wda/pinch", bytes.NewReader(actionJSON))
	} else {
		requestBody := struct {
			CenterX   float64 `json:"centerX"`
			CenterY   float64 `json:"centerY"`
			Scale     float64 `json:"scale"`
			Duration  int     `json:"duration"`
			Direction string  `json:"direction"`
		}{
			CenterX:   x,
			CenterY:   y,
			Scale:     scale,
			Duration:  300,
			Direction: "diagonal",
		}

		actionJSON, err := json.MarshalIndent(requestBody, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("failed to marshal Android pinch payload: %w", err)
		}

		return androidRemoteServerRequestJson(dev, http.MethodPost, "pinch", bytes.NewReader(actionJSON))
	}
}

func deviceDoubleTap(dev devices.PlatformDevice, x, y float64) (*http.Response, error) {
	if iosDev, usesHID := hidControlDevice(dev); usesHID {
		return hidDoubleTap(iosDev, x, y)
	}
	requestBody := struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}{
		X: x,
		Y: y,
	}
	actionJSON, err := json.MarshalIndent(requestBody, "", "  ")
	if err != nil {
		return nil, err
	}

	if dev.GetOS() == "ios" {
		return wdaRequest(dev, http.MethodPost, "wda/doubleTap", bytes.NewReader(actionJSON))
	}

	return androidRemoteServerRequestJson(dev, http.MethodPost, "doubleTap", bytes.NewReader(actionJSON))
}

func deviceHome(dev devices.PlatformDevice) (*http.Response, error) {
	if iosDev, usesHID := hidControlDevice(dev); usesHID {
		return hidActionResponse(iosDev.HIDController().PressButton("home"))
	}
	if dev.GetOS() == "ios" {
		return wdaRequest(dev, http.MethodPost, "wda/homescreen", nil)
	} else {
		return androidRemoteServerRequest(dev, http.MethodPost, "home", nil)
	}
}

func iOSAppSwitcher(dev devices.PlatformDevice) (*http.Response, error) {
	if iosDev, usesHID := hidControlDevice(dev); usesHID {
		return hidActionResponse(iosDev.HIDController().AppSwitcher())
	}
	if dev.GetOS() == "ios" {
		w, _ := strconv.ParseFloat(dev.GetDBDevice().ScreenWidth, 64)
		h, _ := strconv.ParseFloat(dev.GetDBDevice().ScreenHeight, 64)
		body := map[string]float64{"screenWidth": w, "screenHeight": h, "duration": 1}
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader := bytes.NewReader(data)
		return wdaRequest(dev, http.MethodPost, "wda/appSwitcher", reader)
	}
	return nil, fmt.Errorf("Device is not an iOS device")
}

func androidRecents(dev devices.PlatformDevice) error {
	if dev.GetOS() == "android" {
		cmd := exec.CommandContext(dev.GetContext(), "adb", "-s", dev.GetSerial(), "shell", "input", "keyevent", "KEYCODE_APP_SWITCH")
		return cmd.Run()
	}
	return fmt.Errorf("Device is not an Android device")
}

func activateApp(dev devices.PlatformDevice, appIdentifier string) (*http.Response, error) {
	if dev.GetOS() == "ios" {
		requestBody := struct {
			BundleId string `json:"bundleId"`
		}{
			BundleId: appIdentifier,
		}

		reqJson, err := json.MarshalIndent(requestBody, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("appiumActivateApp: Failed to marshal request body json when activating app for device `%s` - %s", dev.GetUDID(), err)
		}

		return wdaRequest(dev, http.MethodPost, "wda/apps/activate", bytes.NewReader(reqJson))
	}

	return nil, fmt.Errorf("App activation available only for iOS devices")
}

func deviceGetClipboard(dev devices.PlatformDevice) (*http.Response, error) {
	if iosDev, usesHID := hidControlDevice(dev); usesHID {
		return hidGetClipboard(iosDev)
	}
	if dev.GetOS() == "ios" {
		requestBody := struct {
			ContentType string `json:"contentType"`
		}{
			ContentType: "plaintext",
		}
		reqJson, err := json.MarshalIndent(requestBody, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("appiumGetClipboard: Failed to marshal request body json when getting clipboard for device `%s` - %s", dev.GetUDID(), err)
		}

		activateAppResp, err := activateApp(dev, config.ProviderConfig.WdaBundleID)
		if err != nil {
			return activateAppResp, fmt.Errorf("appiumGetClipboard: Failed to activate app - %s", err)
		}
		defer activateAppResp.Body.Close()

		clipboardResp, err := wdaRequest(dev, http.MethodPost, "wda/getPasteboard", bytes.NewReader(reqJson))
		if err != nil {
			return clipboardResp, fmt.Errorf("appiumGetClipboard: Failed to execute Appium request for device `%s` - %s", dev.GetUDID(), err)
		}

		_, err = deviceHome(dev)
		if err != nil {
			dev.GetLogger().LogWarn("appium_interact", "appiumGetClipboard: Failed to navigate to Home/Springboard using Appium")
		}

		return clipboardResp, nil
	} else {
		return androidRemoteServerRequest(dev, http.MethodPost, "clipboard", nil)
	}
}

func executeTypeText(dev devices.PlatformDevice, text string) (*http.Response, error) {
	if iosDev, usesHID := hidControlDevice(dev); usesHID {
		return hidActionResponse(iosDev.HIDController().Type(text))
	}
	typeTextPayload := models.AppiumTypeText{
		Text: text,
	}
	typeJSON, err := json.MarshalIndent(typeTextPayload, "", "  ")
	if err != nil {
		return nil, err
	}

	if dev.GetOS() == "ios" {
		return wdaRequest(dev, http.MethodPost, "wda/type", bytes.NewBuffer(typeJSON))
	} else {
		andDev, ok := dev.(*devices.AndroidDevice)
		if !ok {
			return nil, fmt.Errorf("device %s is not an Android device", dev.GetUDID())
		}
		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://localhost:%v/type", andDev.GetAndroidIMEPort()), bytes.NewBuffer(typeJSON))
		if err != nil {
			return nil, err
		}
		return netClient.Do(req)
	}
}

func getCenterCoordinates(dev devices.PlatformDevice) (float64, float64, error) {
	device := dev.GetDBDevice()
	width, err := strconv.ParseFloat(device.ScreenWidth, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid screen width %q: %w", device.ScreenWidth, err)
	}

	height, err := strconv.ParseFloat(device.ScreenHeight, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid screen height %q: %w", device.ScreenHeight, err)
	}

	return width / 2, height / 2, nil
}

func normalizeCoordinates(dev devices.PlatformDevice, x, y float64) (float64, float64, error) {
	if x == 0 && y == 0 {
		return getCenterCoordinates(dev)
	}
	return x, y, nil
}

func executeCustomAction(dev devices.PlatformDevice, actionType string, params map[string]any) (*http.Response, error) {
	if params == nil {
		params = make(map[string]any)
	}

	switch actionType {
	case "tap":
		x := utils.GetFloat(params, "x", 0)
		y := utils.GetFloat(params, "y", 0)
		x, y, err := normalizeCoordinates(dev, x, y)
		if err != nil {
			return nil, fmt.Errorf("normalizing coordinates: %w", err)
		}
		return deviceTap(dev, x, y)

	case "double_tap":
		x := utils.GetFloat(params, "x", 0)
		y := utils.GetFloat(params, "y", 0)
		x, y, err := normalizeCoordinates(dev, x, y)
		if err != nil {
			return nil, fmt.Errorf("normalizing coordinates: %w", err)
		}
		return deviceDoubleTap(dev, x, y)

	case "swipe":
		x := utils.GetFloat(params, "x", 0)
		y := utils.GetFloat(params, "y", 0)
		endX := utils.GetFloat(params, "endX", 0)
		endY := utils.GetFloat(params, "endY", 0)
		// Optional timing - zero falls back to the defaults in deviceSwipe
		delaySeconds := utils.GetFloat(params, "delay", 0)
		durationMilliseconds := utils.GetFloat(params, "duration", 0)
		return deviceSwipe(dev, x, y, endX, endY, delaySeconds, durationMilliseconds)

	case "touch_and_hold":
		x := utils.GetFloat(params, "x", 0)
		y := utils.GetFloat(params, "y", 0)
		x, y, err := normalizeCoordinates(dev, x, y)
		if err != nil {
			return nil, fmt.Errorf("normalizing coordinates: %w", err)
		}
		duration := utils.GetFloat(params, "duration", 1000)
		return deviceTouchAndHold(dev, x, y, duration)

	case "pinch":
		x := utils.GetFloat(params, "x", 0)
		y := utils.GetFloat(params, "y", 0)
		x, y, err := normalizeCoordinates(dev, x, y)
		if err != nil {
			return nil, fmt.Errorf("normalizing coordinates: %w", err)
		}
		scale := utils.GetFloat(params, "scale", 1.0)
		return devicePinch(dev, x, y, scale)

	case "type_text":
		text := utils.GetString(params, "text", "")
		return executeTypeText(dev, text)

	case "home":
		return deviceHome(dev)

	case "lock":
		return deviceLock(dev, "lock")

	case "unlock":
		return deviceLock(dev, "unlock")

	case "pinch_in":
		x := utils.GetFloat(params, "x", 250)
		y := utils.GetFloat(params, "y", 500)
		return devicePinch(dev, x, y, 0.5)

	case "pinch_out":
		x := utils.GetFloat(params, "x", 250)
		y := utils.GetFloat(params, "y", 500)
		return devicePinch(dev, x, y, 2.0)

	default:
		return nil, fmt.Errorf("unsupported action type: %s", actionType)
	}
}
