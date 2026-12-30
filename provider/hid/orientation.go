package hid

import (
	"fmt"

	"github.com/danielpaulus/go-ios/ios"
	"github.com/danielpaulus/go-ios/ios/deviceinfo"
	"github.com/danielpaulus/go-ios/ios/golog"
	"github.com/danielpaulus/go-ios/ios/xpc"
)

// deviceControlServiceName is the RemoteXPC service that turns the simulated
// physical orientation of the device, the one devicectl `device orientation` uses.
const deviceControlServiceName = "com.apple.coredevice.devicecontrol"

const (
	orientationFeatureIdentifier = "com.apple.coredevice.feature.remote.devicecontrol.orientation"
	orientationMessageType       = "OrientationRequest"
)

// DeviceOrientation is how the device is held, named as devicecontrol names it.
// The interface only follows it when the foreground app supports that
// orientation - the home screen, for one, stays in portrait. The device keeps a
// set orientation until it is set again or physically moved, even after the
// foreground app changes.
type DeviceOrientation string

const (
	DeviceOrientationPortrait           DeviceOrientation = "portrait"
	DeviceOrientationPortraitUpsideDown DeviceOrientation = "portraitUpsideDown"
	DeviceOrientationLandscapeLeft      DeviceOrientation = "landscapeLeft"
	DeviceOrientationLandscapeRight     DeviceOrientation = "landscapeRight"
)

// SetDeviceOrientation turns the simulated physical orientation of the device
// and returns the orientation the device reports afterwards. Requires a running
// tunnel (iOS 17+).
func SetDeviceOrientation(device ios.DeviceEntry, orientation DeviceOrientation) (DeviceOrientation, error) {
	conn, err := ios.ConnectToXpcServiceTunnelIface(device, deviceControlServiceName)
	if err != nil {
		return "", fmt.Errorf("SetDeviceOrientation: failed to connect to the device control service: %w", err)
	}
	defer conn.Close()

	golog.Debug("setting device orientation", "module", logModule,
		"udid", device.Properties.SerialNumber, "orientation", orientation)
	return setDeviceOrientation(conn, orientation)
}

// setDeviceOrientation sends one orientation change request on conn and parses the reply.
func setDeviceOrientation(conn xpcConn, orientation DeviceOrientation) (DeviceOrientation, error) {
	request := map[string]interface{}{
		"featureIdentifier": orientationFeatureIdentifier,
		"messageType":       orientationMessageType,
		"payload": map[string]interface{}{
			"changeOrientation": map[string]interface{}{"_0": string(orientation)},
		},
	}
	if err := conn.Send(request, xpc.HeartbeatRequestFlag); err != nil {
		return "", fmt.Errorf("SetDeviceOrientation: failed to send the orientation request: %w", err)
	}
	reply, err := conn.ReceiveOnServerClientStream()
	if err != nil {
		return "", fmt.Errorf("SetDeviceOrientation: failed to receive the orientation reply: %w", err)
	}
	// The non-flat orientation is the last one that was not face up or face down,
	// the one the interface follows
	reportedOrientation, ok := reply["currentDeviceNonFlatOrientation"].(string)
	if !ok || reportedOrientation == "" {
		return "", fmt.Errorf("SetDeviceOrientation: unexpected orientation reply %v", reply)
	}
	return DeviceOrientation(reportedOrientation), nil
}

// DisplayRotation is the rotation of the interface on a display relative to its
// native orientation - rot0, rot90, rot180 or rot270.
type DisplayRotation string

const (
	DisplayRotation0   DisplayRotation = "rot0"
	DisplayRotation90  DisplayRotation = "rot90"
	DisplayRotation180 DisplayRotation = "rot180"
	DisplayRotation270 DisplayRotation = "rot270"
)

// IsLandscape reports whether the interface is turned sideways.
func (r DisplayRotation) IsLandscape() bool {
	return r == DisplayRotation90 || r == DisplayRotation270
}

// ReadDisplayRotation returns the current rotation of the interface on the
// built-in display. Unlike the device orientation it follows what is actually
// shown - it goes back to rot0 when the home screen is brought up on a device
// held in landscape. Requires a running tunnel (iOS 17+).
func ReadDisplayRotation(device ios.DeviceEntry) (DisplayRotation, error) {
	deviceInfoConn, err := deviceinfo.NewDeviceInfo(device)
	if err != nil {
		return "", fmt.Errorf("ReadDisplayRotation: failed to connect to the device info service: %w", err)
	}
	defer deviceInfoConn.Close()

	displayInfo, err := deviceInfoConn.GetDisplayInfo()
	if err != nil {
		return "", fmt.Errorf("ReadDisplayRotation: %w", err)
	}
	return builtInDisplayRotation(displayInfo)
}

// builtInDisplayRotation picks the built-in display from a getdisplayinfo reply
// and returns its current rotation. The reply can also list wireless displays
// (e.g. the one a screen broadcast creates), so a display marked primary wins,
// then the first one that is not external or wireless.
func builtInDisplayRotation(displayInfo map[string]interface{}) (DisplayRotation, error) {
	displays, _ := displayInfo["displays"].([]interface{})
	var fallbackDisplay map[string]interface{}
	for _, displayEntry := range displays {
		display, ok := displayEntry.(map[string]interface{})
		if !ok || isExternalDisplay(display) {
			continue
		}
		if isPrimary, _ := display["primary"].(bool); isPrimary {
			return displayRotation(display, displayInfo)
		}
		if fallbackDisplay == nil {
			fallbackDisplay = display
		}
	}
	if fallbackDisplay == nil {
		return "", fmt.Errorf("no built-in display in the display info %v", displayInfo)
	}
	return displayRotation(fallbackDisplay, displayInfo)
}

// isExternalDisplay reports whether a display entry is an external or wireless
// display rather than the device's own screen.
func isExternalDisplay(display map[string]interface{}) bool {
	if isExternal, _ := display["external"].(bool); isExternal {
		return true
	}
	displayType, _ := display["type"].(map[string]interface{})
	_, isWireless := displayType["wireless"]
	_, isExternalType := displayType["external"]
	return isWireless || isExternalType
}

func displayRotation(display map[string]interface{}, displayInfo map[string]interface{}) (DisplayRotation, error) {
	currentOrientation, _ := display["currentOrientation"].(string)
	switch rotation := DisplayRotation(currentOrientation); rotation {
	case DisplayRotation0, DisplayRotation90, DisplayRotation180, DisplayRotation270:
		return rotation, nil
	}
	return "", fmt.Errorf("unexpected display orientation %q in the display info %v", currentOrientation, displayInfo)
}
