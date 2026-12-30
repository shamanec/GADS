package router

import (
	"GADS/common/models"
	"GADS/provider/devices"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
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
