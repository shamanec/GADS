/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package db

import (
	"GADS/common/models"
	"errors"
	"fmt"
)

func (s *Store) GetDevices() ([]models.DBDevice, error) {
	return queryRecords[models.DBDevice](s.main, `SELECT data FROM devices ORDER BY rowid`)
}

func (s *Store) GetProviderDevices(providerNickname string) ([]models.DBDevice, error) {
	return queryRecords[models.DBDevice](s.main, `SELECT data FROM devices WHERE provider = ? ORDER BY rowid`, providerNickname)
}

func (s *Store) DeleteDevice(udid string) error {
	if _, err := s.main.Exec(`DELETE FROM devices WHERE udid = ?`, udid); err != nil {
		return err
	}
	s.publish(TopicDevices, udid)
	return nil
}

func (s *Store) AddOrUpdateDevice(device *models.DBDevice) error {
	encoded, err := encodeRecord(*device)
	if err != nil {
		return err
	}
	_, err = s.main.Exec(`
		INSERT INTO devices (udid, provider, workspace_id, data) VALUES (?, ?, ?, ?)
		ON CONFLICT(udid) DO UPDATE SET provider = excluded.provider, workspace_id = excluded.workspace_id, data = excluded.data`,
		device.UDID, device.Provider, device.WorkspaceID, encoded)
	if err != nil {
		return err
	}
	s.publish(TopicDevices, device.UDID)
	return nil
}

// UpdateDeviceScreenSize persists only the screen dimensions detected by the provider.
// A full record upsert would also rewrite configuration fields owned by the hub
// (audio settings, usage, stream type) with the provider's possibly stale in-memory copy.
func (s *Store) UpdateDeviceScreenSize(udid, screenWidth, screenHeight string) error {
	err := modifyRecord(s.main,
		`SELECT data FROM devices WHERE udid = ?`,
		`UPDATE devices SET data = ? WHERE udid = ?`,
		func(device *models.DBDevice) {
			device.ScreenWidth = screenWidth
			device.ScreenHeight = screenHeight
		}, udid)
	// Updating a device that is not registered changes nothing, it is not a failure
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	s.publish(TopicDevices, udid)
	return nil
}

// GetDeviceStreamSettings returns the stream settings saved for a device, or ErrNotFound
// when the device uses the global ones.
func (s *Store) GetDeviceStreamSettings(udid string) (models.DeviceStreamSettings, error) {
	return queryRecord[models.DeviceStreamSettings](s.main, `SELECT data FROM device_stream_settings WHERE udid = ?`, udid)
}

func (s *Store) UpdateDeviceStreamSettings(udid string, settings models.DeviceStreamSettings) error {
	encoded, err := encodeRecord(settings)
	if err != nil {
		return err
	}
	_, err = s.main.Exec(`
		INSERT INTO device_stream_settings (udid, data) VALUES (?, ?)
		ON CONFLICT(udid) DO UPDATE SET data = excluded.data`, udid, encoded)
	if err != nil {
		return err
	}
	s.publish(TopicSettings, udid)
	return nil
}

// EnsureDevicesHaveStreamType updates devices registered by older GADS versions to the
// current stream type structure.
func (s *Store) EnsureDevicesHaveStreamType() error {
	dbDevices, err := s.GetDevices()
	if err != nil {
		return fmt.Errorf("EnsureDevicesHaveStreamType: Could not get devices from DB - %s", err)
	}

	for deviceIndex := range dbDevices {
		dbDevice := &dbDevices[deviceIndex]

		switch {
		case dbDevice.StreamType == "":
			if dbDevice.OS == "android" && dbDevice.UseWebRTCVideo {
				// The device was previously set to use WebRTC video
				dbDevice.StreamType = models.AndroidWebRTCGadsH264StreamType.ID
			} else if dbDevice.OS == "android" || dbDevice.OS == "ios" {
				dbDevice.StreamType = models.MJPEGStreamType.ID
			}
		case dbDevice.StreamType == models.AndroidWebRTCGetStreamStreamTypeId:
			// The GetStream WebRTC integration was removed - migrate the device to GADS H264 WebRTC
			dbDevice.StreamType = models.AndroidWebRTCGadsH264StreamType.ID
		default:
			// The device already has a current stream type
			continue
		}

		fmt.Printf("Updating stream type for device `%s`\n", dbDevice.UDID)
		if err := s.AddOrUpdateDevice(dbDevice); err != nil {
			fmt.Printf("Failed updating stream type for device `%s`\n", dbDevice.UDID)
		}
	}

	return nil
}
