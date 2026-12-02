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
	"GADS/common/db"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"time"
)

// SecretKey represents a JWT secret key for a specific origin
type SecretKey struct {
	ID                    string     `bson:"_id,omitempty" json:"id,omitempty"`
	Origin                string     `bson:"origin" json:"origin"`
	Key                   string     `bson:"key" json:"key"`
	IsDefault             bool       `bson:"is_default" json:"is_default"`
	CreatedAt             time.Time  `bson:"created_at" json:"created_at"`
	UpdatedAt             time.Time  `bson:"updated_at" json:"updated_at"`
	Disabled              bool       `bson:"disabled" json:"disabled"`
	DisabledAt            *time.Time `bson:"disabled_at,omitempty" json:"disabled_at,omitempty"`
	UserIdentifierClaim   string     `bson:"user_identifier_claim,omitempty" json:"user_identifier_claim,omitempty"`
	TenantIdentifierClaim string     `bson:"tenant_identifier_claim,omitempty" json:"tenant_identifier_claim,omitempty"`
}

// Errors
var (
	ErrSecretKeyNotFound    = errors.New("secret key not found")
	ErrDefaultKeyNotFound   = errors.New("default secret key not found")
	ErrDuplicateOrigin      = errors.New("an origin with this name already exists")
	ErrMultipleDefaultKeys  = errors.New("multiple default keys found")
	ErrCannotDisableDefault = errors.New("cannot disable the default secret key")
)

// sqlExecutor is satisfied by both *sql.DB and *sql.Tx, so the same statements can run
// on their own or as part of a transaction.
type sqlExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// SecretStore provides methods to manage JWT secret keys.
// The keys live in the `secret_keys` table of the hub's configuration database.
type SecretStore struct {
	database   *sql.DB
	auditStore *SecretKeyAuditStore
}

// NewSecretStore creates a new SecretStore instance on the hub's configuration database
func NewSecretStore(database *sql.DB) *SecretStore {
	return &SecretStore{
		database:   database,
		auditStore: NewSecretKeyAuditStore(database),
	}
}

// writeSecretKey inserts the key or replaces the stored one with the same ID.
func writeSecretKey(executor sqlExecutor, secretKey *SecretKey) error {
	encoded, err := json.Marshal(secretKey)
	if err != nil {
		return err
	}
	_, err = executor.Exec(`
		INSERT INTO secret_keys (id, origin, is_default, disabled, data) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET origin = excluded.origin, is_default = excluded.is_default,
			disabled = excluded.disabled, data = excluded.data`,
		secretKey.ID, secretKey.Origin, secretKey.IsDefault, secretKey.Disabled, string(encoded))
	return err
}

// readSecretKey returns the key the query selects or notFoundErr when it selects nothing.
func readSecretKey(executor sqlExecutor, notFoundErr error, query string, args ...any) (*SecretKey, error) {
	var encoded string
	err := executor.QueryRow(query, args...).Scan(&encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundErr
	}
	if err != nil {
		return nil, err
	}

	var secretKey SecretKey
	if err := json.Unmarshal([]byte(encoded), &secretKey); err != nil {
		return nil, err
	}
	return &secretKey, nil
}

// readSecretKeys returns every key the query selects.
func readSecretKeys(executor sqlExecutor, query string, args ...any) ([]*SecretKey, error) {
	rows, err := executor.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var secretKeys []*SecretKey
	for rows.Next() {
		var encoded string
		if err := rows.Scan(&encoded); err != nil {
			return nil, err
		}
		var secretKey SecretKey
		if err := json.Unmarshal([]byte(encoded), &secretKey); err != nil {
			return nil, err
		}
		secretKeys = append(secretKeys, &secretKey)
	}
	return secretKeys, rows.Err()
}

// logAuditEvent records a key change. A failure to audit is logged but does not fail
// the operation that was already carried out.
func (s *SecretStore) logAuditEvent(auditLog *SecretKeyAuditLog) {
	if err := s.auditStore.LogAction(auditLog); err != nil {
		log.Printf("Error logging secret key audit event: %v", err)
	}
}

// AddSecretKey adds a new secret key for an origin
func (s *SecretStore) AddSecretKey(secretKey *SecretKey, username, justification string) error {
	transaction, err := s.database.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback() //nolint:errcheck // a no-op after a successful commit

	// Check if origin already exists
	var activeKeysForOrigin int
	err = transaction.QueryRow(`SELECT COUNT(*) FROM secret_keys WHERE origin = ? AND disabled = 0`, secretKey.Origin).Scan(&activeKeysForOrigin)
	if err != nil {
		return err
	}
	if activeKeysForOrigin > 0 {
		return ErrDuplicateOrigin
	}

	// If this is a default key, ensure no other default keys exist
	if secretKey.IsDefault {
		if err := ensureNoOtherDefaultKeys(transaction, ""); err != nil {
			return err
		}
	}

	now := time.Now()
	secretKey.ID = db.NewID()
	secretKey.CreatedAt = now
	secretKey.UpdatedAt = now
	secretKey.Disabled = false

	if err := writeSecretKey(transaction, secretKey); err != nil {
		return err
	}
	if err := transaction.Commit(); err != nil {
		return err
	}

	s.logAuditEvent(&SecretKeyAuditLog{
		Username:      username,
		SecretKeyID:   secretKey.ID,
		Origin:        secretKey.Origin,
		Action:        "create",
		Timestamp:     now,
		IsDefault:     secretKey.IsDefault,
		NewKey:        &secretKey.Key,
		Justification: justification,
	})

	return nil
}

// ImportSecretKey stores a key exactly as given. Used when importing an existing installation.
func (s *SecretStore) ImportSecretKey(secretKey *SecretKey) error {
	return writeSecretKey(s.database, secretKey)
}

// UpdateSecretKey updates an existing secret key
func (s *SecretStore) UpdateSecretKey(secretKey *SecretKey, username, justification string) error {
	transaction, err := s.database.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback() //nolint:errcheck // a no-op after a successful commit

	// Get current state for audit
	currentKey, err := readSecretKey(transaction, ErrSecretKeyNotFound, `SELECT data FROM secret_keys WHERE id = ?`, secretKey.ID)
	if err != nil {
		return err
	}

	// If this key is being set as default, ensure no other default keys exist
	if secretKey.IsDefault {
		if err := ensureNoOtherDefaultKeys(transaction, secretKey.ID); err != nil {
			return err
		}
	}

	secretKey.UpdatedAt = time.Now()
	if err := writeSecretKey(transaction, secretKey); err != nil {
		return err
	}
	if err := transaction.Commit(); err != nil {
		return err
	}

	s.logAuditEvent(&SecretKeyAuditLog{
		Username:      username,
		SecretKeyID:   secretKey.ID,
		Origin:        secretKey.Origin,
		Action:        "update",
		Timestamp:     secretKey.UpdatedAt,
		IsDefault:     secretKey.IsDefault,
		PreviousKey:   &currentKey.Key,
		NewKey:        &secretKey.Key,
		Justification: justification,
	})

	return nil
}

// DisableSecretKey disables a secret key without deleting it
func (s *SecretStore) DisableSecretKey(id string, username, justification string) error {
	transaction, err := s.database.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback() //nolint:errcheck // a no-op after a successful commit

	key, err := readSecretKey(transaction, ErrSecretKeyNotFound, `SELECT data FROM secret_keys WHERE id = ?`, id)
	if err != nil {
		return err
	}

	// Don't allow disabling the default key
	if key.IsDefault {
		return ErrCannotDisableDefault
	}

	now := time.Now()
	key.Disabled = true
	key.DisabledAt = &now
	key.UpdatedAt = now
	if err := writeSecretKey(transaction, key); err != nil {
		return err
	}
	if err := transaction.Commit(); err != nil {
		return err
	}

	s.logAuditEvent(&SecretKeyAuditLog{
		Username:      username,
		SecretKeyID:   key.ID,
		Origin:        key.Origin,
		Action:        "disable",
		Timestamp:     now,
		IsDefault:     key.IsDefault,
		PreviousKey:   &key.Key,
		Justification: justification,
	})

	return nil
}

// GetSecretKeyByOrigin returns the secret key for a specific origin
func (s *SecretStore) GetSecretKeyByOrigin(origin string) (*SecretKey, error) {
	return readSecretKey(s.database, ErrSecretKeyNotFound,
		`SELECT data FROM secret_keys WHERE origin = ? AND disabled = 0 LIMIT 1`, origin)
}

// GetSecretKeyByID returns a secret key by its ID
func (s *SecretStore) GetSecretKeyByID(id string) (*SecretKey, error) {
	return readSecretKey(s.database, ErrSecretKeyNotFound, `SELECT data FROM secret_keys WHERE id = ?`, id)
}

// GetDefaultSecretKey returns the default secret key
func (s *SecretStore) GetDefaultSecretKey() (*SecretKey, error) {
	return readSecretKey(s.database, ErrDefaultKeyNotFound,
		`SELECT data FROM secret_keys WHERE is_default = 1 AND disabled = 0 LIMIT 1`)
}

// GetAllSecretKeys returns all active secret keys
func (s *SecretStore) GetAllSecretKeys() ([]*SecretKey, error) {
	return readSecretKeys(s.database, `SELECT data FROM secret_keys WHERE disabled = 0 ORDER BY origin`)
}

// ensureNoOtherDefaultKeys makes every active default key a regular one, so the key
// being saved becomes the only default. The key with exceptID, if any, is left alone.
func ensureNoOtherDefaultKeys(executor sqlExecutor, exceptID string) error {
	defaultKeys, err := readSecretKeys(executor,
		`SELECT data FROM secret_keys WHERE is_default = 1 AND disabled = 0 AND id != ?`, exceptID)
	if err != nil {
		return err
	}

	for _, defaultKey := range defaultKeys {
		defaultKey.IsDefault = false
		defaultKey.UpdatedAt = time.Now()
		if err := writeSecretKey(executor, defaultKey); err != nil {
			return err
		}
	}
	return nil
}

// GetSecretKeyAuditStore returns the audit store
func (s *SecretStore) GetSecretKeyAuditStore() *SecretKeyAuditStore {
	return s.auditStore
}
