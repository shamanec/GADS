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
	"fmt"

	"GADS/common/models"
	"GADS/provider/config"
	"GADS/provider/logger"

	"github.com/Masterminds/semver"
)

// needsWebDriverAgent reports whether an iOS device has to run WebDriverAgent.
//
//   - Appium drives iOS only through WebDriverAgent, so a provider that sets up
//     Appium servers always needs it.
//   - Below iOS 18 CoreDevice HID cannot replace it for remote control. An unknown
//     iOS version is treated the same way.
//   - On iOS 18+ without Appium servers the remote control method of the device
//     decides: HID runs without WebDriverAgent, WebDriverAgent (also the default when
//     nothing is selected) runs it - but only when the provider has one to install.
//     Without an assigned WebDriverAgent the device falls back to HID instead of
//     failing its setup, so a provider without Appium servers never has to have one.
func needsWebDriverAgent(setupAppiumServers bool, interactionMethod string, wdaAvailable bool, osVersion *semver.Version) bool {
	if setupAppiumServers {
		return true
	}
	if osVersion == nil || osVersion.Major() < hidMinimumIOSMajor {
		return true
	}
	if interactionMethod == models.InteractionMethodHID {
		return false
	}
	return wdaAvailable
}

// UsesWebDriverAgent reports whether WebDriverAgent is installed and run on this device.
// When it is not, remote control goes through CoreDevice HID and go-ios only.
func (d *IOSDevice) UsesWebDriverAgent() bool {
	return needsWebDriverAgent(config.ProviderConfig.SetupAppiumServers, d.DBDevice.InteractionMethod, config.WebDriverAgentAvailable(), d.SemVer)
}

// webDriverAgentSetupProblem returns why a device cannot be set up with the given
// WebDriverAgent situation, or an empty string when it can. The text ends up in the
// provider log as the device reset reason, so it says what to change.
func webDriverAgentSetupProblem(needsWDA bool, wdaAvailable bool, streamType models.StreamingType) string {
	if needsWDA {
		if !wdaAvailable {
			return "The device needs WebDriverAgent (iOS below 18, or the provider sets up Appium servers) but no WebDriverAgent IPA and bundle ID are assigned to the provider"
		}
		return ""
	}
	// The MJPEG and FFmpeg WebRTC streams are both produced by WebDriverAgent
	if streamType != models.IOSWebRTCBroadcastExtensionId {
		return fmt.Sprintf("The device runs without WebDriverAgent, which only supports the `%s` stream type - change the device stream type", models.IOSWebRTCBroadcastExtensionId.Description())
	}
	return ""
}

// checkWebDriverAgentRequirements fails the setup early, with a reason the admin can
// act on, when the device cannot work in the WebDriverAgent mode it ends up in.
func (d *IOSDevice) checkWebDriverAgentRequirements() error {
	setupProblem := webDriverAgentSetupProblem(d.UsesWebDriverAgent(), config.WebDriverAgentAvailable(), d.DBDevice.StreamType)
	if setupProblem == "" {
		return nil
	}
	logger.ProviderLogger.LogErrorf("ios_device_setup", "Cannot set up device `%s` - %s", d.GetUDID(), setupProblem)
	d.Reset(setupProblem)
	return fmt.Errorf("device `%s` cannot be set up - %s", d.GetUDID(), setupProblem)
}
