/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package router

import (
	"encoding/json"
	"testing"
	"time"

	"GADS/common/models"
	"GADS/provider/hid"
)

func TestPinchSpecFillsInWhatTheRequestLeftOut(t *testing.T) {
	testCases := []struct {
		name        string
		requestJSON string
		want        hid.PinchSpec
	}{
		{
			// A pure rotation: the middle of the screen and an unchanged finger span.
			name:        "rotation only",
			requestJSON: `{"rotation": 90}`,
			want:        hid.PinchSpec{ScreenWidth: 375, ScreenHeight: 667, CenterX: 187.5, CenterY: 333.5, Scale: 1, Rotation: 90},
		},
		{
			name:        "everything given",
			requestJSON: `{"x": 100, "y": 200, "scale": 2, "rotation": -30, "duration": 800}`,
			want: hid.PinchSpec{ScreenWidth: 375, ScreenHeight: 667, CenterX: 100, CenterY: 200, Scale: 2, Rotation: -30,
				Duration: 800 * time.Millisecond},
		},
		{
			// A point on the left or top edge is a coordinate of 0, not a missing one.
			name:        "zero coordinates are kept",
			requestJSON: `{"x": 0, "y": 0, "scale": 0.5}`,
			want:        hid.PinchSpec{ScreenWidth: 375, ScreenHeight: 667, CenterX: 0, CenterY: 0, Scale: 0.5},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			var request models.PinchData
			if err := json.Unmarshal([]byte(testCase.requestJSON), &request); err != nil {
				t.Fatal(err)
			}
			if got := pinchSpec(request, 375, 667); got != testCase.want {
				t.Errorf("spec = %+v, want %+v", got, testCase.want)
			}
		})
	}
}
