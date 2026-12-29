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
)

// needsWebDriverAgent reports whether an iOS device has to run WebDriverAgent. Remote
// control always goes through CoreDevice HID, so only two things still need it:
//
//   - Appium drives iOS only through WebDriverAgent, so a provider that sets up
//     Appium servers always needs it.
//   - The MJPEG stream is produced by WebDriverAgent.
func needsWebDriverAgent(setupAppiumServers bool, streamType models.StreamingType) bool {
	return setupAppiumServers || streamType == models.MJPEGStreamTypeId
}

// UsesWebDriverAgent reports whether WebDriverAgent is installed and run on this device.
func (d *IOSDevice) UsesWebDriverAgent() bool {
	return needsWebDriverAgent(config.ProviderConfig.SetupAppiumServers, d.DBDevice.StreamType)
}

// webDriverAgentSetupProblem returns why a device cannot be set up with the given
// WebDriverAgent situation, or an empty string when it can. The text ends up in the
// provider log as the device reset reason, so it says what to change.
func webDriverAgentSetupProblem(needsWDA bool, wdaAvailable bool) string {
	if needsWDA && !wdaAvailable {
		return fmt.Sprintf("The device needs WebDriverAgent (the provider sets up Appium servers, or the device uses the `%s` stream type) but no WebDriverAgent IPA and bundle ID are assigned to the provider", models.MJPEGStreamTypeId.Description())
	}
	return ""
}

// checkWebDriverAgentRequirements fails the setup early, with a reason the admin can
// act on, when the device needs WebDriverAgent and the provider has none to install.
func (d *IOSDevice) checkWebDriverAgentRequirements() error {
	setupProblem := webDriverAgentSetupProblem(d.UsesWebDriverAgent(), config.WebDriverAgentAvailable())
	if setupProblem == "" {
		return nil
	}
	logger.ProviderLogger.LogErrorf("ios_device_setup", "Cannot set up device `%s` - %s", d.GetUDID(), setupProblem)
	d.Reset(setupProblem)
	return fmt.Errorf("device `%s` cannot be set up - %s", d.GetUDID(), setupProblem)
}
