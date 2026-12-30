package router

import (
	"GADS/common/models"
	"GADS/common/utils"
	"GADS/provider/devices"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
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

// Remote control of iOS devices goes through CoreDevice HID - each control function
// below checks for an iOS device first and hands it to the HID helpers in
// ios_hid_control.go. Everything else is sent to the GADS Android app.

func deviceLock(dev devices.PlatformDevice, lock string) (*http.Response, error) {
	if iosDev, isIOSDevice := dev.(*devices.IOSDevice); isIOSDevice {
		// Lock and unlock are both a single press of the power button, which toggles the
		// screen between asleep and the lock screen
		return hidActionResponse(iosDev.HIDController().PressButton("lock"))
	}
	return androidRemoteServerRequest(dev, http.MethodPost, lock, nil)
}

func deviceTap(dev devices.PlatformDevice, x float64, y float64) (*http.Response, error) {
	if iosDev, isIOSDevice := dev.(*devices.IOSDevice); isIOSDevice {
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
	return androidRemoteServerRequestJson(dev, http.MethodPost, "tap", bytes.NewReader(actionJSON))
}

func deviceTouchAndHold(dev devices.PlatformDevice, x float64, y float64, duration float64) (*http.Response, error) {
	if iosDev, isIOSDevice := dev.(*devices.IOSDevice); isIOSDevice {
		return hidTouchAndHold(iosDev, x, y, duration)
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
	return androidRemoteServerRequestJson(dev, http.MethodPost, "touchAndHold", bytes.NewReader(actionJSON))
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

// Android - milliseconds the finger takes to travel from the start to the end point
// when the caller does not send its own value
const defaultSwipeDurationMilliseconds = 500

// deviceSwipe swipes from one point to another. A durationMilliseconds of zero or less
// selects the default - on iOS that of HID, a quick flick.
func deviceSwipe(dev devices.PlatformDevice, x, y, endX, endY, durationMilliseconds float64) (*http.Response, error) {
	if iosDev, isIOSDevice := dev.(*devices.IOSDevice); isIOSDevice {
		return hidSwipe(iosDev, x, y, endX, endY, durationMilliseconds)
	}
	if durationMilliseconds <= 0 {
		durationMilliseconds = defaultSwipeDurationMilliseconds
	}
	requestBody := struct {
		X        float64 `json:"x1"`
		Y        float64 `json:"y1"`
		EndX     float64 `json:"x2"`
		EndY     float64 `json:"y2"`
		Duration float64 `json:"duration"`
	}{
		X:        x,
		Y:        y,
		EndX:     endX,
		EndY:     endY,
		Duration: durationMilliseconds,
	}
	actionJSON, err := json.MarshalIndent(requestBody, "", "  ")
	if err != nil {
		return nil, err
	}
	return androidRemoteServerRequestJson(dev, http.MethodPost, "swipe", bytes.NewReader(actionJSON))
}

// devicePinch pinches around a point by the given scale - below 1 zooms out, above 1 zooms in.
func devicePinch(dev devices.PlatformDevice, x, y, scale float64) (*http.Response, error) {
	if iosDev, isIOSDevice := dev.(*devices.IOSDevice); isIOSDevice {
		return hidPinch(iosDev, x, y, scale)
	}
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

func deviceDoubleTap(dev devices.PlatformDevice, x, y float64) (*http.Response, error) {
	if iosDev, isIOSDevice := dev.(*devices.IOSDevice); isIOSDevice {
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
	return androidRemoteServerRequestJson(dev, http.MethodPost, "doubleTap", bytes.NewReader(actionJSON))
}

func deviceHome(dev devices.PlatformDevice) (*http.Response, error) {
	if iosDev, isIOSDevice := dev.(*devices.IOSDevice); isIOSDevice {
		return hidActionResponse(iosDev.HIDController().PressButton("home"))
	}
	return androidRemoteServerRequest(dev, http.MethodPost, "home", nil)
}

func iOSAppSwitcher(dev devices.PlatformDevice) (*http.Response, error) {
	iosDev, isIOSDevice := dev.(*devices.IOSDevice)
	if !isIOSDevice {
		return nil, fmt.Errorf("device `%s` is not an iOS device", dev.GetUDID())
	}
	return hidActionResponse(iosDev.HIDController().AppSwitcher())
}

// errControlCenterUnsupported is returned for platforms without a Control Center
// or Quick Settings panel to open.
var errControlCenterUnsupported = errors.New("Control Center is only available on iOS and Android devices")

// openControlCenter opens Control Center on iOS and the expanded Quick Settings
// panel, its Android counterpart, on Android.
func openControlCenter(dev devices.PlatformDevice) error {
	if iosDev, isIOSDevice := dev.(*devices.IOSDevice); isIOSDevice {
		return iosDev.OpenControlCenter()
	}
	if dev.GetOS() == "android" {
		cmd := exec.CommandContext(dev.GetContext(), "adb", "-s", dev.GetSerial(), "shell", "cmd", "statusbar", "expand-settings")
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("`%s` failed - %w - %s", strings.Join(cmd.Args, " "), err, strings.TrimSpace(string(output)))
		}
		return nil
	}
	return errControlCenterUnsupported
}

func androidRecents(dev devices.PlatformDevice) error {
	if dev.GetOS() == "android" {
		cmd := exec.CommandContext(dev.GetContext(), "adb", "-s", dev.GetSerial(), "shell", "input", "keyevent", "KEYCODE_APP_SWITCH")
		return cmd.Run()
	}
	return fmt.Errorf("Device is not an Android device")
}

func deviceGetClipboard(dev devices.PlatformDevice) (*http.Response, error) {
	if iosDev, isIOSDevice := dev.(*devices.IOSDevice); isIOSDevice {
		return hidGetClipboard(iosDev)
	}
	return androidRemoteServerRequest(dev, http.MethodPost, "clipboard", nil)
}

func executeTypeText(dev devices.PlatformDevice, text string) (*http.Response, error) {
	if iosDev, isIOSDevice := dev.(*devices.IOSDevice); isIOSDevice {
		return hidActionResponse(iosDev.HIDController().Type(text))
	}
	typeTextPayload := models.AppiumTypeText{
		Text: text,
	}
	typeJSON, err := json.MarshalIndent(typeTextPayload, "", "  ")
	if err != nil {
		return nil, err
	}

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
		// Optional timing - zero falls back to the default in deviceSwipe
		durationMilliseconds := utils.GetFloat(params, "duration", 0)
		return deviceSwipe(dev, x, y, endX, endY, durationMilliseconds)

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
