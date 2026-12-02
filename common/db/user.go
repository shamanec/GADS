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
	"fmt"
)

func (s *Store) GetUser(username string) (models.User, error) {
	return queryRecord[models.User](s.main, `SELECT data FROM users WHERE username = ?`, username)
}

func (s *Store) GetUsers() ([]models.User, error) {
	return queryRecords[models.User](s.main, `SELECT data FROM users ORDER BY rowid`)
}

// AddOrUpdateUser creates the user or replaces its role and workspaces.
// An empty password keeps the password an existing user already has, so the
// admin form can update a user without knowing or resetting the password.
func (s *Store) AddOrUpdateUser(user models.User) error {
	transaction, err := s.main.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback() //nolint:errcheck // a no-op after a successful commit

	var existingEncoded string
	err = transaction.QueryRow(`SELECT data FROM users WHERE username = ?`, user.Username).Scan(&existingEncoded)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		user.ID = NewID()
	case err != nil:
		return err
	default:
		existingUser, err := decodeRecord[models.User](existingEncoded)
		if err != nil {
			return err
		}
		// The id of a user never changes
		user.ID = existingUser.ID
		if user.Password == "" {
			user.Password = existingUser.Password
		}
	}

	encoded, err := encodeRecord(user)
	if err != nil {
		return err
	}
	_, err = transaction.Exec(`
		INSERT INTO users (username, id, data) VALUES (?, ?, ?)
		ON CONFLICT(username) DO UPDATE SET data = excluded.data`, user.Username, user.ID, encoded)
	if err != nil {
		return err
	}
	if err := transaction.Commit(); err != nil {
		return err
	}
	s.publish(TopicUsers, user.Username)
	return nil
}

// ImportUser stores a user exactly as given, including its ID and password.
// Used when importing an existing installation.
func (s *Store) ImportUser(user models.User) error {
	if user.ID == "" {
		user.ID = NewID()
	}
	encoded, err := encodeRecord(user)
	if err != nil {
		return err
	}
	_, err = s.main.Exec(`INSERT INTO users (username, id, data) VALUES (?, ?, ?)`, user.Username, user.ID, encoded)
	return err
}

func (s *Store) DeleteUser(username string) error {
	if _, err := s.main.Exec(`DELETE FROM users WHERE username = ?`, username); err != nil {
		return err
	}
	s.publish(TopicUsers, username)
	return nil
}

// AddAdminUserIfMissing creates the default `admin` user on a fresh installation.
func (s *Store) AddAdminUserIfMissing() error {
	_, err := s.GetUser("admin")
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("AddAdminUserIfMissing: Failed to check if admin user is in the DB - %s", err)
	}

	err = s.AddOrUpdateUser(models.User{Username: "admin", Password: "password", Role: "admin"})
	if err != nil {
		return fmt.Errorf("Failed to add/update admin user - %s", err)
	}
	return nil
}

func (s *Store) UpdateUserWorkspaces(username string, workspaceIDs []string) error {
	err := s.modifyUser(username, func(user *models.User) {
		user.WorkspaceIDs = workspaceIDs
	})
	if err != nil {
		return err
	}
	s.publish(TopicUsers, username)
	return nil
}

// UpdateUserPassword updates only the password of the given user, leaving
// the role and workspaces untouched.
func (s *Store) UpdateUserPassword(username, newPassword string) error {
	return s.modifyUser(username, func(user *models.User) {
		user.Password = newPassword
	})
}

// modifyUser changes a stored user. A user that does not exist is left alone without an error.
func (s *Store) modifyUser(username string, modify func(user *models.User)) error {
	err := modifyRecord(s.main,
		`SELECT data FROM users WHERE username = ?`,
		`UPDATE users SET data = ? WHERE username = ?`,
		modify, username)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}
