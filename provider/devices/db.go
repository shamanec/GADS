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

	"GADS/common/models"
	"GADS/provider/config"
	"GADS/provider/hubclient"
)

// persistDeviceScreenSize saves the screen dimensions detected on a device to the hub
// and mirrors them into the cached device configuration, which the device sync loop
// would otherwise use to overwrite the fresh values with the previous ones.
func persistDeviceScreenSize(udid, screenWidth, screenHeight string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := hubclient.Default.UpdateScreenSize(ctx, udid, screenWidth, screenHeight); err != nil {
		return fmt.Errorf("failed to save device screen dimensions to the hub - %s", err)
	}
	config.CacheDeviceScreenSize(udid, screenWidth, screenHeight)
	return nil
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
