/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package provider

import (
	"GADS/common/constants"
	"GADS/provider/config"
	"GADS/provider/devices"
	"GADS/provider/hubclient"
	"GADS/provider/logger"
	"GADS/provider/providerutil"
	"GADS/provider/router"
	"GADS/provider/tunnel"
	"context"
	"embed"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"

	"github.com/spf13/pflag"
)

var targetAppiumPluginVersion = "0.0.13"

func StartProvider(flags *pflag.FlagSet, resourceFiles embed.FS) {
	logLevel, _ := flags.GetString("log-level")
	nickname, _ := flags.GetString("nickname")
	providerSecret, _ := flags.GetString("provider-secret")
	providerFolder, _ := flags.GetString("provider-folder")
	hubAddress, _ := flags.GetString("hub")
	turnUsernameSuffix, _ := flags.GetString("turn-username-suffix")
	useIOSPairCache, _ := flags.GetBool("use-ios-pair-cache")

	if nickname == "" {
		log.Fatalf("Please provide valid provider instance nickname via the --nickname flag, e.g. --nickname=Provider1")
	}

	if hubAddress == "" {
		log.Fatalf("Please provide valid GADS hub instance address via the --hub flag, e.g. --hub=http://192.168.1.6:10000")
	}

	// The flag takes precedence over the environment variable
	if providerSecret == "" {
		providerSecret = os.Getenv(constants.ProviderSecretEnvVar)
	}
	if providerSecret == "" {
		log.Fatalf("Please provide the provider secret via the --provider-secret flag or the %s environment variable. "+
			"Generate one for this provider in the hub Admin > Providers page", constants.ProviderSecretEnvVar)
	}

	if providerFolder == "." {
		providerFolder = fmt.Sprintf("./%s", nickname)
	}

	fmt.Println("Preparing...")

	// Create the provider folder if needed
	err := os.MkdirAll(providerFolder, os.ModePerm)
	if err != nil {
		log.Fatalf("Failed to create provider folder `%s` - %s", providerFolder, err)
	}

	// Everything the provider persists or reads from persistent state goes through the hub
	hubclient.Default = hubclient.New(hubAddress, nickname, providerSecret)

	// Set up the provider configuration
	config.SetupConfig(nickname, providerFolder, hubAddress)
	config.ProviderConfig.OS = runtime.GOOS
	config.ProviderConfig.TURNUsernameSuffix = turnUsernameSuffix
	config.ProviderConfig.UseIOSPairCache = useIOSPairCache

	// Setup logging for the provider itself
	logger.SetupLogging(logLevel)
	// Route go-ios internal logging to per-device capture instead of the terminal
	logger.SetupGoIOSLogging()
	logger.ProviderLogger.LogInfof("provider_setup", "Starting provider `%s` for hub `%s`", nickname, config.ProviderConfig.HubAddress)

	// The provider does not listen on the network - the hub reaches it through the
	// tunnel the provider opens. The only listener is bound to loopback, for the GADS
	// Appium plugin that runs on this host. It is bound before any device is set up
	// because the Appium servers are started with its address.
	localListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatalf("Failed to start the provider local listener - %s", err)
	}
	config.SetLocalAPIURL("http://" + localListener.Addr().String())

	if config.ProviderConfig.SetupAppiumServers {
		// First we check if Appium is available at all
		logger.ProviderLogger.LogInfo("provider_setup", "Checking if Appium is installed and available on the host")
		if !providerutil.AppiumAvailable() {
			log.Fatal("Appium is not available, set it up on the host as explained in the readme")
		}

		// Then we check if the GADS Appium plugin is available on NPM at all and install it if not using the target version
		// In case it is already installed but its version is different from the target version we re-install it with the target version
		// In both cases we set a flag that we updated it on NPM so we can update it properly in the Appium plugins after
		var didUpdateAppiumPluginNPM = false
		logger.ProviderLogger.LogInfo("provider_setup", "Checking if GADS Appium plugin is installed on the host NPM")
		if !providerutil.IsAppiumPluginInstalledNPM() {
			logger.ProviderLogger.LogInfof("provider_setup", "Installing GADS Appium plugin version `%s` globally on host NPM", targetAppiumPluginVersion)
			err = providerutil.InstallAppiumPluginNPM(targetAppiumPluginVersion)
			if err != nil {
				log.Fatalf("Failed to install GADS Appium plugin version `%s` on NPM - %s", targetAppiumPluginVersion, err)
			}
			didUpdateAppiumPluginNPM = true
			logger.ProviderLogger.LogInfof("provider_setup", "Successfully installed GADS Appium plugin version `%s` globally on host NPM", targetAppiumPluginVersion)
		} else if providerutil.ShouldUpdateAppiumPluginNPM(targetAppiumPluginVersion) {
			logger.ProviderLogger.LogInfof("provider_setup", "Updating GADS Appium plugin to version `%s` globally on host NPM", targetAppiumPluginVersion)
			err = providerutil.InstallAppiumPluginNPM(targetAppiumPluginVersion)
			if err != nil {
				log.Fatalf("Failed to update GADS Appium plugin to version `%s` on NPM - %s", targetAppiumPluginVersion, err)
			}
			didUpdateAppiumPluginNPM = true
			logger.ProviderLogger.LogInfof("provider_setup", "Successfully update GADS Appium plugin to version `%s` globally on host NPM", targetAppiumPluginVersion)
		}

		// Lastly we check if the GADS plugin is installed on Appium at all and install it if not
		// In case the plugin is installed but we did an update of the version on NPM then we uninstall it from the Appium plugins and then install it again using the target version
		logger.ProviderLogger.LogInfo("provider_setup", "Checking if GADS plugin is installed on Appium")
		if !providerutil.IsAppiumPluginInstalled() {
			logger.ProviderLogger.LogInfof("provider_setup", "GADS plugin version `%s` is not installed on Appium, installing", targetAppiumPluginVersion)
			err = providerutil.InstallAppiumPlugin(targetAppiumPluginVersion)
			if err != nil {
				log.Fatalf("Failed to install GADS plugin version `%s` on Appium - %s", targetAppiumPluginVersion, err)
			}
			logger.ProviderLogger.LogInfof("provider_setup", "Successfully installed GADS plugin version `%s` on Appium", targetAppiumPluginVersion)
		} else if didUpdateAppiumPluginNPM {
			logger.ProviderLogger.LogInfof("provider_setup", "GADS plugin was updated on NPM to version `%s` and is already installed on Appium, updating for Appium", targetAppiumPluginVersion)
			logger.ProviderLogger.LogInfof("provider_setup", "Uninstalling current plugin in case GADS plugin version was downgraded or update will not work")
			err = providerutil.UninstallAppiumPlugin()
			if err != nil {
				log.Fatalf("Failed to uninstall GADS plugin on Appium - %s", err)
			}

			logger.ProviderLogger.LogInfof("provider_setup", "Installing GADS plugin version `%s` on Appium", targetAppiumPluginVersion)
			err = providerutil.InstallAppiumPlugin(targetAppiumPluginVersion)
			if err != nil {
				log.Fatalf("Failed to install GADS plugin version `%s` on Appium - %s", targetAppiumPluginVersion, err)
			}
			logger.ProviderLogger.LogInfof("provider_setup", "Successfully installed GADS plugin version `%s` on Appium", targetAppiumPluginVersion)
		}
	} else {
		logger.ProviderLogger.LogInfo("provider_setup", "Provider is not configured to set up Appium servers, skipped Appium and GADS Appium plugin checks")
	}

	// Download supervision profile file from the hub if a supervision password was supplied
	if config.ProviderConfig.SupervisionPassword != "" {
		err = config.SetupIOSSupervisionProfileFile()
		if err != nil {
			log.Fatalf("You've set up a supervision profile password but there is something wrong with providing the supervision profile file from the hub - %s", err)
		}
	}

	if config.ProviderConfig.ProvideIOS {
		err = config.SetupWebDriverAgentFile()
		if err != nil {
			log.Fatalf("Could not provide WebDriverAgent.ipa file from the hub - %s", err)
		}
		if !config.WebDriverAgentAvailable() {
			logger.ProviderLogger.LogWarn("provider_setup", "No WebDriverAgent IPA and bundle ID are assigned to the provider - iOS 18+ devices are controlled without WebDriverAgent, devices below iOS 18 will fail their setup")
		}
	}

	if config.ProviderConfig.ProvideIOS {
		// Files uploaded to iOS devices pass through this folder - clear what a
		// previous run may have left behind so they never pile up
		if err = devices.PrepareIOSUploadsDir(); err != nil {
			log.Fatalf("Failed to prepare the iOS uploads folder - %s", err)
		}
	}

	err = extractProviderResourceFiles(config.ProviderConfig.ProviderFolder, resourceFiles)
	if err != nil {
		log.Fatalf("Failed to extract embedded resource files - %s", err)
	}

	// If we want to provide Android, Android TV or Android emulator devices check if adb is available on PATH
	if config.ProviderConfig.ProvideAndroid || config.ProviderConfig.ProvideAndroidTv || config.ProviderConfig.ProvideAndroidEmulators {
		if !providerutil.AdbAvailable() {
			logger.ProviderLogger.LogError("provider", "adb is not available, you need to set up the host as explained in the readme")
			fmt.Println("adb is not available, you need to set up the host as explained in the readme")
			os.Exit(1)
		}

		// Try to remove potentially hanging ports forwarded by adb
		providerutil.RemoveAdbForwardedPorts()
	}

	config.ProviderConfig.RegularizeProviderState()

	// If we want to provide Tizen devices check if sdb is available on PATH
	if config.ProviderConfig.ProvideTizen {
		if !providerutil.SdbAvailable() {
			logger.ProviderLogger.LogError("provider", "sdb is not available, you need to set up the host as explained in the readme")
			fmt.Println("sdb is not available, you need to set up the host as explained in the readme")
			os.Exit(1)
		}
	}

	// If we want to provide WebOS devices check if ares-setup-device is available on PATH
	if config.ProviderConfig.ProvideWebOS {
		if !providerutil.AresAvailable() {
			logger.ProviderLogger.LogError("provider", "ares-setup-device is not available, you need to set up the host as explained in the readme")
			fmt.Println("ares-setup-device is not available, you need to set up the host as explained in the readme")
			os.Exit(1)
		}
	}

	// Start a goroutine that will start updating devices on provider start
	go devices.Listener()

	// Serve the Appium plugin callbacks on the loopback listener
	go func() {
		localServer := &http.Server{Handler: router.HandleLocalRequests()}
		log.Fatalf("Provider local listener stopped - %s", localServer.Serve(localListener))
	}()

	// Connect to the hub and serve the provider API through the tunnels. This keeps
	// reconnecting for as long as the provider runs and never returns.
	tunnelClient := tunnel.NewClient(hubAddress, nickname, providerSecret, router.HandleRequests(), logger.ProviderLogger)
	tunnelClient.Run(context.Background())
}

func extractProviderResourceFiles(destination string, resourceFiles embed.FS) error {
	files := []string{"gads-settings.apk", "ios-ddi/BuildManifest.plist", "ios-ddi/022-22070-046.dmg", "ios-ddi/Firmware/022-22070-046.dmg.trustcache"}
	for _, file := range files {
		data, err := resourceFiles.ReadFile("resources/" + file)
		if err != nil {
			return err
		}

		outPath := filepath.Join(destination, file)

		if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
			return err
		}

		err = os.WriteFile(outPath, data, os.ModePerm)
		if err != nil {
			return err
		}
	}
	return nil
}
