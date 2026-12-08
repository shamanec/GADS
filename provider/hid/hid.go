// Package hid injects HID input (hardware buttons, touch, and keyboard) into
// iOS 17+ devices through the device's CoreDevice HID RemoteXPC services over a
// running tunnel.
//
// Two distinct services are involved:
//   - IndigoHIDService (com.apple.coredevice.hid.indigo) drives hardware
//     buttons.
//   - UniversalHIDService drives touch and keyboard by posting raw HID reports
//     to the device's registered surfaces.
package hid

const logModule = "go-ios/hid"
