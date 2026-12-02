/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

// Package mongoimport copies the configuration and uploaded files of a MongoDB based
// GADS installation into the hub's data folder. It is the only part of GADS that still
// talks to MongoDB and exists for the `migrate-mongo` command - logs are not imported.
package mongoimport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/gridfs"
	"go.mongodb.org/mongo-driver/mongo/options"

	"GADS/common/db"
	"GADS/common/models"
	"GADS/hub/auth"
)

// The MongoDB database GADS kept its configuration and GridFS files in
const mongoDatabaseName = "gads"

// Options control a single import run.
type Options struct {
	// Address of the MongoDB instance, e.g. `localhost:27017`
	MongoAddress string
	// The hub data folder to import into
	DataDir string
	// Only report what would be imported, write nothing
	DryRun bool
	// Replace the configuration and files already present in the data folder
	Force bool
	// Where progress and the final report are written
	Output io.Writer
}

// importStep copies one kind of record. It returns how many records it read from
// MongoDB, so the result can be verified against what ended up in the data folder.
type importStep struct {
	// What is printed in the report
	label string
	// The MongoDB collection the records come from
	collection string
	// The table of the data folder database the records end up in
	table string
	// An optional filter selecting the records of the collection this step covers
	filter bson.M
	run    func(ctx context.Context, source *mongo.Database, store *db.Store) error
}

// The steps in dependency order - a record only references records of earlier steps.
func importSteps() []importStep {
	settingsFilter := func(settingsType string) bson.M { return bson.M{"type": settingsType} }

	return []importStep{
		{label: "Default tenant", collection: "global_settings", table: "global_settings", filter: settingsFilter("default-tenant"), run: importDefaultTenant},
		{label: "Stream settings", collection: "global_settings", table: "global_settings", filter: settingsFilter("stream-settings"), run: importStreamSettings},
		{label: "TURN config", collection: "global_settings", table: "global_settings", filter: settingsFilter("turn-config"), run: importTURNConfig},
		{label: "MinIO config", collection: "global_settings", table: "global_settings", filter: settingsFilter("minio-config"), run: importMinioConfig},
		{label: "Workspaces", collection: "workspaces", table: "workspaces", run: importWorkspaces},
		{label: "Users", collection: "users", table: "users", run: importUsers},
		{label: "Providers", collection: "providers", table: "providers", run: importProviders},
		{label: "Devices", collection: "new_devices", table: "devices", run: importDevices},
		{label: "Device stream settings", collection: "device_stream_settings", table: "device_stream_settings", run: importDeviceStreamSettings},
		{label: "Client credentials", collection: "client_credentials", table: "client_credentials", run: importClientCredentials},
		{label: "Custom actions", collection: "custom_actions", table: "custom_actions", run: importCustomActions},
		{label: "Favorite actions", collection: "user_favorite_actions", table: "user_favorite_actions", run: importFavoriteActions},
		{label: "Secret keys", collection: "secret_keys", table: "secret_keys", run: importSecretKeys},
		{label: "Secret key audit logs", collection: "secret_key_audit_logs", table: "secret_key_audit_logs", run: importSecretKeyAuditLogs},
		{label: "Files", collection: "fs.files", table: "files", run: importFiles},
	}
}

// Run imports a MongoDB based installation according to the options. It returns an
// error when the import could not run or when the imported record counts do not match
// the source.
func Run(ctx context.Context, importOptions Options) error {
	output := importOptions.Output

	connectContext, cancelConnect := context.WithTimeout(ctx, 15*time.Second)
	defer cancelConnect()
	client, err := mongo.Connect(connectContext, options.Client().ApplyURI("mongodb://"+importOptions.MongoAddress))
	if err != nil {
		return fmt.Errorf("failed to connect to MongoDB at `%s` - %w", importOptions.MongoAddress, err)
	}
	defer client.Disconnect(context.Background()) //nolint:errcheck
	if err := client.Ping(connectContext, nil); err != nil {
		return fmt.Errorf("failed to reach MongoDB at `%s` - %w", importOptions.MongoAddress, err)
	}
	source := client.Database(mongoDatabaseName)

	steps := importSteps()

	sourceCounts := make(map[string]int64, len(steps))
	for _, step := range steps {
		filter := step.filter
		if filter == nil {
			filter = bson.M{}
		}
		count, err := source.Collection(step.collection).CountDocuments(ctx, filter)
		if err != nil {
			return fmt.Errorf("failed to count %s in MongoDB - %w", step.label, err)
		}
		sourceCounts[step.label] = count
	}

	if importOptions.DryRun {
		fmt.Fprintf(output, "Dry run - nothing is written. Found in MongoDB at `%s`:\n", importOptions.MongoAddress)
		for _, step := range steps {
			fmt.Fprintf(output, "  %-24s %d\n", step.label, sourceCounts[step.label])
		}
		fmt.Fprintln(output, "Logs are not imported.")
		return nil
	}

	if db.Exists(importOptions.DataDir) {
		if !importOptions.Force {
			return fmt.Errorf("the data folder `%s` already holds GADS data - importing would mix two installations. "+
				"Use --force to replace its configuration and files with the MongoDB data", importOptions.DataDir)
		}
		if err := removeExistingConfiguration(importOptions.DataDir); err != nil {
			return err
		}
		fmt.Fprintf(output, "Removed the existing configuration and files from `%s`\n", importOptions.DataDir)
	}

	store, err := db.Open(importOptions.DataDir)
	if err != nil {
		return fmt.Errorf("failed to open the data folder `%s` - %w", importOptions.DataDir, err)
	}
	defer store.Close()

	for _, step := range steps {
		fmt.Fprintf(output, "Importing %s...\n", step.label)
		if err := step.run(ctx, source, store); err != nil {
			return fmt.Errorf("failed to import %s - %w", step.label, err)
		}
	}

	return reportImportedCounts(output, steps, sourceCounts, store)
}

// removeExistingConfiguration deletes the configuration database and the uploaded
// files of a data folder. The logs database is kept - logs are never imported, so
// there is nothing to replace them with.
func removeExistingConfiguration(dataDir string) error {
	configurationFiles := []string{"gads.db", "gads.db-wal", "gads.db-shm"}
	for _, fileName := range configurationFiles {
		err := os.Remove(filepath.Join(dataDir, fileName))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("failed to remove `%s` from the data folder - %w", fileName, err)
		}
	}
	if err := os.RemoveAll(filepath.Join(dataDir, "files")); err != nil {
		return fmt.Errorf("failed to remove the uploaded files from the data folder - %w", err)
	}
	return nil
}

// reportImportedCounts prints the source and destination record counts of every step
// and returns an error when any of them differ.
func reportImportedCounts(output io.Writer, steps []importStep, sourceCounts map[string]int64, store *db.Store) error {
	// Several steps share the `global_settings` table, so counts are compared per table
	sourceCountByTable := map[string]int64{}
	var tableOrder []string
	for _, step := range steps {
		if _, seen := sourceCountByTable[step.table]; !seen {
			tableOrder = append(tableOrder, step.table)
		}
		sourceCountByTable[step.table] += sourceCounts[step.label]
	}

	fmt.Fprintf(output, "\n%-24s %10s %10s\n", "Table", "MongoDB", "Imported")
	mismatchFound := false
	for _, table := range tableOrder {
		var importedCount int64
		// Table names come from the fixed step list above, never from input
		if err := store.SQL().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&importedCount); err != nil {
			return fmt.Errorf("failed to count the imported records of `%s` - %w", table, err)
		}

		status := ""
		if importedCount != sourceCountByTable[table] {
			status = "  <- MISMATCH"
			mismatchFound = true
		}
		fmt.Fprintf(output, "%-24s %10d %10d%s\n", table, sourceCountByTable[table], importedCount, status)
	}
	fmt.Fprintln(output, "\nLogs are not imported.")

	if mismatchFound {
		return errors.New("the imported record counts do not match MongoDB - do not use this data folder, fix the cause and run the import again with --force")
	}
	fmt.Fprintln(output, "Import finished successfully.")
	return nil
}

// forEachDocument decodes every document of a collection into T and hands it to handle.
func forEachDocument[T any](ctx context.Context, collection *mongo.Collection, filter bson.M, handle func(document T) error) error {
	if filter == nil {
		filter = bson.M{}
	}
	cursor, err := collection.Find(ctx, filter)
	if err != nil {
		return err
	}
	defer cursor.Close(ctx) //nolint:errcheck

	for cursor.Next(ctx) {
		var document T
		if err := cursor.Decode(&document); err != nil {
			return fmt.Errorf("failed to decode a document of `%s` - %w", collection.Name(), err)
		}
		if err := handle(document); err != nil {
			return err
		}
	}
	return cursor.Err()
}

// importGlobalSetting reads the settings document of the given type, if there is one,
// and hands its decoded value to save.
func importGlobalSetting[T any](ctx context.Context, source *mongo.Database, settingsType string, save func(settings T) error) error {
	type settingsDocument struct {
		Settings bson.RawValue `bson:"settings"`
	}

	return forEachDocument(ctx, source.Collection("global_settings"), bson.M{"type": settingsType}, func(document settingsDocument) error {
		var settings T
		if err := document.Settings.Unmarshal(&settings); err != nil {
			return fmt.Errorf("failed to decode the `%s` settings - %w", settingsType, err)
		}
		return save(settings)
	})
}

func importDefaultTenant(ctx context.Context, source *mongo.Database, store *db.Store) error {
	return importGlobalSetting(ctx, source, "default-tenant", store.SetDefaultTenant)
}

func importStreamSettings(ctx context.Context, source *mongo.Database, store *db.Store) error {
	return importGlobalSetting(ctx, source, "stream-settings", store.UpdateGlobalStreamSettings)
}

func importTURNConfig(ctx context.Context, source *mongo.Database, store *db.Store) error {
	return importGlobalSetting(ctx, source, "turn-config", store.UpdateTURNConfig)
}

func importMinioConfig(ctx context.Context, source *mongo.Database, store *db.Store) error {
	return importGlobalSetting(ctx, source, "minio-config", store.UpdateMinioConfig)
}

func importWorkspaces(ctx context.Context, source *mongo.Database, store *db.Store) error {
	return forEachDocument(ctx, source.Collection("workspaces"), nil, func(workspace models.Workspace) error {
		return store.AddWorkspace(&workspace)
	})
}

func importUsers(ctx context.Context, source *mongo.Database, store *db.Store) error {
	return forEachDocument(ctx, source.Collection("users"), nil, store.ImportUser)
}

func importProviders(ctx context.Context, source *mongo.Database, store *db.Store) error {
	// Decoded twice: as the model, and raw to tell a missing field from a false one
	return forEachDocument(ctx, source.Collection("providers"), nil, func(rawProvider bson.Raw) error {
		var provider models.Provider
		if err := bson.Unmarshal(rawProvider, &provider); err != nil {
			return fmt.Errorf("failed to decode a provider - %w", err)
		}

		// Providers created before the `setup_appium_servers` option existed always set
		// up Appium servers - keep that behaviour for them
		if _, err := rawProvider.LookupErr("setup_appium_servers"); err != nil {
			provider.SetupAppiumServers = true
		}

		if err := store.AddOrUpdateProvider(provider); err != nil {
			return err
		}
		return store.SetProviderSecretHash(provider.Nickname, provider.SecretHash)
	})
}

func importDevices(ctx context.Context, source *mongo.Database, store *db.Store) error {
	return forEachDocument(ctx, source.Collection("new_devices"), nil, func(device models.DBDevice) error {
		return store.AddOrUpdateDevice(&device)
	})
}

func importDeviceStreamSettings(ctx context.Context, source *mongo.Database, store *db.Store) error {
	return forEachDocument(ctx, source.Collection("device_stream_settings"), nil, func(settings models.DeviceStreamSettings) error {
		return store.UpdateDeviceStreamSettings(settings.UDID, settings)
	})
}

func importClientCredentials(ctx context.Context, source *mongo.Database, store *db.Store) error {
	return forEachDocument(ctx, source.Collection("client_credentials"), nil, store.ImportClientCredential)
}

func importCustomActions(ctx context.Context, source *mongo.Database, store *db.Store) error {
	return forEachDocument(ctx, source.Collection("custom_actions"), nil, func(action models.CustomAction) error {
		return store.ImportCustomAction(&action)
	})
}

func importFavoriteActions(ctx context.Context, source *mongo.Database, store *db.Store) error {
	return forEachDocument(ctx, source.Collection("user_favorite_actions"), nil, func(favorite models.UserFavoriteAction) error {
		return store.ImportUserFavoriteAction(favorite.Username, favorite.Tenant, favorite.ActionID)
	})
}

func importSecretKeys(ctx context.Context, source *mongo.Database, store *db.Store) error {
	secretStore := auth.NewSecretStore(store.SQL())
	return forEachDocument(ctx, source.Collection("secret_keys"), nil, func(secretKey auth.SecretKey) error {
		return secretStore.ImportSecretKey(&secretKey)
	})
}

func importSecretKeyAuditLogs(ctx context.Context, source *mongo.Database, store *db.Store) error {
	auditStore := auth.NewSecretKeyAuditStore(store.SQL())
	return forEachDocument(ctx, source.Collection("secret_key_audit_logs"), nil, func(auditLog auth.SecretKeyAuditLog) error {
		return auditStore.LogAction(&auditLog)
	})
}

func importFiles(ctx context.Context, source *mongo.Database, store *db.Store) error {
	bucket, err := gridfs.NewBucket(source)
	if err != nil {
		return fmt.Errorf("failed to open the GridFS bucket - %w", err)
	}

	return forEachDocument(ctx, source.Collection("fs.files"), nil, func(file models.DBFile) error {
		objectID, err := primitive.ObjectIDFromHex(file.ID)
		if err != nil {
			return fmt.Errorf("file `%s` has an unexpected id `%s` - %w", file.FileName, file.ID, err)
		}

		content, err := bucket.OpenDownloadStream(objectID)
		if err != nil {
			return fmt.Errorf("failed to read file `%s` from GridFS - %w", file.FileName, err)
		}
		defer content.Close() //nolint:errcheck

		// Provider configurations reference files by id, so files keep theirs
		if err := store.ImportFile(file, content); err != nil {
			return fmt.Errorf("failed to store file `%s` - %w", file.FileName, err)
		}
		return nil
	})
}
