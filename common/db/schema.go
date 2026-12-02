/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package db

import (
	"database/sql"
	"fmt"
)

// Schema changes are ordered lists of SQL scripts. The position of a script is its
// version - applied versions are recorded in `schema_migrations`, so a script runs
// exactly once per database. Never edit or reorder a released script, append a new one.
//
// Table pattern: columns for everything that is filtered, joined or unique, and the
// whole record as JSON in `data`.

var mainMigrations = []string{
	// 1 - initial schema
	`
	CREATE TABLE devices (
		udid         TEXT PRIMARY KEY,
		provider     TEXT NOT NULL DEFAULT '',
		workspace_id TEXT NOT NULL DEFAULT '',
		data         TEXT NOT NULL
	);
	CREATE INDEX devices_provider  ON devices(provider);
	CREATE INDEX devices_workspace ON devices(workspace_id);

	CREATE TABLE device_stream_settings (
		udid TEXT PRIMARY KEY,
		data TEXT NOT NULL
	);

	CREATE TABLE providers (
		nickname    TEXT PRIMARY KEY,
		secret_hash TEXT NOT NULL DEFAULT '',
		data        TEXT NOT NULL
	);

	CREATE TABLE users (
		username TEXT PRIMARY KEY,
		id       TEXT NOT NULL,
		data     TEXT NOT NULL
	);

	CREATE TABLE workspaces (
		id          TEXT PRIMARY KEY,
		name        TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		tenant      TEXT NOT NULL DEFAULT '',
		is_default  INTEGER NOT NULL DEFAULT 0,
		-- Insertion order, keeps listings stable
		position    INTEGER NOT NULL
	);
	CREATE INDEX workspaces_tenant ON workspaces(tenant);

	CREATE TABLE global_settings (
		type         TEXT PRIMARY KEY,
		data         TEXT NOT NULL,
		last_updated INTEGER NOT NULL
	);

	CREATE TABLE files (
		id          TEXT PRIMARY KEY,
		name        TEXT NOT NULL,
		type        TEXT NOT NULL DEFAULT '',
		upload_date INTEGER NOT NULL,
		size        INTEGER NOT NULL,
		-- DBFileMetadata as JSON
		metadata    TEXT NOT NULL
	);
	CREATE INDEX files_name ON files(name);
	CREATE INDEX files_type ON files(type);

	CREATE TABLE client_credentials (
		client_id     TEXT PRIMARY KEY,
		id            TEXT NOT NULL,
		-- bcrypt hash of the secret
		client_secret TEXT NOT NULL,
		-- SHA-256 of the secret, lets a credential be found by its secret alone
		secret_lookup TEXT NOT NULL UNIQUE,
		user_id       TEXT NOT NULL DEFAULT '',
		tenant        TEXT NOT NULL DEFAULT '',
		is_active     INTEGER NOT NULL DEFAULT 1,
		data          TEXT NOT NULL
	);
	CREATE INDEX client_credentials_user   ON client_credentials(user_id, is_active);
	CREATE INDEX client_credentials_tenant ON client_credentials(tenant, is_active);

	CREATE TABLE custom_actions (
		id         TEXT PRIMARY KEY,
		tenant     TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		data       TEXT NOT NULL
	);
	CREATE INDEX custom_actions_tenant ON custom_actions(tenant, created_at);

	CREATE TABLE user_favorite_actions (
		username  TEXT NOT NULL,
		tenant    TEXT NOT NULL DEFAULT '',
		action_id TEXT NOT NULL,
		PRIMARY KEY (username, tenant, action_id)
	);
	CREATE INDEX user_favorite_actions_action ON user_favorite_actions(action_id);

	CREATE TABLE secret_keys (
		id         TEXT PRIMARY KEY,
		origin     TEXT NOT NULL,
		is_default INTEGER NOT NULL DEFAULT 0,
		disabled   INTEGER NOT NULL DEFAULT 0,
		data       TEXT NOT NULL
	);
	CREATE INDEX secret_keys_origin ON secret_keys(origin, disabled);

	CREATE TABLE secret_key_audit_logs (
		id            TEXT PRIMARY KEY,
		username      TEXT NOT NULL DEFAULT '',
		origin        TEXT NOT NULL DEFAULT '',
		action        TEXT NOT NULL DEFAULT '',
		-- Unix milliseconds
		timestamp     INTEGER NOT NULL,
		-- Key values are never part of the JSON returned by the API, so they get their own columns
		previous_key  TEXT,
		new_key       TEXT,
		data          TEXT NOT NULL
	);
	CREATE INDEX secret_key_audit_logs_timestamp ON secret_key_audit_logs(timestamp);
	`,
}

var logsMigrations = []string{
	// 1 - initial schema
	`
	CREATE TABLE provider_logs (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		-- Provider nickname for provider level logs, device UDID for device level logs
		collection TEXT NOT NULL,
		timestamp  INTEGER NOT NULL,
		data       TEXT NOT NULL
	);
	CREATE INDEX provider_logs_lookup ON provider_logs(collection, timestamp);

	CREATE TABLE appium_logs (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		udid       TEXT NOT NULL,
		session_id TEXT NOT NULL DEFAULT '',
		timestamp  INTEGER NOT NULL,
		sequence   INTEGER NOT NULL DEFAULT 0,
		data       TEXT NOT NULL
	);
	CREATE INDEX appium_logs_lookup ON appium_logs(udid, timestamp, sequence);
	`,
}

// applyMigrations runs the scripts that were not applied to the database yet, in order.
func applyMigrations(database *sql.DB, migrations []string) error {
	_, err := database.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY)`)
	if err != nil {
		return fmt.Errorf("failed to create the migrations table - %w", err)
	}

	var appliedVersion int
	err = database.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&appliedVersion)
	if err != nil {
		return fmt.Errorf("failed to read the schema version - %w", err)
	}

	for migrationIndex, migration := range migrations {
		version := migrationIndex + 1
		if version <= appliedVersion {
			continue
		}

		// A script and the record of it being applied are committed together,
		// so a failed script leaves the database at the previous version
		transaction, err := database.Begin()
		if err != nil {
			return fmt.Errorf("failed to start migration %d - %w", version, err)
		}
		if _, err := transaction.Exec(migration); err != nil {
			transaction.Rollback() //nolint:errcheck
			return fmt.Errorf("migration %d failed - %w", version, err)
		}
		if _, err := transaction.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, version); err != nil {
			transaction.Rollback() //nolint:errcheck
			return fmt.Errorf("failed to record migration %d - %w", version, err)
		}
		if err := transaction.Commit(); err != nil {
			return fmt.Errorf("failed to commit migration %d - %w", version, err)
		}
	}

	return nil
}
