/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

// Package db is the hub's embedded storage. Configuration lives in a SQLite database,
// logs in a second SQLite database and uploaded files as plain files on disk - all
// inside a single data directory, so the hub needs nothing but its own binary.
package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // pure Go SQLite driver, registered as "sqlite"
)

const (
	mainDatabaseFile = "gads.db"
	logsDatabaseFile = "gads-logs.db"
	filesFolder      = "files"
)

// ErrNotFound is returned when the requested record does not exist.
var ErrNotFound = errors.New("record not found")

// ErrAlreadyExists is returned when a record that must be unique is added a second time.
var ErrAlreadyExists = errors.New("record already exists")

// Store gives access to everything the hub persists.
type Store struct {
	// Configuration - devices, providers, users, workspaces, settings, file metadata
	main *sql.DB
	// Provider and Appium logs - kept apart so heavy log writes never block configuration writes
	logs *sql.DB
	// Folder holding the contents of uploaded files, one file per record named by its id
	filesDir string
	events   *eventBus
	// Closed when the store closes, stops the background log trimmer
	done chan struct{}
}

// GlobalStore is the store used by the hub, set by InitStore.
var GlobalStore *Store

// InitStore opens the store in dataDir and makes it the global one.
func InitStore(dataDir string) error {
	store, err := Open(dataDir)
	if err != nil {
		return err
	}
	GlobalStore = store
	return nil
}

// Exists reports whether dataDir already holds a GADS configuration database.
func Exists(dataDir string) bool {
	_, err := os.Stat(filepath.Join(dataDir, mainDatabaseFile))
	return err == nil
}

// Open opens (creating it when needed) the store located in dataDir and brings its schema up to date.
func Open(dataDir string) (*Store, error) {
	filesDir := filepath.Join(dataDir, filesFolder)
	if err := os.MkdirAll(filesDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create data folder `%s` - %w", filesDir, err)
	}

	mainDB, err := openDatabase(filepath.Join(dataDir, mainDatabaseFile))
	if err != nil {
		return nil, err
	}
	if err := applyMigrations(mainDB, mainMigrations); err != nil {
		mainDB.Close()
		return nil, fmt.Errorf("failed to prepare `%s` - %w", mainDatabaseFile, err)
	}

	logsDB, err := openDatabase(filepath.Join(dataDir, logsDatabaseFile))
	if err != nil {
		mainDB.Close()
		return nil, err
	}
	if err := applyMigrations(logsDB, logsMigrations); err != nil {
		mainDB.Close()
		logsDB.Close()
		return nil, fmt.Errorf("failed to prepare `%s` - %w", logsDatabaseFile, err)
	}

	store := &Store{
		main:     mainDB,
		logs:     logsDB,
		filesDir: filesDir,
		events:   newEventBus(),
		done:     make(chan struct{}),
	}
	go store.trimLogsPeriodically()

	return store, nil
}

// openDatabase opens a SQLite database file with the settings every GADS database uses.
func openDatabase(path string) (*sql.DB, error) {
	pragmas := url.Values{}
	// Readers do not block the writer and the writer does not block readers
	pragmas.Add("_pragma", "journal_mode(WAL)")
	// A writer waits up to 5 seconds for another writer instead of failing immediately
	pragmas.Add("_pragma", "busy_timeout(5000)")
	// Safe with WAL - a power loss can lose the last transactions but cannot corrupt the database
	pragmas.Add("_pragma", "synchronous(NORMAL)")
	pragmas.Add("_pragma", "foreign_keys(ON)")
	// Take the write lock when a transaction begins. A transaction that reads first and
	// upgrades to a write later can fail with SQLITE_BUSY without honouring busy_timeout
	pragmas.Add("_txlock", "immediate")

	database, err := sql.Open("sqlite", "file:"+path+"?"+pragmas.Encode())
	if err != nil {
		return nil, fmt.Errorf("failed to open database `%s` - %w", path, err)
	}
	if err := database.Ping(); err != nil {
		database.Close()
		return nil, fmt.Errorf("failed to open database `%s` - %w", path, err)
	}
	return database, nil
}

// Close stops the background work and closes both databases.
func (s *Store) Close() error {
	close(s.done)
	logsErr := s.logs.Close()
	mainErr := s.main.Close()
	return errors.Join(mainErr, logsErr)
}

// Done returns a channel that is closed when the store is closed.
func (s *Store) Done() <-chan struct{} {
	return s.done
}

// SQL returns the configuration database for packages that keep their own tables
// in it (the JWT secret keys of `hub/auth`).
func (s *Store) SQL() *sql.DB {
	return s.main
}

// NewID returns a random 24 character hex identifier - the same shape as the
// MongoDB ObjectIDs of records imported from older GADS versions.
func NewID() string {
	idBytes := make([]byte, 12)
	// crypto/rand.Read never returns an error on supported platforms
	_, _ = rand.Read(idBytes)
	return hex.EncodeToString(idBytes)
}
