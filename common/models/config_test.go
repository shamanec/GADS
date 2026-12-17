/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package models

import "testing"

func TestProviderValidateWebDriverAgent(t *testing.T) {
	tests := []struct {
		name      string
		provider  Provider
		wantError bool
	}{
		{"iOS and Appium with IPA and bundle ID", Provider{ProvideIOS: true, SetupAppiumServers: true, WebDriverAgentIPA: "file-id", WdaBundleID: "com.example.wda"}, false},
		{"iOS and Appium without IPA", Provider{ProvideIOS: true, SetupAppiumServers: true, WdaBundleID: "com.example.wda"}, true},
		{"iOS and Appium without bundle ID", Provider{ProvideIOS: true, SetupAppiumServers: true, WebDriverAgentIPA: "file-id"}, true},
		{"iOS and Appium with blank values", Provider{ProvideIOS: true, SetupAppiumServers: true, WebDriverAgentIPA: " ", WdaBundleID: " "}, true},
		{"iOS without Appium and without WebDriverAgent", Provider{ProvideIOS: true}, false},
		{"iOS without Appium with WebDriverAgent", Provider{ProvideIOS: true, WebDriverAgentIPA: "file-id", WdaBundleID: "com.example.wda"}, false},
		{"Appium without iOS", Provider{SetupAppiumServers: true}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.provider.ValidateWebDriverAgent()
			if (err != nil) != test.wantError {
				t.Fatalf("ValidateWebDriverAgent() error = %v, want error = %v", err, test.wantError)
			}
		})
	}
}
