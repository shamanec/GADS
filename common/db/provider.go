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
	"database/sql"
	"errors"
	"time"
)

// The secret hash is never part of a provider's JSON, so it is stored in its own
// column and put back on the record when a provider is read.

func (s *Store) GetProvider(providerNickname string) (models.Provider, error) {
	var encoded, secretHash string
	err := s.main.QueryRow(`SELECT data, secret_hash FROM providers WHERE nickname = ?`, providerNickname).Scan(&encoded, &secretHash)
	if errors.Is(err, sql.ErrNoRows) {
		return models.Provider{}, ErrNotFound
	}
	if err != nil {
		return models.Provider{}, err
	}

	provider, err := decodeRecord[models.Provider](encoded)
	if err != nil {
		return models.Provider{}, err
	}
	provider.SecretHash = secretHash
	return provider, nil
}

func (s *Store) GetAllProviders() ([]models.Provider, error) {
	rows, err := s.main.Query(`SELECT data, secret_hash FROM providers ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	providers := []models.Provider{}
	for rows.Next() {
		var encoded, secretHash string
		if err := rows.Scan(&encoded, &secretHash); err != nil {
			return nil, err
		}
		provider, err := decodeRecord[models.Provider](encoded)
		if err != nil {
			return nil, err
		}
		provider.SecretHash = secretHash
		providers = append(providers, provider)
	}
	return providers, rows.Err()
}

// AddOrUpdateProvider stores the provider configuration. The secret hash is left as it
// is - it only changes through SetProviderSecretHash.
func (s *Store) AddOrUpdateProvider(provider models.Provider) error {
	encoded, err := encodeRecord(provider)
	if err != nil {
		return err
	}
	_, err = s.main.Exec(`
		INSERT INTO providers (nickname, data) VALUES (?, ?)
		ON CONFLICT(nickname) DO UPDATE SET data = excluded.data`, provider.Nickname, encoded)
	if err != nil {
		return err
	}
	s.publish(TopicProviders, provider.Nickname)
	return nil
}

func (s *Store) DeleteProvider(nickname string) error {
	if _, err := s.main.Exec(`DELETE FROM providers WHERE nickname = ?`, nickname); err != nil {
		return err
	}
	s.publish(TopicProviders, nickname)
	return nil
}

// UpdateProviderTimestamp records that the provider just reported to the hub.
// No event is published - this happens every second and changes no configuration.
func (s *Store) UpdateProviderTimestamp(nickname string) error {
	err := modifyRecord(s.main,
		`SELECT data FROM providers WHERE nickname = ?`,
		`UPDATE providers SET data = ? WHERE nickname = ?`,
		func(provider *models.Provider) {
			provider.LastUpdatedTimestamp = time.Now().UnixMilli()
		}, nickname)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// SetProviderSecretHash stores the hash of the secret the provider authenticates to the hub with.
func (s *Store) SetProviderSecretHash(nickname, secretHash string) error {
	_, err := s.main.Exec(`UPDATE providers SET secret_hash = ? WHERE nickname = ?`, secretHash, nickname)
	return err
}
