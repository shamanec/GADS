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
	"GADS/common/models"
	"GADS/hub/auth"
	"GADS/hub/config"
	"GADS/hub/devices"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func withAuthEnabled(t *testing.T, enabled bool) {
	prev := config.GlobalHubConfig
	config.GlobalHubConfig = &models.HubConfig{AuthEnabled: enabled}
	t.Cleanup(func() { config.GlobalHubConfig = prev })
}

func withGridStore(t *testing.T, store gridStore) {
	prev := gridDB
	gridDB = store
	t.Cleanup(func() { gridDB = prev })
}

func deviceInWorkspace(udid, workspaceID string) *devices.LocalHubDevice {
	return &devices.LocalHubDevice{Device: models.DBDevice{UDID: udid, WorkspaceID: workspaceID}}
}

func TestAuthorizeDeviceWorkspace(t *testing.T) {
	userInWs1 := &fakeGridStore{
		user:       models.User{Username: "client", Role: "user"},
		workspaces: []models.Workspace{{ID: "ws1", Tenant: "default"}},
	}

	t.Run("non-admin user may use a device in an assigned workspace", func(t *testing.T) {
		withAuthEnabled(t, true)
		withGridStore(t, userInWs1)
		claims := &auth.JWTClaims{Username: "client", Role: "user", Tenant: "default"}
		assert.NoError(t, authorizeDeviceWorkspace(claims, deviceInWorkspace("d1", "ws1")))
	})

	t.Run("non-admin user is refused a device in another workspace", func(t *testing.T) {
		withAuthEnabled(t, true)
		withGridStore(t, userInWs1)
		claims := &auth.JWTClaims{Username: "client", Role: "user", Tenant: "default"}
		err := authorizeDeviceWorkspace(claims, deviceInWorkspace("d2", "ws2"))
		assert.EqualError(t, err, "device `d2` is not in any of your workspaces")
	})

	t.Run("role is read from the database, not the token", func(t *testing.T) {
		withAuthEnabled(t, true)
		withGridStore(t, userInWs1)
		// A token that still says admin (e.g. issued before a demotion) gets no extra access
		claims := &auth.JWTClaims{Username: "client", Role: "admin", Tenant: "default"}
		assert.Error(t, authorizeDeviceWorkspace(claims, deviceInWorkspace("d2", "ws2")))
	})

	t.Run("admin may use a device in any workspace of the tenant", func(t *testing.T) {
		withAuthEnabled(t, true)
		withGridStore(t, &fakeGridStore{
			user:       models.User{Username: "admin", Role: "admin"},
			workspaces: []models.Workspace{{ID: "ws1", Tenant: "default"}, {ID: "ws2", Tenant: "default"}},
		})
		claims := &auth.JWTClaims{Username: "admin", Role: "admin", Tenant: "default"}
		assert.NoError(t, authorizeDeviceWorkspace(claims, deviceInWorkspace("d2", "ws2")))
	})

	t.Run("missing claims are refused when auth is enabled", func(t *testing.T) {
		withAuthEnabled(t, true)
		withGridStore(t, userInWs1)
		assert.Error(t, authorizeDeviceWorkspace(nil, deviceInWorkspace("d1", "ws1")))
	})

	t.Run("no workspace rules when auth is disabled", func(t *testing.T) {
		withAuthEnabled(t, false)
		assert.NoError(t, authorizeDeviceWorkspace(nil, deviceInWorkspace("d2", "ws2")))
	})
}

func TestProviderProxyRequiresAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Any("/provider/:name/*path", ProviderProxyHandler)

	t.Run("requests without an admin token are refused", func(t *testing.T) {
		withAuthEnabled(t, true)
		withGridStore(t, &fakeGridStore{})
		for _, path := range []string{"/provider/p1/device/d1/appium/status", "/provider/p1/device/d1/info"} {
			w := httptest.NewRecorder()
			req, _ := http.NewRequest(http.MethodGet, path, nil)
			router.ServeHTTP(w, req)
			assert.Equal(t, http.StatusForbidden, w.Code, path)
		}
	})
}
