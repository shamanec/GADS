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
	"net/url"
	"testing"
)

func TestBroadcastMJPEGURL(t *testing.T) {
	tests := []struct {
		name          string
		targetFPS     int
		jpegQuality   int
		scalingFactor int
		wantQuery     url.Values
	}{
		{"all settings", 30, 60, 50, url.Values{"fps": {"30"}, "quality": {"60"}, "scale": {"50"}}},
		{"unset settings are left to the extension", 0, 75, 0, url.Values{"quality": {"75"}}},
		{"nothing set", 0, 0, 0, url.Values{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			device := &IOSDevice{BroadcastMJPEGPort: "50123"}
			device.StreamTargetFPS = test.targetFPS
			device.StreamJpegQuality = test.jpegQuality
			device.StreamScalingFactor = test.scalingFactor

			streamURL, err := url.Parse(device.BroadcastMJPEGURL())
			if err != nil {
				t.Fatalf("BroadcastMJPEGURL() is not a valid URL - %s", err)
			}
			if streamURL.Host != "localhost:50123" || streamURL.Path != "/screen" {
				t.Fatalf("BroadcastMJPEGURL() = %s, want localhost:50123/screen", streamURL)
			}
			if streamURL.Query().Encode() != test.wantQuery.Encode() {
				t.Fatalf("query = %q, want %q", streamURL.Query().Encode(), test.wantQuery.Encode())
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
