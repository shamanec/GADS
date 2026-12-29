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
	"fmt"
	"time"
)

// A user can mark at most this many custom actions as favorites
const maxFavoriteActionsPerUser = 5

func (s *Store) GetCustomActions() ([]models.CustomAction, error) {
	return queryRecords[models.CustomAction](s.main,
		`SELECT data FROM custom_actions ORDER BY created_at, rowid`)
}

// GetCustomAction returns an action by ID, or ErrNotFound.
func (s *Store) GetCustomAction(id string) (models.CustomAction, error) {
	return queryRecord[models.CustomAction](s.main,
		`SELECT data FROM custom_actions WHERE id = ?`, id)
}

// CreateCustomAction stores a new action and sets its generated ID and timestamps on the passed value.
func (s *Store) CreateCustomAction(action *models.CustomAction) error {
	now := time.Now()
	action.ID = NewID()
	action.CreatedAt = now
	action.UpdatedAt = now
	return s.insertCustomAction(action)
}

// ImportCustomAction stores an action keeping the ID and timestamps it already has.
// Used when importing an existing installation, where favorites reference actions by ID.
func (s *Store) ImportCustomAction(action *models.CustomAction) error {
	return s.insertCustomAction(action)
}

func (s *Store) insertCustomAction(action *models.CustomAction) error {
	encoded, err := encodeRecord(*action)
	if err != nil {
		return err
	}
	_, err = s.main.Exec(`INSERT INTO custom_actions (id, created_at, data) VALUES (?, ?, ?)`,
		action.ID, action.CreatedAt.UnixMilli(), encoded)
	return err
}

// UpdateCustomAction changes the name, description, type and parameters of an action.
// It returns ErrNotFound when there is no action with this ID.
func (s *Store) UpdateCustomAction(id string, action *models.CustomAction) error {
	action.UpdatedAt = time.Now()
	return modifyRecord(s.main,
		`SELECT data FROM custom_actions WHERE id = ?`,
		`UPDATE custom_actions SET data = ? WHERE id = ?`,
		func(storedAction *models.CustomAction) {
			storedAction.Name = action.Name
			storedAction.Description = action.Description
			storedAction.ActionType = action.ActionType
			storedAction.Parameters = action.Parameters
			storedAction.UpdatedAt = action.UpdatedAt
		}, id)
}

// DeleteCustomAction removes an action together with the favorites that point to it.
func (s *Store) DeleteCustomAction(id string) error {
	transaction, err := s.main.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback() //nolint:errcheck // a no-op after a successful commit

	if _, err := transaction.Exec(`DELETE FROM custom_actions WHERE id = ?`, id); err != nil {
		return err
	}
	if _, err := transaction.Exec(`DELETE FROM user_favorite_actions WHERE action_id = ?`, id); err != nil {
		return err
	}
	return transaction.Commit()
}

func (s *Store) GetUserFavoriteActionIDs(username string) ([]string, error) {
	rows, err := s.main.Query(
		`SELECT action_id FROM user_favorite_actions WHERE username = ? ORDER BY rowid`, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	actionIDs := []string{}
	for rows.Next() {
		var actionID string
		if err := rows.Scan(&actionID); err != nil {
			return nil, err
		}
		actionIDs = append(actionIDs, actionID)
	}
	return actionIDs, rows.Err()
}

// GetUserFavoriteActions returns the actions a user marked as favorites.
func (s *Store) GetUserFavoriteActions(username string) ([]models.CustomAction, error) {
	return queryRecords[models.CustomAction](s.main, `
		SELECT custom_actions.data
		FROM user_favorite_actions
		JOIN custom_actions ON custom_actions.id = user_favorite_actions.action_id
		WHERE user_favorite_actions.username = ?
		ORDER BY custom_actions.created_at, custom_actions.rowid`, username)
}

// AddUserFavoriteAction marks an action as a favorite of the user. It returns
// ErrAlreadyExists when the action already is one.
func (s *Store) AddUserFavoriteAction(username, actionID string) error {
	// Counting and inserting in one transaction keeps two concurrent requests from
	// both passing the limit check
	transaction, err := s.main.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback() //nolint:errcheck // a no-op after a successful commit

	var favoriteCount int
	err = transaction.QueryRow(`SELECT COUNT(*) FROM user_favorite_actions WHERE username = ?`, username).Scan(&favoriteCount)
	if err != nil {
		return err
	}
	if favoriteCount >= maxFavoriteActionsPerUser {
		return fmt.Errorf("user already has maximum of %d favorite actions", maxFavoriteActionsPerUser)
	}

	var alreadyFavorite bool
	err = transaction.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM user_favorite_actions WHERE username = ? AND action_id = ?)`,
		username, actionID).Scan(&alreadyFavorite)
	if err != nil {
		return err
	}
	if alreadyFavorite {
		return ErrAlreadyExists
	}

	_, err = transaction.Exec(`INSERT INTO user_favorite_actions (username, action_id) VALUES (?, ?)`, username, actionID)
	if err != nil {
		return err
	}
	return transaction.Commit()
}

// ImportUserFavoriteAction stores a favorite without applying the per-user limit.
// Used when importing an existing installation; duplicates are ignored.
func (s *Store) ImportUserFavoriteAction(username, actionID string) error {
	_, err := s.main.Exec(`INSERT OR IGNORE INTO user_favorite_actions (username, action_id) VALUES (?, ?)`, username, actionID)
	return err
}

func (s *Store) RemoveUserFavoriteAction(username, actionID string) error {
	_, err := s.main.Exec(`DELETE FROM user_favorite_actions WHERE username = ? AND action_id = ?`, username, actionID)
	return err
}

func (s *Store) CountUserFavoriteActions(username string) (int64, error) {
	var favoriteCount int64
	err := s.main.QueryRow(`SELECT COUNT(*) FROM user_favorite_actions WHERE username = ?`, username).Scan(&favoriteCount)
	return favoriteCount, err
}
