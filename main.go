/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package main

import (
	"GADS/client/adb"
	"GADS/hub"
	"GADS/hub/mongoimport"
	"GADS/provider"
	"context"
	"embed"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var AppVersion = "development"

//go:embed resources
var resourceFiles embed.FS

func main() {
	var rootCmd = &cobra.Command{Use: "GADS"}

	// Hub Command
	var hubCmd = &cobra.Command{
		Use:   "hub",
		Short: "Run a hub component",
		Run: func(cmd *cobra.Command, args []string) {
			hub.StartHub(cmd.Flags(), AppVersion, uiFiles, resourceFiles)
		},
	}
	hubCmd.Flags().String("data-dir", "./gads-data", "Folder where the hub stores its data - configuration, logs and uploaded files")
	// The hub no longer connects to MongoDB - the flag is still accepted so the hub can
	// tell an upgrade from a fresh installation and point to the `migrate-mongo` command
	hubCmd.Flags().String("mongo-db", "", "Deprecated and ignored - the hub stores its data in the --data-dir folder. Use the `migrate-mongo` command to import data from MongoDB")
	hubCmd.Flags().String("host-address", "localhost", "The IP address of the host machine")
	hubCmd.Flags().String("port", "", "The port on which the component should run")
	hubCmd.Flags().Bool("auth", true, "Enable or disable authentication on hub endpoints, default is `true`")
	hubCmd.Flags().String("files-dir", "", "Directory where resource files will be unpacked."+
		"\nBy default app will try to use a temp dir on the host, use this flag only if you encounter issues with the temp folder."+
		"\nAlso you need to have created the folder in advance!")
	hubCmd.Flags().String("turn-username-suffix", "gads", "Suffix to append to TURN usernames (format: timestamp:suffix)")
	hubCmd.Flags().Duration("token-ttl", time.Hour, "Validity of issued authentication tokens."+
		"\nTokens are automatically renewed while they are being used, so this is effectively an inactivity timeout")
	hubCmd.Flags().Duration("max-session-age", 24*time.Hour, "Maximum total lifetime of a user session, no matter how many times its token was renewed."+
		"\nUse 0 for no limit. Tokens from the OAuth2 client credentials flow are not affected")
	rootCmd.AddCommand(hubCmd)

	// Provider Command
	var providerCmd = &cobra.Command{
		Use:   "provider",
		Short: "Run a provider component",
		Run: func(cmd *cobra.Command, args []string) {
			provider.StartProvider(cmd.Flags(), resourceFiles)
		},
	}
	providerCmd.Flags().String("nickname", "", "Nickname of the provider")
	providerCmd.Flags().String("provider-folder", ".", "The folder where logs and other data will be stored")
	providerCmd.Flags().String("log-level", "info", "The verbosity of the logs of the provider instance")
	providerCmd.Flags().String("hub", "", "The address of the GADS hub instance")
	providerCmd.Flags().String("provider-secret", "", "The secret this provider authenticates to the hub with, generated in the hub Admin > Providers page."+
		"\nCan also be supplied via the GADS_PROVIDER_SECRET environment variable, the flag takes precedence")
	// Providers no longer connect to MongoDB - the flag is accepted and ignored so existing
	// service definitions and scripts that still pass it keep starting
	providerCmd.Flags().String("mongo-db", "", "Deprecated and ignored - providers no longer connect to MongoDB")
	providerCmd.Flags().MarkDeprecated("mongo-db", "providers no longer connect to MongoDB, remove the flag") //nolint:errcheck
	providerCmd.Flags().String("turn-username-suffix", "gads", "Suffix to append to TURN usernames (format: timestamp:suffix)")
	providerCmd.Flags().Bool("use-ios-pair-cache", false, "Cache iOS pair records on disk to skip Trust dialog on reconnect (for unsupervised devices)")
	rootCmd.AddCommand(providerCmd)

	// ADB Tunnel Command
	var adbTunnelCmd = &cobra.Command{
		Use:   "adb-tunnel",
		Short: "Connect to a remote Android device via ADB tunnel through the hub",
		Run: func(cmd *cobra.Command, args []string) {
			adb.Start(cmd.Flags())
		},
	}
	adbTunnelCmd.Flags().String("hub", "", "Hub URL (e.g. http://localhost:10000)")
	adbTunnelCmd.Flags().String("udid", "", "Device UDID to tunnel")
	adbTunnelCmd.Flags().String("username", "", "GADS username")
	adbTunnelCmd.Flags().String("password", "", "GADS password")
	adbTunnelCmd.Flags().Int("port", 0, "Local port to listen on (0 = auto)")
	adbTunnelCmd.MarkFlagRequired("hub")
	adbTunnelCmd.MarkFlagRequired("udid")
	adbTunnelCmd.MarkFlagRequired("username")
	adbTunnelCmd.MarkFlagRequired("password")
	rootCmd.AddCommand(adbTunnelCmd)

	// Migrate from MongoDB Command
	var migrateMongoCmd = &cobra.Command{
		Use:   "migrate-mongo",
		Short: "Import the configuration and files of a MongoDB based GADS installation into the hub data folder",
		Long: "Import the configuration and uploaded files of a GADS installation that stored its data in MongoDB into the hub data folder." +
			"\nRun it once when upgrading, with the hub stopped. Logs are not imported.",
		Run: func(cmd *cobra.Command, args []string) {
			mongoAddress, _ := cmd.Flags().GetString("mongo-db")
			dataDir, _ := cmd.Flags().GetString("data-dir")
			dryRun, _ := cmd.Flags().GetBool("dry-run")
			force, _ := cmd.Flags().GetBool("force")

			// The required-flag check only sees that the flag was passed, not that it has a value
			if strings.TrimSpace(mongoAddress) == "" {
				fmt.Fprintln(os.Stderr, "Import failed: --mongo-db must be the address of the MongoDB instance to import from, e.g. --mongo-db=localhost:27017")
				os.Exit(1)
			}

			err := mongoimport.Run(context.Background(), mongoimport.Options{
				MongoAddress: mongoAddress,
				DataDir:      dataDir,
				DryRun:       dryRun,
				Force:        force,
				Output:       os.Stdout,
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, "Import failed: %s\n", err)
				os.Exit(1)
			}
		},
	}
	// No default on purpose: this is a one-time copy of production data, and guessing
	// the source could import a different MongoDB that happens to answer on localhost
	migrateMongoCmd.Flags().String("mongo-db", "", "Required. The address of the MongoDB instance to import from, e.g. localhost:27017")
	migrateMongoCmd.MarkFlagRequired("mongo-db") //nolint:errcheck
	migrateMongoCmd.Flags().String("data-dir", "./gads-data", "The hub data folder to import into - pass the same folder to the hub with --data-dir")
	migrateMongoCmd.Flags().Bool("dry-run", false, "Only show what would be imported, write nothing")
	migrateMongoCmd.Flags().Bool("force", false, "Replace the configuration and files already present in the data folder. Existing logs are kept")
	rootCmd.AddCommand(migrateMongoCmd)

	var versionCmd = &cobra.Command{
		Use:   "version",
		Short: "Print the application version",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Println(AppVersion)
		},
	}
	rootCmd.AddCommand(versionCmd)

	// Execute the root command
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
