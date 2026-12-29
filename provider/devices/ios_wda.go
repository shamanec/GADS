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

	"GADS/provider/config"
	"GADS/provider/logger"
)

// UsesWebDriverAgent reports whether WebDriverAgent is installed and run on this device.
// Remote control goes through CoreDevice HID and both stream types come from the
// broadcast extension, so only Appium needs it - it drives iOS through WebDriverAgent.
func (d *IOSDevice) UsesWebDriverAgent() bool {
	return config.ProviderConfig.SetupAppiumServers
}

// webDriverAgentSetupProblem returns why a device cannot be set up with the given
// WebDriverAgent situation, or an empty string when it can. The text ends up in the
// provider log as the device reset reason, so it says what to change.
func webDriverAgentSetupProblem(needsWDA bool, wdaAvailable bool) string {
	if needsWDA && !wdaAvailable {
		return "The provider sets up Appium servers, which drive iOS through WebDriverAgent, but no WebDriverAgent IPA and bundle ID are assigned to the provider"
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
