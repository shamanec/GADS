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
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"GADS/provider/logger"
)

// The GADS iOS app (App Store) hosts the ReplayKit broadcast extension that serves
// the H.264 and the MJPEG streams. The provider does not install it - users install
// it beforehand.
const (
	gadsIOSAppBundleID = "com.shamanec.gads"
	// Device port of the HTTP server the app runs while it is in the foreground
	gadsIOSAppDevicePort = "7777"
	// Device port the broadcast extension serves the raw H.264 stream on
	gadsIOSBroadcastStreamDevicePort = "8765"
	// Device port the broadcast extension serves app audio on, as PCM framed like the H.264 stream
	gadsIOSBroadcastAudioDevicePort = "8766"
	// Device port the broadcast extension serves the MJPEG stream on, at `/screen`
	gadsIOSBroadcastMJPEGDevicePort = "7778"
	// Process name of the broadcast extension, used to lift its memory limit
	gadsIOSBroadcastProcessName = "GADSBroadcast"
)

// The system broadcast sheet cannot be inspected from outside, so the provider taps
// where its "Start Broadcast" button is. The sheet is a card centered on the screen
// with a fixed layout: a 96pt header, a 52pt row for the GADS app and a 52pt start
// button row, which puts the button center 74pt below the screen center. The other
// offsets are fallbacks still inside or right next to that row, tried only if the
// first tap did not start the broadcast.
var broadcastStartButtonOffsetsPoints = []float64{74, 62, 86}

// Once the broadcast runs the sheet is hidden by tapping outside of it. The sheet
// is centered and about 200pt tall, so a point at 90% of the screen height is in
// the empty area below it on every screen size, and above the home indicator.
const broadcastSheetDismissTapHeightRatio = 0.9

const (
	// How long the app server gets to come up after the app is launched
	gadsIOSAppStartTimeout = 10 * time.Second
	// The broadcast sheet animates in before its button can be tapped
	broadcastSheetAnimationDelay = 1500 * time.Millisecond
	// ReplayKit counts down 3 seconds after the tap before the broadcast starts
	broadcastStartTimeout = 7 * time.Second
)

var gadsIOSAppHTTPClient = &http.Client{Timeout: 5 * time.Second}

// gadsIOSAppBroadcastState is the part of the app's `/health` and `/broadcast`
// responses the provider cares about.
type gadsIOSAppBroadcastState struct {
	Broadcasting bool `json:"broadcasting"`
}

// setupBroadcastStream makes sure the GADS app broadcast extension is streaming
// the device screen, starting the broadcast if it is not already running.
func (d *IOSDevice) setupBroadcastStream() error {
	if d.isBroadcastStreaming(2 * time.Second) {
		logger.ProviderLogger.LogInfof("ios_device_setup", "Broadcast is already running on device `%s`", d.GetUDID())
	} else {
		logger.ProviderLogger.LogInfof("ios_device_setup", "Starting broadcast on device `%s`", d.GetUDID())
		if err := d.startBroadcast(); err != nil {
			return fmt.Errorf("failed to start broadcast: %w", err)
		}
		logger.ProviderLogger.LogInfof("ios_device_setup", "Broadcast started on device `%s`", d.GetUDID())
	}

	if err := d.finishBroadcastSetup(); err != nil {
		return err
	}
	logger.ProviderLogger.LogInfof("ios_device_setup", "Broadcast setup complete on device `%s`", d.GetUDID())
	return nil
}

// EnsureBroadcastStreaming makes sure the broadcast extension is streaming before a
// client connects to one of its streams. iOS stops the broadcast when the device
// locks, while the device stays provisioned - in that case the broadcast is started
// again. A running broadcast is left alone, so this costs only a quick check.
func (d *IOSDevice) EnsureBroadcastStreaming() error {
	if d.isBroadcastStreaming(2 * time.Second) {
		return nil
	}

	// Restarts open and close the GADS app, serialize them with each other and with
	// file uploads. Callers that waited here re-check, the broadcast is most likely
	// running by now - starting it again would tap the sheet's stop button.
	d.gadsAppMutex.Lock()
	defer d.gadsAppMutex.Unlock()
	if d.isBroadcastStreaming(2 * time.Second) {
		return nil
	}

	logger.ProviderLogger.LogWarnf("ios_broadcast", "Broadcast is not running on device `%s`, starting it again", d.GetUDID())
	if err := d.startBroadcast(); err != nil {
		return fmt.Errorf("failed to restart the broadcast: %w", err)
	}
	if err := d.finishBroadcastSetup(); err != nil {
		return err
	}
	logger.ProviderLogger.LogInfof("ios_broadcast", "Broadcast restarted on device `%s`", d.GetUDID())
	return nil
}

// finishBroadcastSetup confirms a started broadcast delivers frames and lifts the
// extension's memory limit, which applies to each new extension process.
func (d *IOSDevice) finishBroadcastSetup() error {
	// The app reporting the broadcast as started is not enough - make sure
	// frames actually reach the provider
	if err := d.waitForBroadcastStream(); err != nil {
		return fmt.Errorf("broadcast is not streaming: %w", err)
	}
	d.disableBroadcastExtensionMemoryLimit()
	return nil
}

// startBroadcast launches the GADS app, asks it to show the system broadcast
// sheet, taps the sheet's start button and closes the app again. The broadcast
// extension keeps running on its own after the app is closed.
func (d *IOSDevice) startBroadcast() error {
	installed, err := d.isAppInstalled(gadsIOSAppBundleID)
	if err != nil {
		return fmt.Errorf("could not check if the GADS app is installed - %w", err)
	}
	if !installed {
		return fmt.Errorf("the GADS app (%s) is not installed, install it from the App Store and allow Photos access once", gadsIOSAppBundleID)
	}

	screenWidth, widthErr := strconv.ParseFloat(d.DBDevice.ScreenWidth, 64)
	screenHeight, heightErr := strconv.ParseFloat(d.DBDevice.ScreenHeight, 64)
	if widthErr != nil || heightErr != nil {
		return fmt.Errorf("device screen size `%sx%s` is not usable to locate the broadcast start button", d.DBDevice.ScreenWidth, d.DBDevice.ScreenHeight)
	}

	// The app is only needed to bring up the sheet, close it whatever the outcome
	defer func() {
		if err := d.killAppWithGoIOS(gadsIOSAppBundleID); err != nil {
			logger.ProviderLogger.LogWarnf("ios_device_setup", "Could not close the GADS app on device `%s` - %s", d.GetUDID(), err)
		}
	}()

	var lastErr error
	for _, buttonOffsetPoints := range broadcastStartButtonOffsetsPoints {
		// Always start from a fresh launch: after a missed tap it is unknown if the
		// sheet is still open, and the sheet's button stops a running broadcast
		if err := d.launchGadsIOSApp(); err != nil {
			return err
		}

		appState, err := d.gadsIOSAppBroadcastState("health")
		if err != nil {
			return err
		}
		if appState.Broadcasting {
			return nil
		}

		if err := d.presentBroadcastSheet(); err != nil {
			return err
		}
		time.Sleep(broadcastSheetAnimationDelay)

		tapX := screenWidth / 2
		tapY := screenHeight/2 + buttonOffsetPoints
		if err := d.tapScreen(tapX, tapY); err != nil {
			return fmt.Errorf("could not tap the broadcast start button - %w", err)
		}

		lastErr = waitFor(d.Context, broadcastStartTimeout, 250*time.Millisecond, "broadcast to start", func() bool {
			state, err := d.gadsIOSAppBroadcastState("broadcast")
			return err == nil && state.Broadcasting
		})
		if lastErr == nil {
			// The sheet stays on screen after the broadcast starts - tap the empty
			// area below it to hide it. Not fatal, closing the app follows anyway.
			dismissTapY := screenHeight * broadcastSheetDismissTapHeightRatio
			if err := d.tapScreen(tapX, dismissTapY); err != nil {
				logger.ProviderLogger.LogWarnf("ios_device_setup", "Could not tap to hide the broadcast sheet on device `%s` - %s", d.GetUDID(), err)
			}
			return nil
		}
		if d.Context.Err() != nil {
			return lastErr
		}
		logger.ProviderLogger.LogWarnf("ios_device_setup", "Tapping (%.1f, %.1f) did not start the broadcast on device `%s`", tapX, tapY, d.GetUDID())
	}
	return fmt.Errorf("could not start the broadcast by tapping the system sheet, start it manually from the GADS app or Control Center - %w", lastErr)
}

// launchGadsIOSApp (re)launches the GADS app and waits for its HTTP server, which
// only runs while the app is in the foreground.
func (d *IOSDevice) launchGadsIOSApp() error {
	if err := d.launchApp(gadsIOSAppBundleID, true); err != nil {
		return err
	}
	return d.waitForGadsIOSAppServer()
}

// waitForGadsIOSAppServer waits for the app's HTTP server to answer after a launch.
func (d *IOSDevice) waitForGadsIOSAppServer() error {
	return waitFor(d.Context, gadsIOSAppStartTimeout, 500*time.Millisecond, "GADS app server", func() bool {
		_, err := d.gadsIOSAppBroadcastState("health")
		return err == nil
	})
}

// gadsIOSAppBroadcastState reads the broadcast state from the app's `/health` or
// `/broadcast` endpoint.
func (d *IOSDevice) gadsIOSAppBroadcastState(endpoint string) (gadsIOSAppBroadcastState, error) {
	var state gadsIOSAppBroadcastState
	url := fmt.Sprintf("http://localhost:%s/%s", d.GadsAppPort, endpoint)
	resp, err := gadsIOSAppHTTPClient.Get(url)
	if err != nil {
		return state, fmt.Errorf("GET %s failed: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return state, fmt.Errorf("GET %s returned %d", url, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		return state, fmt.Errorf("GET %s returned an unexpected body: %w", url, err)
	}
	return state, nil
}

// presentBroadcastSheet asks the app to show the system broadcast sheet. The app
// answers 503 until its picker view is on screen, so retry briefly.
func (d *IOSDevice) presentBroadcastSheet() error {
	url := fmt.Sprintf("http://localhost:%s/broadcast/start", d.GadsAppPort)
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		resp, err := gadsIOSAppHTTPClient.Post(url, "application/json", nil)
		if err != nil {
			lastErr = fmt.Errorf("POST %s failed: %w", url, err)
		} else {
			respBody, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			lastErr = fmt.Errorf("POST %s returned %d: %s", url, resp.StatusCode, strings.TrimSpace(string(respBody)))
		}

		select {
		case <-d.Context.Done():
			return d.Context.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return lastErr
}

// tapScreen taps the screen at the given point coordinates through CoreDevice HID.
func (d *IOSDevice) tapScreen(x float64, y float64) error {
	normalizedX, normalizedY, err := d.NormalizeHIDCoordinates(x, y)
	if err != nil {
		return err
	}
	return d.HIDController().Tap(normalizedX, normalizedY)
}

// isAppInstalled reports whether a user app with the given bundle ID is installed.
func (d *IOSDevice) isAppInstalled(bundleID string) (bool, error) {
	userApps, err := d.getUserApps()
	if err != nil {
		return false, err
	}
	for _, userApp := range userApps {
		if userApp.CFBundleIdentifier() == bundleID {
			return true, nil
		}
	}
	return false, nil
}

// isBroadcastStreaming connects to the broadcast stream and reports whether data
// arrives. Receiving a byte (not just a successful connect) is the signal because
// the port forward accepts connections even when nothing listens on the device.
func (d *IOSDevice) isBroadcastStreaming(readTimeout time.Duration) bool {
	conn, err := net.DialTimeout("tcp", "localhost:"+d.StreamPort, 2*time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()

	conn.SetReadDeadline(time.Now().Add(readTimeout))
	firstByte := make([]byte, 1)
	_, err = conn.Read(firstByte)
	return err == nil
}

// waitForBroadcastStream polls the broadcast stream until data arrives, confirming
// the extension is actually streaming.
func (d *IOSDevice) waitForBroadcastStream() error {
	return waitFor(d.Context, 15*time.Second, time.Second, "broadcast stream data", func() bool {
		return d.isBroadcastStreaming(3 * time.Second)
	})
}

// disableBroadcastExtensionMemoryLimit lifts the ~50MB limit iOS puts on broadcast
// extensions. Best effort - the extension works within the limit as well.
func (d *IOSDevice) disableBroadcastExtensionMemoryLimit() {
	pid, err := d.getProcessPid(gadsIOSBroadcastProcessName)
	if err != nil {
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Failed to get pid for the GADS broadcast extension process on device `%s` - %s", d.GetUDID(), err)
		return
	}
	if err := d.disableProcessMemoryLimit(pid); err != nil {
		logger.ProviderLogger.LogErrorf("ios_device_setup", "Failed to disable memory limit for the GADS broadcast extension process on device `%s` - %s", d.GetUDID(), err)
	}
}
