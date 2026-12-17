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
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"GADS/common/models"
	"GADS/hub/devices"

	"github.com/gin-gonic/gin"
	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
	"github.com/stretchr/testify/require"
)

// A control session on a device whose provider went silent must be closed by the hub
// with the "device lost" close code, and the device lock must be released with it.
func TestDeviceInUseWSClosesWhenProviderGoesSilent(t *testing.T) {
	gin.SetMode(gin.TestMode)

	udid := "in-use-ws-lost-device"
	hubDevice := &devices.LocalHubDevice{
		Device:        models.DBDevice{UDID: udid},
		Connected:     true,
		ProviderState: "live",
		// The provider reported long ago, as if it was stopped
		LastUpdatedTimestamp: time.Now().Add(-time.Minute).UnixMilli(),
		LastActionTS:         time.Now().UnixMilli(),
	}
	devices.HubDeviceStore.Set(udid, hubDevice)
	t.Cleanup(func() { devices.HubDeviceStore.Delete(udid) })

	router := gin.New()
	// The session is started directly, past the token check of DeviceInUseWS
	router.GET("/devices/control/:udid/in-use", func(c *gin.Context) {
		runDeviceInUseSession(c, c.Param("udid"), "tester", "tenant", "")
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	socketURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/devices/control/" + udid + "/in-use"
	dialContext, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDial()
	conn, _, _, err := ws.Dial(dialContext, socketURL)
	require.NoError(t, err)
	defer conn.Close()

	// The hub checks the device on its ping interval, so the close frame arrives after one interval
	conn.SetReadDeadline(time.Now().Add(deviceInUsePingInterval + 5*time.Second)) //nolint:errcheck
	var closedError wsutil.ClosedError
	for {
		_, _, readErr := wsutil.ReadServerData(conn)
		if readErr == nil {
			continue
		}
		require.True(t, errors.As(readErr, &closedError), "expected a close frame, got: %v", readErr)
		break
	}
	require.Equal(t, ws.StatusCode(deviceInUseCloseCodeDeviceLost), closedError.Code)

	// A browser answers the close frame with its own. The hub must not answer that
	// with a second close frame - browsers fail the connection with code 1006 then
	// and the page never learns why the session ended. ReadServerData above already
	// sent the closing reply, so all that may follow is the end of the connection.
	nextFrameHeader, readErr := ws.ReadHeader(conn)
	require.Error(t, readErr, "the hub sent another frame after its close frame: %+v", nextFrameHeader)

	// The handler releases the lock once the connection is gone
	require.Eventually(t, func() bool {
		hubDevice.Mu.RLock()
		defer hubDevice.Mu.RUnlock()
		return !hubDevice.IsLocked()
	}, 5*time.Second, 50*time.Millisecond)
}
