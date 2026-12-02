/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Type "Bearer" followed by a space and JWT token.

package hub

import (
	"GADS/common/db"
	"GADS/common/models"

	"GADS/docs"
	"GADS/hub/auth"
	"GADS/hub/config"
	"GADS/hub/devices"
	"GADS/hub/router"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"log/slog"

	"github.com/spf13/pflag"
)

func StartHub(flags *pflag.FlagSet, appVersion string, uiFiles fs.FS, resourceFiles embed.FS) {
	port, _ := flags.GetString("port")
	if port == "" {
		slog.Error("Please provide a port on which the hub instance should run through the --port flag, e.g. --port=10000")
		os.Exit(1)
	}
	hostAddress, _ := flags.GetString("host-address")
	fmt.Printf("Running hub version `%s`\n", appVersion)
	fmt.Printf("UI accessible on http://%s:%v. You can change the address and port with the --host-address and --port flags\n", hostAddress, port)

	dataDir, _ := flags.GetString("data-dir")
	fmt.Printf("Storing data in `%s`. You can change the folder with the --data-dir flag\n", dataDir)

	// The hub stores its data in the data folder and no longer connects to MongoDB.
	// Someone still passing --mongo-db is upgrading from a MongoDB based version: starting
	// with an empty data folder would silently look like all configuration was lost
	if flags.Changed("mongo-db") {
		if !db.Exists(dataDir) {
			slog.Error(fmt.Sprintf("The hub no longer uses MongoDB and the data folder `%s` holds no data yet. "+
				"Import your existing data first with `GADS migrate-mongo --mongo-db=<address> --data-dir=%s`, "+
				"or remove the --mongo-db flag to start with a fresh installation", dataDir, dataDir))
			os.Exit(1)
		}
		slog.Warn("The --mongo-db flag is deprecated and ignored - the hub stores its data in the --data-dir folder, remove the flag")
	}

	authEnabled, _ := flags.GetBool("auth")
	fmt.Printf("Auth enabled: %v. You can enable/disable authentication on hub endpoints with the --auth flag\n", authEnabled)

	// Every request slides a session forward, so the TTL acts as an inactivity
	// timeout and the max session age as the hard limit on a user session
	tokenTTL, _ := flags.GetDuration("token-ttl")
	maxSessionAge, _ := flags.GetDuration("max-session-age")
	auth.SetTokenLifetimes(tokenTTL, maxSessionAge)
	if authEnabled {
		fmt.Printf("Authentication sessions expire after %s without being used. You can change this with the --token-ttl flag\n", auth.TokenTTL())
		if auth.MaxSessionAge() > 0 {
			fmt.Printf("User sessions have to authenticate again after %s no matter how much they are used. You can change this with the --max-session-age flag\n", auth.MaxSessionAge())
		} else {
			fmt.Println("User sessions have no absolute lifetime limit - they live on as long as they keep being used")
		}
		fmt.Println("Sessions are kept in memory - restarting the hub ends all of them and everyone has to authenticate again")
	}

	turnUsernameSuffix, _ := flags.GetString("turn-username-suffix")
	fmt.Printf("TURN username suffix: %s. You can change it with the --turn-username-suffix flag\n", turnUsernameSuffix)

	fmt.Println("Default admin username is `admin`")
	fmt.Println("Default admin password is `password` unless you've changed it")

	filesDir, _ := flags.GetString("files-dir")
	osTempDir := os.TempDir()
	var filesTempDir string
	// If a specific folder is provided, unpack the UI files there
	if filesDir != "" {
		_, err := os.Stat(filesDir)
		if err != nil {
			if os.IsNotExist(err) {
				slog.Error(fmt.Sprintf("The provided files-dir `%s` does not exist - %s", filesDir, err))
				os.Exit(1)
			}
			slog.Error(fmt.Sprintf("Could not check if the provided files-dir `%s` exists - %s", filesDir, err))
			os.Exit(1)
		}
		filesTempDir = filesDir
	} else {
		// If no folder is specified, use a temporary directory on the host
		filesTempDir = osTempDir
	}

	hubConfig := models.HubConfig{
		HostAddress:        hostAddress,
		Port:               port,
		DataDir:            dataDir,
		OSTempDir:          osTempDir,
		FilesTempDir:       filesTempDir,
		OS:                 runtime.GOOS,
		AuthEnabled:        authEnabled,
		TURNUsernameSuffix: turnUsernameSuffix,
	}

	// Set the global config for other hub packages to use
	config.GlobalHubConfig = &hubConfig

	if err := db.InitStore(dataDir); err != nil {
		slog.Error(fmt.Sprintf("Failed to open the data folder `%s` - %s", dataDir, err))
		os.Exit(1)
	}
	defer db.GlobalStore.Close()
	router.InitGridStore(db.GlobalStore)

	// Update existing devices with new stream type property
	err := db.GlobalStore.EnsureDevicesHaveStreamType()
	if err != nil {
		fmt.Println("Failed updating device stream types " + err.Error())
	}

	// Initialize the secret key cache
	secretStore := auth.NewSecretStore(db.GlobalStore.SQL())
	err = auth.InitSecretCache(secretStore, 5*time.Minute)
	if err != nil {
		slog.Error(fmt.Sprintf("Failed to initialize secret key cache: %v", err))
		os.Exit(1)
	}

	devices.InitHubDevicesData()
	// Start a goroutine that keeps the in-memory devices in step with the registered devices
	go devices.GetLatestDBDevices()
	// Start a goroutine that tells providers to re-fetch their configuration when it changes
	go router.WatchProviderConfigChanges(db.GlobalStore)
	// Start a goroutine to clean hanging grid sessions
	go router.UpdateExpiredGridSessions()
	// Start a goroutine to drop authentication sessions nobody uses anymore
	go auth.SweepExpiredSessions()

	err = db.GlobalStore.AddAdminUserIfMissing()
	if err != nil {
		slog.Error(fmt.Sprintf("Failed adding admin user on start - %s", err))
		os.Exit(1)
	}

	_, err = db.GlobalStore.GetGlobalStreamSettings()
	if err != nil {
		slog.Error(fmt.Sprintf("Failed to get/update global stream settings - %s", err))
		os.Exit(1)
	}

	// Get the default tenant
	defaultTenant, err := db.GlobalStore.GetOrCreateDefaultTenant()
	if err != nil {
		slog.Error(fmt.Sprintf("Failed to get default tenant - %s", err))
		os.Exit(1)
	}

	// Check if the default workspace exists
	defaultWorkspace, err := db.GlobalStore.GetDefaultWorkspace()
	if err != nil {
		// Create default workspace if none exist
		defaultWorkspace = models.Workspace{
			Name:        "Default Workspace",
			Description: "This is the default workspace.",
			IsDefault:   true,
			Tenant:      defaultTenant,
		}
		err := db.GlobalStore.AddWorkspace(&defaultWorkspace)
		if err != nil {
			slog.Error(fmt.Sprintf("Failed to create default workspace - %s", err))
			os.Exit(1)
		}
	} else if defaultWorkspace.Tenant == "" {
		// Update existing default workspace to have tenant if missing
		defaultWorkspace.Tenant = defaultTenant
		err := db.GlobalStore.UpdateWorkspace(&defaultWorkspace)
		if err != nil {
			slog.Info(fmt.Sprintf("Failed to update default workspace with tenant - %s", err))
		}
	}

	// Associate users to default workspace if needed
	users, _ := db.GlobalStore.GetUsers()
	for _, user := range users {
		// Skip admin users as they have access to all workspaces
		if user.Role == "admin" {
			continue
		}

		// If user has no workspaces at all then associate them with default workspace
		if len(user.WorkspaceIDs) == 0 {
			err := db.GlobalStore.UpdateUserWorkspaces(user.Username, []string{defaultWorkspace.ID})
			if err != nil {
				slog.Info(fmt.Sprintf("Failed to associate user %s with default workspace - %s", user.Username, err))
				continue
			}
		}
	}

	// Associate devices to default workspace if needed
	devices, _ := db.GlobalStore.GetDevices()
	for _, device := range devices {
		// If device has no workspace at all associate with the default workspace
		if device.WorkspaceID == "" {
			device.WorkspaceID = defaultWorkspace.ID
			err := db.GlobalStore.AddOrUpdateDevice(&device)
			if err != nil {
				slog.Info(fmt.Sprintf("Failed to associate device %s with default workspace - %s", device.UDID, err))
				continue
			}
		} else {
			// If device has a workspace but it does not exist (for example it was default but default was deleted)
			// Then associate them with default workspace
			_, err := db.GlobalStore.GetWorkspaceByID(device.WorkspaceID)
			if errors.Is(err, db.ErrNotFound) {
				device.WorkspaceID = defaultWorkspace.ID
				err := db.GlobalStore.AddOrUpdateDevice(&device)
				if err != nil {
					slog.Info(fmt.Sprintf("Failed to associate device %s with default workspace - %s", device.UDID, err))
					continue
				}
			}
		}
	}

	// Update all workspaces without tenant to use default tenant
	workspaces, _ := db.GlobalStore.GetWorkspaces()
	for _, workspace := range workspaces {
		if workspace.Tenant == "" {
			workspace.Tenant = defaultTenant
			err := db.GlobalStore.UpdateWorkspace(&workspace)
			if err != nil {
				slog.Info(fmt.Sprintf("Failed to update workspace %s with default tenant - %s", workspace.Name, err))
				continue
			}
		}
	}

	err = setupResources(resourceFiles)
	if err != nil {
		slog.Error(fmt.Sprintf("Failed to unpack resource files in folder `%s` - %s", filesTempDir, err))
		os.Exit(1)
	}

	// Configure Swagger documentation
	docs.SwaggerInfo.Title = "GADS API"
	docs.SwaggerInfo.Description = "GADS API for device automation and management"
	docs.SwaggerInfo.Version = appVersion
	docs.SwaggerInfo.Host = fmt.Sprintf("%s:%s", hostAddress, port)
	docs.SwaggerInfo.BasePath = "/"
	docs.SwaggerInfo.Schemes = []string{"http", "https"}

	r := router.HandleRequests(uiFiles)

	// Start the GADS UI on the host IP address
	address := fmt.Sprintf("%s:%s", config.GlobalHubConfig.HostAddress, config.GlobalHubConfig.Port)
	//err = r.RunTLS(address, "./server.crt", "./server.key")
	err = r.Run(address)
	if err != nil {
		slog.Error(fmt.Sprintf("Gin Run failed - %s", err))
		os.Exit(1)
	}
}

func setupResources(resourceFiles embed.FS) error {
	embeddedDir := "resources"
	targetDir := filepath.Join(config.GlobalHubConfig.FilesTempDir, "resources")

	fmt.Printf("Attempting to unpack embedded resource files from `%s` to `%s`\n", embeddedDir, targetDir)

	err := os.RemoveAll(targetDir)
	if err != nil {
		return err
	}

	// Ensure the target directory exists
	if err := os.MkdirAll(targetDir, os.ModePerm); err != nil {
		return err
	}

	// Access the embedded directory as if it's the root
	fsSub, err := fs.Sub(resourceFiles, embeddedDir)
	if err != nil {
		return err
	}

	// Walk the 'virtual' root of the embedded filesystem
	err = fs.WalkDir(fsSub, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// Path here is relative to the 'virtual' root, no need to strip directories
		outputPath := filepath.Join(targetDir, path)

		if d.IsDir() {
			// Create directory
			return os.MkdirAll(outputPath, os.ModePerm)
		}

		// Read file data from the 'virtual' root
		data, err := fs.ReadFile(fsSub, path)
		if err != nil {
			return err
		}

		// Write file data
		return os.WriteFile(outputPath, data, os.ModePerm)
	})

	if err != nil {
		return err
	}

	return nil
}
