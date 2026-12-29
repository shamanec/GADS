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

// GetDevice returns the registered device with the given UDID, or ErrNotFound.
func (s *Store) GetDevice(udid string) (models.DBDevice, error) {
	return queryRecord[models.DBDevice](s.main, `SELECT data FROM devices WHERE udid = ?`, udid)
}

// RegisterDeviceIfAbsent stores the device unless one with the same UDID is already
// registered, and reports whether it was stored. An existing record is never touched -
// it carries configuration set by an admin that a registration must not overwrite.
func (s *Store) RegisterDeviceIfAbsent(device *models.DBDevice) (bool, error) {
	encoded, err := encodeRecord(*device)
	if err != nil {
		return false, err
	}
	result, err := s.main.Exec(`
		INSERT INTO devices (udid, provider, workspace_id, data) VALUES (?, ?, ?, ?)
		ON CONFLICT(udid) DO NOTHING`,
		device.UDID, device.Provider, device.WorkspaceID, encoded)
	if err != nil {
		return false, err
	}
	insertedRows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if insertedRows == 0 {
		return false, nil
	}
	s.publish(TopicDevices, device.UDID)
	return true, nil
}

// SetDeviceProvider changes only the provider hosting the device, leaving the rest of
// the record alone. Returns ErrNotFound when the device is not registered.
func (s *Store) SetDeviceProvider(udid, providerNickname string) error {
	// The provider lives in both the JSON record and its own column - the column
	// is derived from the new JSON so the two cannot drift apart
	err := modifyRecord(s.main,
		`SELECT data FROM devices WHERE udid = ?1`,
		`UPDATE devices SET data = ?1, provider = json_extract(?1, '$.provider') WHERE udid = ?2`,
		func(device *models.DBDevice) {
			device.Provider = providerNickname
		}, udid)
	if err != nil {
		return err
	}
	s.publish(TopicDevices, udid)
	return nil
}

// ClearProviderFromUSBDevices removes the provider from the USB devices it hosts, so
// they are picked up by the next provider that reports them. Network devices keep
// their provider - an admin chose it and has to choose the new one.
func (s *Store) ClearProviderFromUSBDevices(providerNickname string) error {
	providerDevices, err := s.GetProviderDevices(providerNickname)
	if err != nil {
		return err
	}
	for deviceIndex := range providerDevices {
		providerDevice := &providerDevices[deviceIndex]
		if !models.IsUSBDeviceOS(providerDevice.OS) {
			continue
		}
		if err := s.SetDeviceProvider(providerDevice.UDID, ""); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// UpdateDeviceFacts persists only the properties a provider read from the device
// itself. A full record upsert would also rewrite configuration fields owned by the hub
// (audio settings, usage, stream type) with the provider's possibly stale in-memory copy.
// Empty facts are unknown and keep the stored value.
func (s *Store) UpdateDeviceFacts(udid string, facts models.ProviderDeviceFacts) error {
	factsChanged := false
	// Writes a known fact over the stored value and notes whether it differed
	applyFact := func(storedValue *string, reportedValue string) {
		if reportedValue != "" && *storedValue != reportedValue {
			*storedValue = reportedValue
			factsChanged = true
		}
	}

	err := modifyRecord(s.main,
		`SELECT data FROM devices WHERE udid = ?`,
		`UPDATE devices SET data = ? WHERE udid = ?`,
		func(device *models.DBDevice) {
			applyFact(&device.OSVersion, facts.OSVersion)
			applyFact(&device.ScreenWidth, facts.ScreenWidth)
			applyFact(&device.ScreenHeight, facts.ScreenHeight)
		}, udid)
	// Updating a device that is not registered changes nothing, it is not a failure
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// Providers report facts on every device setup - only a real change is worth
	// making every provider fetch its configuration again
	if factsChanged {
		s.publish(TopicDevices, udid)
	}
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
		case dbDevice.StreamType == models.IOSWebRTCFFMpegStreamTypeId:
			// The FFmpeg WebRTC stream was removed - migrate the device to MJPEG, which
			// comes from the same WebDriverAgent stream
			dbDevice.StreamType = models.MJPEGStreamType.ID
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
