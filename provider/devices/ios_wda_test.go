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

	"github.com/Masterminds/semver"
)

func TestNeedsWebDriverAgent(t *testing.T) {
	tests := []struct {
		name               string
		setupAppiumServers bool
		interactionMethod  string
		wdaAvailable       bool
		osVersion          *semver.Version
		wantNeeded         bool
	}{
		{"Appium servers on iOS 18 with HID selected", true, models.InteractionMethodHID, true, semver.MustParse("18.0.0"), true},
		{"Appium servers on iOS 26 with WDA selected", true, models.InteractionMethodWDA, true, semver.MustParse("26.1.0"), true},
		{"Appium servers below iOS 18", true, models.InteractionMethodWDA, true, semver.MustParse("17.6.1"), true},
		{"Appium servers without an assigned WDA", true, models.InteractionMethodHID, false, semver.MustParse("18.0.0"), true},
		{"no Appium servers on iOS 18 with HID selected", false, models.InteractionMethodHID, true, semver.MustParse("18.0.0"), false},
		{"no Appium servers on iOS 26 with HID selected and no WDA", false, models.InteractionMethodHID, false, semver.MustParse("26.1.0"), false},
		{"no Appium servers on iOS 18 with WDA selected", false, models.InteractionMethodWDA, true, semver.MustParse("18.0.0"), true},
		{"no Appium servers on iOS 18 with nothing selected", false, "", true, semver.MustParse("18.0.0"), true},
		{"no Appium servers on iOS 18 with WDA selected but none assigned", false, models.InteractionMethodWDA, false, semver.MustParse("18.0.0"), false},
		{"no Appium servers on iOS 18 with nothing selected and no WDA", false, "", false, semver.MustParse("18.0.0"), false},
		{"no Appium servers below iOS 18 with HID selected", false, models.InteractionMethodHID, true, semver.MustParse("17.6.1"), true},
		{"no Appium servers below iOS 18 without an assigned WDA", false, models.InteractionMethodWDA, false, semver.MustParse("16.7.0"), true},
		{"no Appium servers with unknown version", false, models.InteractionMethodHID, false, nil, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			needed := needsWebDriverAgent(test.setupAppiumServers, test.interactionMethod, test.wdaAvailable, test.osVersion)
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
		streamType   models.StreamingType
		wantProblem  bool
	}{
		{"needs WebDriverAgent and has it", true, true, models.MJPEGStreamTypeId, false},
		{"needs WebDriverAgent and has none", true, false, models.MJPEGStreamTypeId, true},
		{"needs WebDriverAgent and has none on broadcast", true, false, models.IOSWebRTCBroadcastExtensionId, true},
		{"without WebDriverAgent on broadcast", false, false, models.IOSWebRTCBroadcastExtensionId, false},
		{"without WebDriverAgent on broadcast with an unused IPA", false, true, models.IOSWebRTCBroadcastExtensionId, false},
		{"without WebDriverAgent on MJPEG", false, false, models.MJPEGStreamTypeId, true},
		{"without WebDriverAgent on FFmpeg WebRTC", false, true, models.IOSWebRTCFFMpegStreamTypeId, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setupProblem := webDriverAgentSetupProblem(test.needsWDA, test.wdaAvailable, test.streamType)
			if (setupProblem != "") != test.wantProblem {
				t.Fatalf("webDriverAgentSetupProblem() = %q, want a problem = %v", setupProblem, test.wantProblem)
			}
		})
	}
}
