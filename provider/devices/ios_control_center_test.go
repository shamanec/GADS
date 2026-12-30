/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package devices

import "testing"

func TestIOSControlCenterGesture(t *testing.T) {
	tests := []struct {
		name         string
		productType  string
		screenWidth  string
		screenHeight string
		want         controlCenterGesture
	}{
		{"iPhone SE 2nd gen has a Home button", "iPhone12,8", "375", "667", bottomEdgeControlCenterGesture},
		{"iPhone SE 3rd gen has a Home button", "iPhone14,6", "375", "667", bottomEdgeControlCenterGesture},
		{"Home button size stored in landscape", "iPhone12,8", "667", "375", bottomEdgeControlCenterGesture},
		{"Face ID iPhone", "iPhone15,2", "393", "852", topRightControlCenterGesture},
		{"model newer than any list", "iPhone99,1", "402", "874", topRightControlCenterGesture},
		{"iPad with a Home button still uses the corner", "iPad12,1", "810", "1080", topRightControlCenterGesture},
		{"iPad without a Home button", "iPad13,1", "820", "1180", topRightControlCenterGesture},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := iosControlCenterGesture(test.productType, test.screenWidth, test.screenHeight)
			if err != nil {
				t.Fatalf("iosControlCenterGesture: %v", err)
			}
			if got != test.want {
				t.Fatalf("iosControlCenterGesture(%q, %s x %s) = %+v, want %+v", test.productType, test.screenWidth, test.screenHeight, got, test.want)
			}
		})
	}
}

func TestIOSControlCenterGestureRejectsUnknownScreenSize(t *testing.T) {
	if _, err := iosControlCenterGesture("iPhone12,8", "", "667"); err == nil {
		t.Fatal("expected an error for a missing screen width")
	}
	if _, err := iosControlCenterGesture("iPhone12,8", "375", "0"); err == nil {
		t.Fatal("expected an error for a zero screen height")
	}
}
