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
	"testing"

	"GADS/common/models"
)

func TestNeedsWebDriverAgent(t *testing.T) {
	tests := []struct {
		name               string
		setupAppiumServers bool
		streamType         models.StreamingType
		wantNeeded         bool
	}{
		{"Appium servers with the broadcast stream", true, models.IOSWebRTCBroadcastExtensionId, true},
		{"Appium servers with the MJPEG stream", true, models.MJPEGStreamTypeId, true},
		{"no Appium servers with the MJPEG stream", false, models.MJPEGStreamTypeId, true},
		{"no Appium servers with the broadcast stream", false, models.IOSWebRTCBroadcastExtensionId, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			needed := needsWebDriverAgent(test.setupAppiumServers, test.streamType)
			if needed != test.wantNeeded {
				t.Fatalf("needsWebDriverAgent() = %v, want %v", needed, test.wantNeeded)
			}
		})
	}
}

func TestWebDriverAgentSetupProblem(t *testing.T) {
	tests := []struct {
		name         string
		needsWDA     bool
		wdaAvailable bool
		wantProblem  bool
	}{
		{"needs WebDriverAgent and has it", true, true, false},
		{"needs WebDriverAgent and has none", true, false, true},
		{"without WebDriverAgent", false, false, false},
		{"without WebDriverAgent with an unused IPA", false, true, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setupProblem := webDriverAgentSetupProblem(test.needsWDA, test.wdaAvailable)
			if (setupProblem != "") != test.wantProblem {
				t.Fatalf("webDriverAgentSetupProblem() = %q, want a problem = %v", setupProblem, test.wantProblem)
			}
		})
	}
}
