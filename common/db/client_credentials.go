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
	"GADS/common/models"
	"GADS/hub/auth/clientcredentials"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"time"
)

// The bcrypt hash of a credential's secret and its lookup hash are never part of the
// credential's JSON, so they are stored in their own columns and put back on the
// record when a credential is read.
const clientCredentialColumns = `data, id, client_secret, secret_lookup`

func scanClientCredential(row rowScanner) (models.ClientCredentials, error) {
	var encoded, id, clientSecret, secretLookup string
	if err := row.Scan(&encoded, &id, &clientSecret, &secretLookup); err != nil {
		return models.ClientCredentials{}, err
	}

	credential, err := decodeRecord[models.ClientCredentials](encoded)
	if err != nil {
		return models.ClientCredentials{}, err
	}
	credential.ID = id
	credential.ClientSecret = clientSecret
	credential.SecretLookup = secretLookup
	return credential, nil
}

func (s *Store) queryClientCredential(query string, args ...any) (models.ClientCredentials, error) {
	credential, err := scanClientCredential(s.main.QueryRow(query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return models.ClientCredentials{}, ErrNotFound
	}
	return credential, err
}

func (s *Store) queryClientCredentials(query string, args ...any) ([]models.ClientCredentials, error) {
	rows, err := s.main.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	credentials := []models.ClientCredentials{}
	for rows.Next() {
		credential, err := scanClientCredential(rows)
		if err != nil {
			return nil, err
		}
		credentials = append(credentials, credential)
	}
	return credentials, rows.Err()
}

// GetClientCredential retrieves a client credential by client_id, or ErrNotFound.
func (s *Store) GetClientCredential(clientID string) (models.ClientCredentials, error) {
	return s.queryClientCredential(`SELECT `+clientCredentialColumns+` FROM client_credentials WHERE client_id = ?`, clientID)
}

// GetClientCredentialsByUser retrieves all active client credentials for a specific user
func (s *Store) GetClientCredentialsByUser(userID string) ([]models.ClientCredentials, error) {
	return s.queryClientCredentials(
		`SELECT `+clientCredentialColumns+` FROM client_credentials WHERE user_id = ? AND is_active = 1 ORDER BY rowid`, userID)
}

// GetClientCredentialsByTenant retrieves all active client credentials for a specific tenant
func (s *Store) GetClientCredentialsByTenant(tenant string) ([]models.ClientCredentials, error) {
	return s.queryClientCredentials(
		`SELECT `+clientCredentialColumns+` FROM client_credentials WHERE tenant = ? AND is_active = 1 ORDER BY rowid`, tenant)
}

// CreateClientCredential creates a new client credential with generated client_id and secret.
// The returned credential carries the plain secret - the only time it is available.
func (s *Store) CreateClientCredential(name, description, userID, tenant string) (models.ClientCredentials, error) {
	clientID := clientcredentials.GenerateClientIDWithPrefix(getClientIDPrefix())
	clientSecret, err := clientcredentials.GenerateClientSecret()
	if err != nil {
		return models.ClientCredentials{}, fmt.Errorf("failed to generate client secret: %w", err)
	}

	hashedSecret, err := clientcredentials.HashSecret(clientSecret)
	if err != nil {
		return models.ClientCredentials{}, fmt.Errorf("failed to hash client secret: %w", err)
	}

	now := time.Now()
	credential := models.ClientCredentials{
		ID:           NewID(),
		ClientID:     clientID,
		ClientSecret: hashedSecret,                           // Store hashed version
		SecretLookup: generateSecretLookupHash(clientSecret), // Store SHA256 for lookup
		Name:         name,
		Description:  description,
		UserID:       userID,
		Tenant:       tenant,
		IsActive:     true,
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	if err := s.ImportClientCredential(credential); err != nil {
		return models.ClientCredentials{}, fmt.Errorf("failed to create client credential: %w", err)
	}

	// Return credential with unhashed secret for client to save
	credential.ClientSecret = clientSecret
	return credential, nil
}

// ImportClientCredential stores a credential exactly as given, including its hashed
// secret. Used when importing an existing installation.
func (s *Store) ImportClientCredential(credential models.ClientCredentials) error {
	encoded, err := encodeRecord(credential)
	if err != nil {
		return err
	}
	_, err = s.main.Exec(`
		INSERT INTO client_credentials (client_id, id, client_secret, secret_lookup, user_id, tenant, is_active, data)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		credential.ClientID, credential.ID, credential.ClientSecret, credential.SecretLookup,
		credential.UserID, credential.Tenant, boolToInt(credential.IsActive), encoded)
	return err
}

// modifyClientCredential changes a stored credential and keeps the `is_active` column in step with it.
func (s *Store) modifyClientCredential(clientID string, modify func(credential *models.ClientCredentials)) error {
	return modifyRecord(s.main,
		`SELECT data FROM client_credentials WHERE client_id = ?`,
		`UPDATE client_credentials SET data = ?1, is_active = COALESCE(json_extract(?1, '$.is_active'), 0) WHERE client_id = ?2`,
		modify, clientID)
}

// UpdateClientCredential changes the name and description of a client credential
func (s *Store) UpdateClientCredential(clientID, name, description string) error {
	return s.modifyClientCredential(clientID, func(credential *models.ClientCredentials) {
		credential.Name = name
		credential.Description = description
		credential.UpdatedAt = time.Now()
	})
}

// UpdateClientCredentialLastUsed updates the last_used_at timestamp
func (s *Store) UpdateClientCredentialLastUsed(clientID string) error {
	return s.modifyClientCredential(clientID, func(credential *models.ClientCredentials) {
		now := time.Now()
		credential.LastUsedAt = &now
		credential.UpdatedAt = now
	})
}

// DeactivateClientCredential marks a client credential as inactive
func (s *Store) DeactivateClientCredential(clientID string) error {
	return s.modifyClientCredential(clientID, func(credential *models.ClientCredentials) {
		credential.IsActive = false
		credential.UpdatedAt = time.Now()
	})
}

// DeleteClientCredential permanently removes a client credential
func (s *Store) DeleteClientCredential(clientID string) error {
	_, err := s.main.Exec(`DELETE FROM client_credentials WHERE client_id = ?`, clientID)
	return err
}

// ValidateClientCredentials validates client_id and secret for authentication
func (s *Store) ValidateClientCredentials(clientID, clientSecret string) (models.ClientCredentials, error) {
	credential, err := s.GetClientCredential(clientID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return models.ClientCredentials{}, fmt.Errorf("invalid client credentials")
		}
		return models.ClientCredentials{}, err
	}

	if !credential.IsActive {
		return models.ClientCredentials{}, fmt.Errorf("client credential is inactive")
	}

	// Verify secret hash
	if !clientcredentials.ValidateSecret(clientSecret, credential.ClientSecret) {
		return models.ClientCredentials{}, fmt.Errorf("invalid client credentials")
	}

	// Update last used timestamp
	go s.UpdateClientCredentialLastUsed(clientID) //nolint:errcheck // best effort

	return credential, nil
}

// GetClientCredentialBySecret retrieves and validates a client credential by secret only
func (s *Store) GetClientCredentialBySecret(clientSecret string) (models.ClientCredentials, error) {
	// Find the credential by the lookup hash of the provided secret
	lookupHash := generateSecretLookupHash(clientSecret)

	credential, err := s.queryClientCredential(
		`SELECT `+clientCredentialColumns+` FROM client_credentials WHERE secret_lookup = ? AND is_active = 1`, lookupHash)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return models.ClientCredentials{}, fmt.Errorf("invalid client credentials")
		}
		return models.ClientCredentials{}, err
	}

	// Update last used timestamp
	go s.UpdateClientCredentialLastUsed(credential.ClientID) //nolint:errcheck // best effort

	return credential, nil
}

func getClientIDPrefix() string {
	prefix := os.Getenv("GADS_CLIENT_ID_PREFIX")
	if prefix == "" {
		return "gads"
	}
	return prefix
}

// generateSecretLookupHash generates a SHA256 hash of the secret for efficient lookup
func generateSecretLookupHash(secret string) string {
	hash := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(hash[:])
}
