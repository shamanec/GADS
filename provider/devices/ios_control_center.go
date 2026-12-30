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
	"strconv"
	"strings"
	"time"

	"GADS/provider/hid"
)

// homeButtonMaxAspectRatio separates iPhones with a physical Home button from the
// Face ID ones by screen shape: the Home button models are 16:9 (667/375 ≈ 1.78),
// every Face ID model is around 2.16. The shape is used instead of a list of model
// codes so that models newer than the list are still told apart.
const homeButtonMaxAspectRatio = 2.0

// controlCenterPullDuration is how long the Control Center edge pull takes. A
// little slower than a content flick, like a finger pulling a sheet out.
const controlCenterPullDuration = 300 * time.Millisecond

// controlCenterGesture is an edge pull in normalized HID coordinates (0..65535
// across the display, in the portrait orientation of the device), together with
// the edge it starts on - the device reports carry it, see hid.TouchEdgeFlags.
type controlCenterGesture struct {
	edge                       hid.ScreenEdge
	startX, startY, endX, endY uint16
}

// Edge pulls that open Control Center
var (
	// iPhones with a Home button open Control Center with a swipe up from the
	// middle of the bottom edge.
	bottomEdgeControlCenterGesture = controlCenterGesture{edge: hid.EdgeBottom, startX: 32767, startY: 65535, endX: 32767, endY: 39321}
	// Face ID iPhones open it with a swipe down from the top edge right of the
	// notch, and so has every iPad since iOS 12, Home button or not.
	topRightControlCenterGesture = controlCenterGesture{edge: hid.EdgeTop, startX: 57671, startY: 0, endX: 57671, endY: 32767}
)

// iosControlCenterGesture picks the Control Center gesture for a device from its
// model code and its screen size in points.
func iosControlCenterGesture(productType, screenWidth, screenHeight string) (controlCenterGesture, error) {
	if strings.HasPrefix(productType, "iPad") {
		return topRightControlCenterGesture, nil
	}

	width, err := strconv.ParseFloat(screenWidth, 64)
	if err != nil || width <= 0 {
		return controlCenterGesture{}, fmt.Errorf("invalid screen width %q", screenWidth)
	}
	height, err := strconv.ParseFloat(screenHeight, 64)
	if err != nil || height <= 0 {
		return controlCenterGesture{}, fmt.Errorf("invalid screen height %q", screenHeight)
	}
	// The stored size can be in either orientation, compare the long side to the short one
	aspectRatio := max(width, height) / min(width, height)
	if aspectRatio < homeButtonMaxAspectRatio {
		return bottomEdgeControlCenterGesture, nil
	}
	return topRightControlCenterGesture, nil
}

// OpenControlCenter opens Control Center with the edge pull that matches the
// device: a swipe up from the bottom on iPhones with a Home button, a swipe down
// from the top-right corner on Face ID iPhones and on iPads.
func (d *IOSDevice) OpenControlCenter() error {
	gesture, err := iosControlCenterGesture(d.ProductType, d.DBDevice.ScreenWidth, d.DBDevice.ScreenHeight)
	if err != nil {
		return fmt.Errorf("choose the Control Center gesture for device `%s` - %w", d.GetUDID(), err)
	}
	return d.HIDController().EdgeSwipe(gesture.edge, gesture.startX, gesture.startY, gesture.endX, gesture.endY, controlCenterPullDuration)
}
