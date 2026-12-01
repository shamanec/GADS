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
	commontunnel "GADS/common/tunnel"
	"GADS/hub/auth"
	"GADS/hub/config"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"strings"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

func HandleRequests(uiFiles fs.FS) *gin.Engine {
	// Create the router and allow all origins
	// Allow particular headers as well
	r := gin.Default()

	// Add Swagger route
	r.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))

	ginConfig := cors.DefaultConfig()
	ginConfig.AllowAllOrigins = true
	ginConfig.AllowHeaders = []string{"Authorization", "Content-Type"}
	r.Use(cors.New(ginConfig))

	// Handle UI serving only if we have UI files embedded
	var uiFS fs.FS
	if uiFiles != nil {
		subFS, err := fs.Sub(uiFiles, "hub-ui/build")
		if err != nil {
			log.Fatalf("Failed to get UI files filesystem: %v", err)
		}
		uiFS = subFS

		r.Use(func(c *gin.Context) {
			path := c.Request.URL.Path

			// Skip UI serving for swagger routes
			if strings.HasPrefix(path, "/swagger/") {
				return
			}

			if path != "/" {
				_, err := uiFS.Open(strings.TrimPrefix(path, "/"))
				if err != nil {
					return
				}
			}

			fileServer := http.FileServer(http.FS(uiFS))
			fileServer.ServeHTTP(c.Writer, c.Request)
			c.Abort()
		})
	}

	r.NoRoute(func(c *gin.Context) {
		// Unmatched /grid/* paths must get a W3C error response, not the UI fallback page
		if strings.HasPrefix(c.Request.URL.Path, "/grid/") {
			writeW3CError(c, w3cUnknownCommand(fmt.Sprintf("Unknown grid endpoint `%s`", c.Request.URL.Path)))
			return
		}

		if uiFS == nil {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}

		indexFile, err := uiFS.Open("index.html")
		if err != nil {
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}
		defer indexFile.Close()

		stat, err := indexFile.Stat()
		if err != nil {
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}

		http.ServeContent(c.Writer, c.Request, "index.html", stat.ModTime(), indexFile.(io.ReadSeeker))
	})

	authGroup := r.Group("/")
	// Unauthenticated endpoints
	authGroup.POST("/authenticate", auth.LoginHandler)
	authGroup.GET("/available-devices", AvailableDevicesSSE)
	authGroup.GET("/admin/provider/:nickname/info", ProviderInfoSSE)
	authGroup.GET("/devices/control/:udid/in-use", DeviceInUseWS)
	authGroup.POST("/devices/control/:udid/lock", LockDevice)
	authGroup.POST("/devices/control/:udid/unlock", UnlockDevice)
	authGroup.POST("/devices/control/:udid/release", ReleaseDevice)
	// OAuth2 endpoints (unauthenticated)
	authGroup.POST("/oauth/token", OAuth2TokenEndpoint)

	// Endpoints called by provider instances - authenticated with the provider
	// secret regardless of whether user authentication is enabled
	providerGroup := r.Group("/", auth.ProviderAuthMiddleware())
	providerGroup.GET(commontunnel.EndpointPath, ProviderTunnelHandler)
	providerGroup.POST("/provider-update", ProviderUpdate)
	providerGroup.GET("/provider-api/config", GetProviderBootstrap)
	providerGroup.POST("/provider-api/devices/:udid/screen-size", ProviderUpdateDeviceScreenSize)
	providerGroup.POST("/provider-api/devices/:udid/stream-settings", ProviderUpdateDeviceStreamSettings)
	providerGroup.POST("/provider-api/logs", ProviderAddLogs)
	providerGroup.GET("/provider-api/files/id/:id", ProviderDownloadFileByID)
	providerGroup.GET("/provider-api/files/name/:name", ProviderDownloadFileByName)

	// Enable authentication on the endpoints below
	if config.GlobalHubConfig.AuthEnabled {
		authGroup.Use(auth.AuthMiddleware())
	}
	// Signal providers to re-fetch their configuration after admin changes
	authGroup.Use(providerConfigVersionMiddleware())
	authGroup.GET("/user-info", auth.GetUserInfoHandler)
	authGroup.GET("/appium-logs", GetAppiumLogs)
	authGroup.GET("/automation-sessions", GetAutomationSessions)
	authGroup.GET("/health", HealthCheck)
	authGroup.POST("/logout", auth.LogoutHandler)
	authGroup.POST("/change-password", auth.ChangePasswordHandler)
	authGroup.GET("/devices/control/:udid/adb-tunnel", ADBTunnelHandler)
	authGroup.Any("/device/:udid/*path", DeviceProxyHandler)
	authGroup.Any("/provider/:name/*path", ProviderProxyHandler)
	authGroup.GET("/admin/providers", GetProviders)
	authGroup.POST("/admin/providers/add", AddProvider)
	authGroup.POST("/admin/providers/update", UpdateProvider)
	authGroup.DELETE("/admin/providers/:nickname", DeleteProvider)
	authGroup.POST("/admin/providers/:nickname/secret", RegenerateProviderSecret)
	authGroup.GET("/admin/providers/logs", GetProviderLogs)
	authGroup.POST("/admin/device", AddDevice)
	authGroup.PUT("/admin/device", UpdateDevice)
	authGroup.DELETE("/admin/device/:udid", DeleteDevice)
	authGroup.GET("/admin/devices", GetDevices)
	authGroup.POST("/admin/user", AddUser)
	authGroup.GET("/admin/users", GetUsers)
	authGroup.GET("/admin/files", GetFiles)
	authGroup.POST("/admin/files/webdriveragent", UploadWebDriverAgentFile)
	authGroup.POST("/admin/files/webdriveragent/sign", SignAndUploadWebDriverAgentFile)
	authGroup.POST("/admin/files/broadcast", UploadBroadcastFile)
	authGroup.POST("/admin/files/broadcast/sign", SignAndUploadBroadcastFile)
	authGroup.POST("/admin/files/supervision", UploadSupervisionProfile)
	authGroup.POST("/admin/files/csr", GenerateCSR)
	authGroup.DELETE("/admin/files/:id", DeleteFile)
	// Uploaded device apps (available to all authenticated users, installed via device control)
	authGroup.GET("/apps", GetApps)
	authGroup.POST("/apps", UploadApp)
	authGroup.DELETE("/apps/:id", DeleteApp)
	authGroup.PUT("/admin/user", UpdateUser)
	authGroup.DELETE("/admin/user/:nickname", DeleteUser)
	authGroup.GET("/admin/global-settings", GetGlobalStreamSettings)
	authGroup.POST("/admin/global-settings", UpdateGlobalStreamSettings)
	authGroup.GET("/admin/minio-config", GetMinioConfig)
	authGroup.POST("/admin/minio-config", UpdateMinioConfig)
	authGroup.GET("/admin/turn-config", GetTURNConfig)
	authGroup.POST("/admin/turn-config", UpdateTURNConfig)
	authGroup.GET("/ice-config", GetICEConfig)
	authGroup.GET("/admin/system-status", GetSystemStatus)
	authGroup.POST("/admin/workspaces", CreateWorkspace)
	authGroup.PUT("/admin/workspaces", UpdateWorkspace)
	authGroup.DELETE("/admin/workspaces/:id", DeleteWorkspace)
	authGroup.GET("/admin/workspaces", GetWorkspaces)
	authGroup.GET("/workspaces", GetUserWorkspaces)
	// Secret Keys endpoints
	authGroup.GET("/admin/secret-keys", GetSecretKeys)
	authGroup.POST("/admin/secret-keys", AddSecretKey)
	authGroup.PUT("/admin/secret-keys/:id", UpdateSecretKey)
	authGroup.DELETE("/admin/secret-keys/:id", DisableSecretKey)
	// Secret Keys Audit History endpoints
	authGroup.GET("/admin/secret-keys/history", GetSecretKeyHistory)
	authGroup.GET("/admin/secret-keys/history/:id", GetSecretKeyHistoryByID)
	// Client Credentials endpoints
	authGroup.POST("/client-credentials", CreateClientCredential)
	authGroup.GET("/client-credentials", ListClientCredentials)
	authGroup.GET("/client-credentials/:id", GetClientCredential)
	authGroup.PUT("/client-credentials/:id", UpdateClientCredential)
	authGroup.DELETE("/client-credentials/:id", RevokeClientCredential)
	// Custom Actions endpoints
	authGroup.GET("/custom-actions", GetCustomActions)
	authGroup.POST("/custom-actions", CreateCustomAction)
	authGroup.PUT("/custom-actions/:id", UpdateCustomAction)
	authGroup.DELETE("/custom-actions/:id", DeleteCustomAction)
	authGroup.GET("/custom-actions/favorites", GetUserFavorites)
	authGroup.POST("/custom-actions/favorites/:id", AddUserFavorite)
	authGroup.DELETE("/custom-actions/favorites/:id", RemoveUserFavorite)

	registerGridRoutes(r.Group("/grid"))

	return r
}
