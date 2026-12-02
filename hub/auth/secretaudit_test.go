/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package auth

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"GADS/common/db"
)

// newTestSecretStore returns a secret store backed by a fresh database in a temporary folder.
func newTestSecretStore(t *testing.T) *SecretStore {
	t.Helper()

	store, err := db.Open(t.TempDir())
	require.NoError(t, err, "Failed to open test store")
	t.Cleanup(func() { store.Close() })

	return NewSecretStore(store.SQL())
}

// findAuditLog returns the audit record of the given action for a secret key.
func findAuditLog(t *testing.T, auditStore *SecretKeyAuditStore, secretKeyID, action string) SecretKeyAuditLog {
	t.Helper()

	auditLogs, _, err := auditStore.GetHistory(1, 1000, map[string]interface{}{"action": action})
	require.NoError(t, err, "Failed to get history")

	for _, auditLog := range auditLogs {
		if auditLog.SecretKeyID == secretKeyID {
			return auditLog
		}
	}
	t.Fatalf("Audit log with action `%s` for secret key `%s` not found", action, secretKeyID)
	return SecretKeyAuditLog{}
}

// TestSecretKeyAudit tests the secret key audit functionality
func TestSecretKeyAudit(t *testing.T) {
	secretStore := newTestSecretStore(t)
	auditStore := secretStore.GetSecretKeyAuditStore()

	// Test 1: Adding a Secret Key should create an audit log
	t.Run("AddSecretKey should create an audit log", func(t *testing.T) {
		key := &SecretKey{
			Origin:    "test-origin",
			Key:       "test-key-1",
			IsDefault: true,
		}

		err := secretStore.AddSecretKey(key, "testuser@example.com", "Initial setup")
		require.NoError(t, err, "Failed to add secret key")
		assert.NotEmpty(t, key.ID, "The stored key should get an ID")

		auditLog := findAuditLog(t, auditStore, key.ID, "create")
		assert.Equal(t, "testuser@example.com", auditLog.Username)
		assert.Equal(t, "test-origin", auditLog.Origin)
		assert.Equal(t, "create", auditLog.Action)
		assert.True(t, auditLog.IsDefault)
		assert.Equal(t, "Initial setup", auditLog.Justification)
		require.NotNil(t, auditLog.NewKey)
		assert.Equal(t, "test-key-1", *auditLog.NewKey)
	})

	// Test 2: Updating a Secret Key should create an audit log
	t.Run("UpdateSecretKey should create an audit log", func(t *testing.T) {
		// Find the key created in the previous test
		key, err := secretStore.GetSecretKeyByOrigin("test-origin")
		require.NoError(t, err, "Failed to find secret key")

		key.Key = "test-key-2"
		err = secretStore.UpdateSecretKey(key, "admin@example.com", "Key rotation")
		require.NoError(t, err, "Failed to update secret key")

		storedKey, err := secretStore.GetSecretKeyByID(key.ID)
		require.NoError(t, err)
		assert.Equal(t, "test-key-2", storedKey.Key, "The new key value should be stored")

		auditLog := findAuditLog(t, auditStore, key.ID, "update")
		assert.Equal(t, "admin@example.com", auditLog.Username)
		assert.Equal(t, "update", auditLog.Action)
		assert.Equal(t, "Key rotation", auditLog.Justification)
		require.NotNil(t, auditLog.PreviousKey)
		assert.Equal(t, "test-key-1", *auditLog.PreviousKey)
		require.NotNil(t, auditLog.NewKey)
		assert.Equal(t, "test-key-2", *auditLog.NewKey)
	})

	// Test 3: Disabling a Secret Key should create an audit log
	t.Run("DisableSecretKey should create an audit log", func(t *testing.T) {
		key := &SecretKey{
			Origin:    "test-origin-2",
			Key:       "test-key-3",
			IsDefault: false,
		}

		err := secretStore.AddSecretKey(key, "testuser@example.com", "Second key")
		require.NoError(t, err, "Failed to add secret key")

		err = secretStore.DisableSecretKey(key.ID, "security@example.com", "Key compromised")
		require.NoError(t, err, "Failed to disable secret key")

		_, err = secretStore.GetSecretKeyByOrigin("test-origin-2")
		assert.ErrorIs(t, err, ErrSecretKeyNotFound, "A disabled key should no longer be found by origin")

		auditLog := findAuditLog(t, auditStore, key.ID, "disable")
		assert.Equal(t, "security@example.com", auditLog.Username)
		assert.Equal(t, "disable", auditLog.Action)
		assert.Equal(t, "Key compromised", auditLog.Justification)
		require.NotNil(t, auditLog.PreviousKey)
		assert.Equal(t, "test-key-3", *auditLog.PreviousKey)
		assert.Nil(t, auditLog.NewKey)
	})

	// Test 4: Get audit history with filters
	t.Run("GetHistory should return filtered logs", func(t *testing.T) {
		// Add a few more logs to test filtering
		for hoursAgo := range 5 {
			auditLog := &SecretKeyAuditLog{
				Username:      "test@example.com",
				SecretKeyID:   db.NewID(),
				Origin:        "test-origin-extra",
				Action:        "create",
				Timestamp:     time.Now().Add(time.Duration(-hoursAgo-1) * time.Hour),
				Justification: "Test log",
			}

			err := auditStore.LogAction(auditLog)
			require.NoError(t, err, "Failed to add test audit log")
		}

		// Test filtering by origin
		logs, total, err := auditStore.GetHistory(1, 10, map[string]interface{}{
			"origin": "test-origin-extra",
		})
		assert.NoError(t, err, "Failed to get history")
		assert.Equal(t, int64(5), total, "Should have found 5 logs")
		assert.Len(t, logs, 5, "Should have returned 5 logs")

		// Test filtering by action
		logs, total, err = auditStore.GetHistory(1, 10, map[string]interface{}{
			"action": "update",
		})
		assert.NoError(t, err, "Failed to get history")
		assert.Equal(t, int64(1), total, "Should have found 1 log")
		assert.Len(t, logs, 1, "Should have returned 1 log")

		// Test filtering by user and by date
		logs, total, err = auditStore.GetHistory(1, 10, map[string]interface{}{
			"user_id":   "test@example.com",
			"from_date": time.Now().Add(-150 * time.Minute),
		})
		assert.NoError(t, err, "Failed to get history")
		assert.Equal(t, int64(2), total, "Should have found the 2 logs of the user from the last 2.5 hours")
		assert.Len(t, logs, 2)

		// Test pagination - newest first
		logs, total, err = auditStore.GetHistory(1, 2, map[string]interface{}{})
		assert.NoError(t, err, "Failed to get history")
		assert.Equal(t, int64(9), total, "The total should count all logs, not only the page")
		require.Len(t, logs, 2, "Should have returned 2 logs")
		assert.False(t, logs[0].Timestamp.Before(logs[1].Timestamp), "Logs should be sorted newest first")

		// Second page
		logs2, _, err := auditStore.GetHistory(2, 2, map[string]interface{}{})
		assert.NoError(t, err, "Failed to get history")
		require.Len(t, logs2, 2, "Should have returned 2 logs")
		assert.NotEqual(t, logs[0].ID, logs2[0].ID, "Should return different logs on different pages")
	})

	// Test 5: Get a specific audit log by ID
	t.Run("GetAuditLogByID should return a specific log", func(t *testing.T) {
		id := db.NewID()
		auditLog := &SecretKeyAuditLog{
			ID:            id,
			Username:      "test@example.com",
			SecretKeyID:   db.NewID(),
			Origin:        "test-origin-id",
			Action:        "create",
			Timestamp:     time.Now(),
			Justification: "Test log by ID",
		}

		err := auditStore.LogAction(auditLog)
		require.NoError(t, err, "Failed to add test audit log")

		retrievedLog, err := auditStore.GetAuditLogByID(id)
		require.NoError(t, err, "Failed to get audit log by ID")
		assert.Equal(t, id, retrievedLog.ID, "Should return log with correct ID")
		assert.Equal(t, "test-origin-id", retrievedLog.Origin, "Should return log with correct origin")
		assert.Equal(t, "Test log by ID", retrievedLog.Justification, "Should return log with correct justification")

		_, err = auditStore.GetAuditLogByID(db.NewID())
		assert.ErrorIs(t, err, ErrAuditLogNotFound)
	})
}

// TestSecretKeyDefaults covers the rules around the default key and duplicate origins.
func TestSecretKeyDefaults(t *testing.T) {
	secretStore := newTestSecretStore(t)

	firstDefault := &SecretKey{Origin: "first", Key: "key-1", IsDefault: true}
	require.NoError(t, secretStore.AddSecretKey(firstDefault, "admin", "setup"))

	t.Run("an origin can have only one active key", func(t *testing.T) {
		err := secretStore.AddSecretKey(&SecretKey{Origin: "first", Key: "other"}, "admin", "duplicate")
		assert.ErrorIs(t, err, ErrDuplicateOrigin)
	})

	t.Run("the default key cannot be disabled", func(t *testing.T) {
		err := secretStore.DisableSecretKey(firstDefault.ID, "admin", "attempt")
		assert.ErrorIs(t, err, ErrCannotDisableDefault)
	})

	t.Run("adding a new default key replaces the previous default", func(t *testing.T) {
		secondDefault := &SecretKey{Origin: "second", Key: "key-2", IsDefault: true}
		require.NoError(t, secretStore.AddSecretKey(secondDefault, "admin", "new default"))

		defaultKey, err := secretStore.GetDefaultSecretKey()
		require.NoError(t, err)
		assert.Equal(t, secondDefault.ID, defaultKey.ID)

		previousDefault, err := secretStore.GetSecretKeyByID(firstDefault.ID)
		require.NoError(t, err)
		assert.False(t, previousDefault.IsDefault, "The previous default key should become a regular key")

		allKeys, err := secretStore.GetAllSecretKeys()
		require.NoError(t, err)
		require.Len(t, allKeys, 2)
		assert.Equal(t, "first", allKeys[0].Origin, "Keys should be sorted by origin")
	})

	t.Run("an unknown key is reported as not found", func(t *testing.T) {
		_, err := secretStore.GetSecretKeyByID(db.NewID())
		assert.ErrorIs(t, err, ErrSecretKeyNotFound)

		err = secretStore.UpdateSecretKey(&SecretKey{ID: db.NewID(), Origin: "missing"}, "admin", "update")
		assert.ErrorIs(t, err, ErrSecretKeyNotFound)
	})
}
