/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package router

import (
	"GADS/hub/auth"
	"GADS/hub/config"
	"GADS/hub/devices"
	"errors"
	"fmt"
	"slices"

	"github.com/gin-gonic/gin"
)

var errUserNotFound = errors.New("user not found")

// allowedWorkspaceIDs resolves the workspaces a user may use devices from.
// It is the single source of the workspace rules for both the Appium grid and the
// device control endpoints:
//   - default tenant, non-admin user: only the workspaces assigned to the user
//   - default tenant admin, or a non-default tenant: every workspace of the tenant
func allowedWorkspaceIDs(userID, tenant string) ([]string, error) {
	var ids []string
	if tenant == "" {
		return ids, nil
	}

	defaultTenant, _ := gridDB.GetOrCreateDefaultTenant()
	if tenant == defaultTenant && userID != "" {
		dbUser, err := gridDB.GetUser(userID)
		if err != nil {
			return nil, errUserNotFound
		}
		if dbUser.Role != "admin" {
			for _, ws := range gridDB.GetUserWorkspaces(userID) {
				ids = append(ids, ws.ID)
			}
			return ids, nil
		}
	}

	allWorkspaces, _ := gridDB.GetWorkspaces()
	for _, ws := range allWorkspaces {
		if ws.Tenant == tenant {
			ids = append(ids, ws.ID)
		}
	}
	return ids, nil
}

// authorizeProviderProxy allows the raw provider API only to admins (by the role
// stored in the database) when authentication is enabled.
func authorizeProviderProxy(c *gin.Context) error {
	if config.GlobalHubConfig == nil || !config.GlobalHubConfig.AuthEnabled {
		return nil
	}
	claims, err := auth.GetClaimsFromRequest(c)
	if err != nil || claims.Username == "" {
		return errors.New("unauthorized")
	}
	user, err := gridDB.GetUser(claims.Username)
	if err != nil || user.Role != "admin" {
		return errors.New("you need admin privileges to access the provider API")
	}
	return nil
}

// authorizeDeviceWorkspace checks that the caller may use the device: the device
// must be in one of the caller's workspaces, as on the /grid surface. Without
// authentication there are no workspace rules to apply.
func authorizeDeviceWorkspace(claims *auth.JWTClaims, device *devices.LocalHubDevice) error {
	if config.GlobalHubConfig == nil || !config.GlobalHubConfig.AuthEnabled {
		return nil
	}
	if claims == nil || claims.Username == "" {
		return errors.New("unauthorized")
	}

	allowed, err := allowedWorkspaceIDs(claims.Username, claims.Tenant)
	if err != nil {
		return err
	}

	device.Mu.RLock()
	workspaceID := device.Device.WorkspaceID
	udid := device.Device.UDID
	device.Mu.RUnlock()

	if !slices.Contains(allowed, workspaceID) {
		return fmt.Errorf("device `%s` is not in any of your workspaces", udid)
	}
	return nil
}
