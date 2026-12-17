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
// Appium drives iOS only through WebDriverAgent, so a provider that sets up Appium
// servers always needs it. Without Appium servers it is needed only below iOS 18,
// where CoreDevice HID cannot replace it for remote control. An unknown iOS version
// is treated as needing it.
func needsWebDriverAgent(setupAppiumServers bool, osVersion *semver.Version) bool {
	if setupAppiumServers {
		return true
	}
	return osVersion == nil || osVersion.Major() < hidMinimumIOSMajor
}

// UsesWebDriverAgent reports whether WebDriverAgent is installed and run on this device.
// When it is not, remote control goes through CoreDevice HID and go-ios only.
func (d *IOSDevice) UsesWebDriverAgent() bool {
	return needsWebDriverAgent(config.ProviderConfig.SetupAppiumServers, d.SemVer)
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
