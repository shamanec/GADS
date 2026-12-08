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
	"context"
	"fmt"
	"time"

	"github.com/Masterminds/semver"

	"GADS/common/models"
	"GADS/provider/config"
	"GADS/provider/hubclient"
)

// persistDeviceFacts saves properties read from a device (OS version, screen
// dimensions) to the hub and mirrors them into the cached device configuration, which
// the device sync loop would otherwise use to overwrite the fresh values with the
// previous ones. Empty facts are unknown and change nothing.
func persistDeviceFacts(udid string, facts models.ProviderDeviceFacts) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := hubclient.Default.UpdateDeviceFacts(ctx, udid, facts); err != nil {
		return fmt.Errorf("failed to save device facts to the hub - %s", err)
	}
	config.CacheDeviceFacts(udid, facts)
	return nil
}

// applyLiveOSVersion makes the OS version just read from the device the one the
// provider works with, and saves it to the hub when it differs from the registered
// one - a device is registered without a version when it could not be read at
// discovery, and the registered version goes stale when the device OS is updated.
func (r *RuntimeState) applyLiveOSVersion(liveOSVersion string) error {
	liveSemVer, err := semver.NewVersion(liveOSVersion)
	if err != nil {
		return fmt.Errorf("OS version `%s` read from the device is not a valid version - %w", liveOSVersion, err)
	}
	r.SemVer = liveSemVer

	if r.DBDevice.OSVersion == liveOSVersion {
		return nil
	}
	r.DBDevice.OSVersion = liveOSVersion

	// Ephemeral devices have no record in the hub to update
	if r.Ephemeral {
		return nil
	}
	return persistDeviceFacts(r.DBDevice.UDID, models.ProviderDeviceFacts{OSVersion: liveOSVersion})
}

// getHubProviderDevices returns the devices registered to this provider, keyed by
// UDID, from the configuration last fetched from the hub. The hub normalizes the
// records (workspace association, removed stream types) before handing them out.
func getHubProviderDevices() map[string]*models.DBDevice {
	providerDevices := config.ProviderDevices()

	deviceDataMap := make(map[string]*models.DBDevice, len(providerDevices))
	for deviceIndex := range providerDevices {
		dbDevice := &providerDevices[deviceIndex]
		deviceDataMap[dbDevice.UDID] = dbDevice
	}

	return deviceDataMap
}
