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
	"GADS/common/api"
	"GADS/common/db"
	"GADS/common/models"
	commontunnel "GADS/common/tunnel"
	"GADS/hub/config"
	"GADS/hub/devices"
	"GADS/hub/tunnel"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Observing a device means watching its screen without controlling it. An observer
// reaches only the provider's stream endpoints, never takes or refreshes the device
// lock and never counts as activity on it - so watching a remote control session
// does not keep it from expiring.

// observableStreamPaths are the provider endpoints an observer may open. iOS devices
// are always observed over MJPEG - the H.264 source of their WebRTC stream serves a
// single client, so a second one would cut off whoever controls the device. Android
// sources serve any number of clients, so they are observed with their own stream type.
var observableStreamPaths = []string{
	"/android-stream-mjpeg",
	"/android-webrtc",
	"/ios-stream-mjpeg",
}

// observePermissionCheckInterval is how often an open observing stream checks that
// its user is still allowed to observe the device
var observePermissionCheckInterval = time.Second

// observeTransport carries observed streams. Unlike proxyTransport it ends a stream
// as soon as its request is cancelled - see fullyClosingConn.
var observeTransport = &http.Transport{
	DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		tunnelConn, err := tunnel.Providers.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return fullyClosingConn{Conn: tunnelConn}, nil
	},
	// Streams are long-lived and few, there is nothing to gain from reusing connections
	DisableKeepAlives:  true,
	DisableCompression: true,
}

// fullyClosingConn is a tunnel connection whose Close also ends reads. Closing a
// yamux stream only closes our sending side - reading goes on for as long as the
// provider keeps sending, which a video stream does, so cancelling the request
// alone would never end an observed stream.
type fullyClosingConn struct {
	net.Conn
}

func (conn fullyClosingConn) Close() error {
	conn.Conn.SetDeadline(time.Now()) //nolint:errcheck — the connection is going away either way
	return conn.Conn.Close()
}

// DeviceObserveHandler godoc
// @Summary      Observe a device screen
// @Description  Proxies one of the device's stream endpoints (android-stream-mjpeg, android-webrtc or ios-stream-mjpeg) without taking the device lock. Admins may observe any device, other users only devices in their workspaces that they currently hold - in remote control, through an API lease or with an automation session. The stream is closed as soon as that stops being true.
// @Tags         Hub - Devices
// @Param        udid  path  string  true  "Device UDID"
// @Param        path  path  string  true  "Stream endpoint"
// @Success      200
// @Failure      403  {object}  models.ErrorResponse
// @Failure      404  {object}  models.ErrorResponse
// @Failure      422  {object}  models.ErrorResponse
// @Security     BearerAuth
// @Router       /devices/observe/{udid}/{path} [get]
func DeviceObserveHandler(c *gin.Context) {
	udid := c.Param("udid")
	streamPath := c.Param("path")

	if !slices.Contains(observableStreamPaths, streamPath) {
		api.NotFound(c, fmt.Sprintf("`%s` is not a stream that can be observed", streamPath))
		return
	}

	device, ok := devices.HubDeviceStore.Get(udid)
	if !ok {
		api.NotFound(c, fmt.Sprintf("Device with udid `%s` not found", udid))
		return
	}

	username := c.GetString("username")
	isAdmin := c.GetString("role") == "admin"
	authEnabled := config.GlobalHubConfig != nil && config.GlobalHubConfig.AuthEnabled

	// Workspace membership is checked once - it changes rarely and needs the
	// database, unlike whether the user still holds the device
	device.Mu.RLock()
	deviceWorkspaceID := device.Device.WorkspaceID
	device.Mu.RUnlock()
	if authEnabled && !isAdmin && !userHasWorkspace(username, deviceWorkspaceID) {
		api.Forbidden(c, "You can only observe devices in your workspaces")
		return
	}

	// canStillObserve is checked before the stream opens and then periodically for
	// as long as it stays open
	canStillObserve := func() bool {
		if !authEnabled || isAdmin {
			return true
		}
		device.Mu.RLock()
		defer device.Mu.RUnlock()
		return device.IsHeldBy(username)
	}
	if !canStillObserve() {
		api.Forbidden(c, "You can only observe devices you are using or running your automation on")
		return
	}

	device.Mu.RLock()
	isAvailable := device.Available
	device.Mu.RUnlock()
	if !isAvailable {
		api.ErrorResponse(c, http.StatusUnprocessableEntity, fmt.Sprintf("Device `%s` is not available", udid))
		return
	}

	observerID := uuid.NewString()
	device.Mu.Lock()
	device.AddObserver(observerID, username)
	device.Mu.Unlock()
	defer func() {
		device.Mu.Lock()
		device.RemoveObserver(observerID)
		device.Mu.Unlock()
	}()

	// Cancelling the request context ends the proxied stream - for an upgraded
	// websocket ReverseProxy closes the provider connection, for MJPEG the request
	// to the provider is aborted
	streamCtx, cancelStream := context.WithCancel(c.Request.Context())
	defer cancelStream()
	go func() {
		ticker := time.NewTicker(observePermissionCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-streamCtx.Done():
				return
			case <-ticker.C:
				if !canStillObserve() {
					cancelStream()
					return
				}
			}
		}
	}()

	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = "http"
			device.Mu.RLock()
			req.URL.Host = tunnel.HostFor(device.Device.Provider, commontunnel.ClassForPath(streamPath))
			device.Mu.RUnlock()
			req.URL.Path = "/device/" + udid + streamPath
		},
		Transport: observeTransport,
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Access-Control-Allow-Origin")
			return nil
		},
		// A stream that ends because the observer closed it or lost the right to
		// observe is not an error worth a 502 or a log line
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			if streamCtx.Err() != nil {
				return
			}
			w.WriteHeader(http.StatusBadGateway)
		},
	}

	// ReverseProxy aborts the handler with http.ErrAbortHandler when a stream it is
	// copying breaks off, which is how every cancelled MJPEG stream ends. Returning
	// normally ends the response the observer receives instead.
	defer func() {
		if recovered := recover(); recovered != nil && recovered != http.ErrAbortHandler {
			panic(recovered)
		}
	}()
	proxy.ServeHTTP(c.Writer, c.Request.WithContext(streamCtx))
}

// userHasWorkspace reports whether the user is assigned to the workspace
func userHasWorkspace(username, workspaceID string) bool {
	return slices.ContainsFunc(db.GlobalStore.GetUserWorkspaces(username), func(workspace models.Workspace) bool {
		return workspace.ID == workspaceID
	})
}
