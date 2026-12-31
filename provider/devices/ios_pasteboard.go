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
	"sync"

	"github.com/danielpaulus/go-ios/ios"

	"GADS/common/models"
	"GADS/provider/pasteboard"
)

// pasteboardService is the subset of *pasteboard.Client used here, extracted
// so the controller can be tested without a device on the other end.
type pasteboardService interface {
	SetText(text string) error
	GetText() (string, bool, error)
	Close() error
}

// IOSPasteboardController reads and writes the general pasteboard of one iOS device
// over the CoreDevice pasteboard service. It needs the RemoteXPC tunnel (iOS 17.4+)
// and nothing else - no WebDriverAgent and no app in the foreground.
//
// The connection is opened on first use and reopened after an error. The service is
// not safe for concurrent use, so every operation is serialized under mutex.
type IOSPasteboardController struct {
	device ios.DeviceEntry
	dial   func(ios.DeviceEntry) (pasteboardService, error)

	mutex      sync.Mutex
	connection pasteboardService
}

// NewIOSPasteboardController creates a controller for the given go-ios device entry.
// The connection is opened lazily, so this never touches the device. The protocol
// diagnostics of the pasteboard client (frame layouts, never contents) go to
// deviceLogger, which may be nil.
func NewIOSPasteboardController(device ios.DeviceEntry, deviceLogger models.CustomLogger) *IOSPasteboardController {
	dial := func(device ios.DeviceEntry) (pasteboardService, error) {
		var logf pasteboard.Logf
		if deviceLogger != nil {
			logf = func(format string, args ...any) {
				deviceLogger.LogInfof("ios_pasteboard", format, args...)
			}
		}
		return pasteboard.New(device, logf)
	}
	return &IOSPasteboardController{device: device, dial: dial}
}

// Close tears down the connection. Safe to call multiple times.
func (c *IOSPasteboardController) Close() error {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.connection == nil {
		return nil
	}
	err := c.connection.Close()
	c.connection = nil
	return err
}

// SetText replaces the device general pasteboard with text.
func (c *IOSPasteboardController) SetText(text string) error {
	return c.withConnection(func(connection pasteboardService) error {
		return connection.SetText(text)
	})
}

// GetText reads the device general pasteboard. hasText is false when the pasteboard
// holds something that is not text (an image for example), which is not an error.
func (c *IOSPasteboardController) GetText() (text string, hasText bool, err error) {
	err = c.withConnection(func(connection pasteboardService) error {
		var getErr error
		text, hasText, getErr = connection.GetText()
		return getErr
	})
	return text, hasText, err
}

// withConnection runs action against the connection, dropping the connection on
// error so the next call opens a fresh one.
func (c *IOSPasteboardController) withConnection(action func(pasteboardService) error) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.connection == nil {
		connection, err := c.dial(c.device)
		if err != nil {
			return fmt.Errorf("open pasteboard service: %w", err)
		}
		c.connection = connection
	}
	if err := action(c.connection); err != nil {
		_ = c.connection.Close()
		c.connection = nil
		return err
	}
	return nil
}
