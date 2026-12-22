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
	"strings"
	"testing"
)

func TestAppiumCapabilitiesSuppressKillServer(t *testing.T) {
	for name, tc := range map[string]struct {
		device PlatformDevice
		want   bool
	}{
		"android":   {&AndroidDevice{}, true},
		"androidtv": {&AndroidTvDevice{}, true},
		"ios":       {&IOSDevice{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(tc.device.AppiumCapabilities())
			if err != nil {
				t.Fatal(err)
			}
			caps := string(raw)
			if tc.want && !strings.Contains(caps, `"appium:suppressKillServer":true`) {
				t.Errorf("capabilities %s lack \"appium:suppressKillServer\":true", caps)
			}
			if !tc.want && strings.Contains(caps, "suppressKillServer") {
				t.Errorf("capabilities %s must not set suppressKillServer", caps)
			}
		})
	}
}
