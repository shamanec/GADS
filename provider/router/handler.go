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
	"GADS/provider/config"
	"net/http/pprof"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

func HandleRequests() *gin.Engine {
	r := gin.Default()
	rConfig := cors.DefaultConfig()
	rConfig.AllowAllOrigins = true
	rConfig.AllowHeaders = []string{"Authorization", "Content-Type"}
	r.Use(cors.New(rConfig))

	r.GET("/info", GetProviderData)
	r.GET("/devices", DevicesInfo)

	pprofGroup := r.Group("/debug/pprof")
	{
		pprofGroup.GET("/", gin.WrapF(pprof.Index))
		pprofGroup.GET("/cmdline", gin.WrapF(pprof.Cmdline))
		pprofGroup.GET("/profile", gin.WrapF(pprof.Profile))
		pprofGroup.POST("/symbol", gin.WrapF(pprof.Symbol))
		pprofGroup.GET("/symbol", gin.WrapF(pprof.Symbol))
		pprofGroup.GET("/trace", gin.WrapF(pprof.Trace))
		pprofGroup.GET("/allocs", gin.WrapF(pprof.Handler("allocs").ServeHTTP))
		pprofGroup.GET("/block", gin.WrapF(pprof.Handler("block").ServeHTTP))
		pprofGroup.GET("/goroutine", gin.WrapF(pprof.Handler("goroutine").ServeHTTP))
		pprofGroup.GET("/heap", gin.WrapF(pprof.Handler("heap").ServeHTTP))
		pprofGroup.GET("/mutex", gin.WrapF(pprof.Handler("mutex").ServeHTTP))
		pprofGroup.GET("/threadcreate", gin.WrapF(pprof.Handler("threadcreate").ServeHTTP))
	}

	deviceGroup := r.Group("/device/:udid")
	deviceGroup.GET("/rotation", DeviceGetRotation)
	deviceGroup.POST("/rotation", DeviceChangeRotation)
	deviceGroup.GET("/info", DeviceInfo)
	deviceGroup.GET("/files", DeviceFiles)
	deviceGroup.POST("/files/push", PushFileToSharedStorage)
	deviceGroup.POST("/files/delete", DeleteFileFromSharedStorage)
	deviceGroup.POST("/files/pull", PullFileFromSharedStorage)
	deviceGroup.GET("/apps", DeviceInstalledApps)
	deviceGroup.GET("/health", DeviceHealth)
	deviceGroup.POST("/tap", DeviceTap)
	deviceGroup.POST("/touchAndHold", DeviceTouchAndHold)
	deviceGroup.POST("/home", DeviceHome)
	deviceGroup.POST("/recents", DeviceRecents)
	deviceGroup.POST("/lock", DeviceLock)
	deviceGroup.POST("/unlock", DeviceUnlock)
	deviceGroup.POST("/screenshot", DeviceScreenshot)
	deviceGroup.GET("/displays", DeviceGetDisplays)
	deviceGroup.POST("/display", DeviceSetActiveDisplay)
	deviceGroup.POST("/swipe", DeviceSwipe)
	deviceGroup.POST("/pinch", DevicePinch)
	deviceGroup.POST("/custom-action", DeviceExecuteCustomAction)
	deviceGroup.GET("/appiumSource", DeviceAppiumSource)
	deviceGroup.GET("/ax-tree", DeviceAXTree)
	deviceGroup.POST("/typeText", DeviceTypeText)
	deviceGroup.GET("/getClipboard", DeviceGetClipboard)
	deviceGroup.Any("/appium/*proxyPath", AppiumReverseProxy)
	deviceGroup.GET("/adb-tunnel", ADBTunnelProxy)
	deviceGroup.GET("/android-stream", AndroidStreamProxy)
	deviceGroup.GET("/android-stream-mjpeg", AndroidStreamMJPEG)
	deviceGroup.POST("/update-stream-settings", UpdateDeviceStreamSettings)
	if config.ProviderConfig.UseGadsIosStream {
		deviceGroup.GET("/ios-stream", IosStreamProxyGADS)
		deviceGroup.GET("/ios-stream-mjpeg", IOSStreamMJPEG)
	} else {
		deviceGroup.GET("/ios-stream", IosStreamProxyWDA)
		deviceGroup.GET("/ios-stream-mjpeg", IOSStreamMJPEGWda)
	}
	deviceGroup.GET("/ios-webrtc", IOSWebRTCSocket)
	deviceGroup.GET("/android-webrtc", AndroidWebRTCSocket)
	deviceGroup.GET("/ios-webrtc-broadcast", IOSBroadcastWebRTCSocket)
	deviceGroup.POST("/uninstallApp", UninstallApp)
	deviceGroup.POST("/launchApp", LaunchApp)
	deviceGroup.POST("/closeApp", CloseApp)
	deviceGroup.POST("/reset", ResetDevice)
	deviceGroup.POST("/killApp", KillApp)
	deviceGroup.POST("/installStoredApp", InstallStoredApp)

	return r
}

// HandleLocalRequests builds the router served on the provider's loopback-only
// listener. It carries just what processes on the provider host itself call: the
// callbacks of the GADS Appium plugin running inside each device's Appium server.
// Everything the hub calls is served through the tunnel by HandleRequests.
func HandleLocalRequests() *gin.Engine {
	r := gin.New()
	r.Use(gin.Recovery())

	deviceAppiumPluginGroup := r.Group("/device/:udid/appium-plugin")
	deviceAppiumPluginGroup.POST("/log", AppiumPluginLog)
	deviceAppiumPluginGroup.POST("/register", AppiumPluginRegister)
	deviceAppiumPluginGroup.POST("/session/add/:session_id", AppiumPluginAddSession)
	deviceAppiumPluginGroup.POST("/session/remove", AppiumPluginRemoveSession)
	deviceAppiumPluginGroup.POST("/ping", AppiumPluginPing)
	deviceAppiumPluginGroup.POST("/command", AppiumPluginCommand)

	return r
}
