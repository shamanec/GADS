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
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
)

// Global settings are single records identified by their type.
const (
	settingsTypeStream        = "stream-settings"
	settingsTypeTURN          = "turn-config"
	settingsTypeMinio         = "minio-config"
	settingsTypeDefaultTenant = "default-tenant"
)

func getGlobalSetting[T any](s *Store, settingsType string) (T, error) {
	return queryRecord[T](s.main, `SELECT data FROM global_settings WHERE type = ?`, settingsType)
}

func setGlobalSetting[T any](s *Store, settingsType string, settings T) error {
	encoded, err := encodeRecord(settings)
	if err != nil {
		return err
	}
	_, err = s.main.Exec(`
		INSERT INTO global_settings (type, data, last_updated) VALUES (?, ?, ?)
		ON CONFLICT(type) DO UPDATE SET data = excluded.data, last_updated = excluded.last_updated`,
		settingsType, encoded, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	s.publish(TopicSettings, settingsType)
	return nil
}

func (s *Store) UpdateGlobalStreamSettings(settings models.StreamSettings) error {
	return setGlobalSetting(s, settingsTypeStream, settings)
}

// GetGlobalStreamSettings returns the stream settings applied to devices without their
// own, storing the defaults the first time it is called.
func (s *Store) GetGlobalStreamSettings() (models.StreamSettings, error) {
	streamSettings, err := getGlobalSetting[models.StreamSettings](s, settingsTypeStream)
	if errors.Is(err, ErrNotFound) {
		streamSettings = models.StreamSettings{
			TargetFPS:            15,
			JpegQuality:          75,
			ScalingFactorAndroid: 50,
			ScalingFactoriOS:     50,
		}
		return streamSettings, s.UpdateGlobalStreamSettings(streamSettings)
	}
	return streamSettings, err
}

func (s *Store) UpdateTURNConfig(config models.TURNConfig) error {
	return setGlobalSetting(s, settingsTypeTURN, config)
}

// GetTURNConfig returns the TURN relay settings, or a disabled default when none were saved.
func (s *Store) GetTURNConfig() (models.TURNConfig, error) {
	turnConfig, err := getGlobalSetting[models.TURNConfig](s, settingsTypeTURN)
	if errors.Is(err, ErrNotFound) {
		return models.TURNConfig{
			Server:       "",
			Port:         3478,
			TLSPort:      0, // TURN over TLS (turns:) is optional — 0 keeps it disabled
			SharedSecret: "",
			TTL:          3600,
			Enabled:      false,
		}, nil
	}
	return turnConfig, err
}

func (s *Store) UpdateMinioConfig(config models.MinioConfig) error {
	return setGlobalSetting(s, settingsTypeMinio, config)
}

// GetMinioConfig returns the MinIO settings, storing a disabled default the first time it is called.
func (s *Store) GetMinioConfig() (models.MinioConfig, error) {
	minioConfig, err := getGlobalSetting[models.MinioConfig](s, settingsTypeMinio)
	if errors.Is(err, ErrNotFound) {
		minioConfig = models.MinioConfig{
			Endpoint:        "localhost:9000",
			AccessKeyID:     "minioadmin",
			SecretAccessKey: "minioadmin",
			UseSSL:          false,
			Enabled:         false,
		}
		return minioConfig, s.UpdateMinioConfig(minioConfig)
	}
	return minioConfig, err
}

// GetOrCreateDefaultTenant returns the default tenant string for GADS.
// If it doesn't exist, generates a secure unique tenant and saves it.
func (s *Store) GetOrCreateDefaultTenant() (string, error) {
	tenant, err := getGlobalSetting[string](s, settingsTypeDefaultTenant)
	if err == nil {
		return tenant, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return "", fmt.Errorf("failed to get default tenant: %w", err)
	}

	// Generate secure tenant string (32 bytes = 256 bits of entropy)
	tenantBytes := make([]byte, 32)
	if _, err := rand.Read(tenantBytes); err != nil {
		return "", fmt.Errorf("failed to generate tenant: %w", err)
	}
	tenant = base64.URLEncoding.EncodeToString(tenantBytes)

	if err := s.SetDefaultTenant(tenant); err != nil {
		return "", fmt.Errorf("failed to save default tenant: %w", err)
	}
	return tenant, nil
}

// SetDefaultTenant stores the default tenant. Used when importing an existing installation,
// whose tenant must be kept because workspaces and credentials reference it.
func (s *Store) SetDefaultTenant(tenant string) error {
	return setGlobalSetting(s, settingsTypeDefaultTenant, tenant)
}
