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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Uploaded files are stored as plain files named by their id inside the store's
// `files` folder. The `files` table holds everything else about them.

const fileColumns = `id, name, upload_date, metadata`

// File ids end up in file system paths, so anything that is not a plain identifier is rejected
var validFileID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func (s *Store) fileContentPath(fileID string) (string, error) {
	if !validFileID.MatchString(fileID) {
		return "", fmt.Errorf("invalid file id `%s`", fileID)
	}
	return filepath.Join(s.filesDir, fileID), nil
}

func scanFile(row rowScanner) (models.DBFile, error) {
	var file models.DBFile
	var uploadDateMillis int64
	var encodedMetadata string
	if err := row.Scan(&file.ID, &file.FileName, &uploadDateMillis, &encodedMetadata); err != nil {
		return models.DBFile{}, err
	}
	file.UploadDate = time.UnixMilli(uploadDateMillis).UTC()
	if err := json.Unmarshal([]byte(encodedMetadata), &file.Metadata); err != nil {
		return models.DBFile{}, err
	}
	return file, nil
}

func (s *Store) queryFiles(query string, args ...any) ([]models.DBFile, error) {
	rows, err := s.main.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	files := []models.DBFile{}
	for rows.Next() {
		file, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, rows.Err()
}

func (s *Store) GetFiles() ([]models.DBFile, error) {
	return s.queryFiles(`SELECT ` + fileColumns + ` FROM files ORDER BY upload_date, rowid`)
}

// GetFilesByType returns only the files whose metadata type matches the
// given discriminator (e.g. "app" for uploaded device apps).
func (s *Store) GetFilesByType(fileType string) ([]models.DBFile, error) {
	return s.queryFiles(`SELECT `+fileColumns+` FROM files WHERE type = ? ORDER BY upload_date, rowid`, fileType)
}

// GetFileByID returns the record of a single file, or ErrNotFound.
func (s *Store) GetFileByID(fileID string) (models.DBFile, error) {
	file, err := scanFile(s.main.QueryRow(`SELECT `+fileColumns+` FROM files WHERE id = ?`, fileID))
	if errors.Is(err, sql.ErrNoRows) {
		return models.DBFile{}, ErrNotFound
	}
	return file, err
}

// UploadFile stores a file together with its metadata (type, description, uploader)
// and returns the id of the new record. When force is true every existing file sharing
// the same name is removed so the upload replaces it; when false an existing name is rejected.
func (s *Store) UploadFile(content io.Reader, fileName string, metadata models.DBFileMetadata, force bool) (string, error) {
	file := models.DBFile{
		ID:         NewID(),
		FileName:   fileName,
		UploadDate: time.Now(),
		Metadata:   metadata,
	}
	if err := s.storeFile(file, content, force); err != nil {
		return "", err
	}
	return file.ID, nil
}

// ImportFile stores a file under the id and upload date it already has. Used when
// importing an existing installation, where provider configurations reference files by id.
func (s *Store) ImportFile(file models.DBFile, content io.Reader) error {
	return s.storeFile(file, content, false)
}

func (s *Store) storeFile(file models.DBFile, content io.Reader, force bool) error {
	contentPath, err := s.fileContentPath(file.ID)
	if err != nil {
		return err
	}

	// Write the content under a temporary name first. A file only appears under its id
	// once it is complete, so a crash mid-upload never leaves a truncated file behind
	temporaryFile, err := os.CreateTemp(s.filesDir, "upload-*.tmp")
	if err != nil {
		return fmt.Errorf("Failed to create file for `%s` - %s", file.FileName, err)
	}
	temporaryPath := temporaryFile.Name()
	// A no-op once the temporary file was renamed to its final name
	defer os.Remove(temporaryPath) //nolint:errcheck

	fileSize, copyErr := io.Copy(temporaryFile, content)
	closeErr := temporaryFile.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return fmt.Errorf("Failed to store file `%s` - %s", file.FileName, err)
	}

	encodedMetadata, err := json.Marshal(file.Metadata)
	if err != nil {
		return err
	}

	transaction, err := s.main.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback() //nolint:errcheck // a no-op after a successful commit

	replacedFileIDs, err := fileIDsWithName(transaction, file.FileName)
	if err != nil {
		return fmt.Errorf("Failed to check for existing files named `%s` - %s", file.FileName, err)
	}
	if len(replacedFileIDs) > 0 && !force {
		return fmt.Errorf("File with name `%s` is already present", file.FileName)
	}
	if _, err := transaction.Exec(`DELETE FROM files WHERE name = ?`, file.FileName); err != nil {
		return fmt.Errorf("Failed to replace the existing file `%s` - %s", file.FileName, err)
	}

	_, err = transaction.Exec(`INSERT INTO files (id, name, type, upload_date, size, metadata) VALUES (?, ?, ?, ?, ?, ?)`,
		file.ID, file.FileName, file.Metadata.Type, file.UploadDate.UnixMilli(), fileSize, string(encodedMetadata))
	if err != nil {
		return fmt.Errorf("Failed to store file `%s` - %s", file.FileName, err)
	}

	// The content is in place before the record becomes visible
	if err := os.Rename(temporaryPath, contentPath); err != nil {
		return fmt.Errorf("Failed to store file `%s` - %s", file.FileName, err)
	}
	if err := transaction.Commit(); err != nil {
		os.Remove(contentPath) //nolint:errcheck
		return fmt.Errorf("Failed to store file `%s` - %s", file.FileName, err)
	}

	for _, replacedFileID := range replacedFileIDs {
		s.removeFileContent(replacedFileID)
	}
	s.publish(TopicFiles, file.ID)
	return nil
}

func fileIDsWithName(transaction *sql.Tx, fileName string) ([]string, error) {
	rows, err := transaction.Query(`SELECT id FROM files WHERE name = ?`, fileName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var fileIDs []string
	for rows.Next() {
		var fileID string
		if err := rows.Scan(&fileID); err != nil {
			return nil, err
		}
		fileIDs = append(fileIDs, fileID)
	}
	return fileIDs, rows.Err()
}

// removeFileContent deletes the content of a file whose record is already gone.
// A failure only leaves an orphaned file on disk, so it is logged and not returned.
func (s *Store) removeFileContent(fileID string) {
	contentPath, err := s.fileContentPath(fileID)
	if err != nil {
		return
	}
	if err := os.Remove(contentPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("Failed to remove the content of a deleted file", "file_id", fileID, "error", err)
	}
}

// OpenFileByID opens the content of a file for streaming and returns the reader
// together with the file size in bytes. The caller closes the reader.
func (s *Store) OpenFileByID(fileID string) (io.ReadCloser, int64, error) {
	var fileSize int64
	err := s.main.QueryRow(`SELECT size FROM files WHERE id = ?`, fileID).Scan(&fileSize)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, fmt.Errorf("File with id `%s` does not exist", fileID)
	}
	if err != nil {
		return nil, 0, err
	}

	contentPath, err := s.fileContentPath(fileID)
	if err != nil {
		return nil, 0, err
	}
	content, err := os.Open(contentPath)
	if err != nil {
		return nil, 0, fmt.Errorf("Failed to open the content of file `%s` - %s", fileID, err)
	}
	return content, fileSize, nil
}

// OpenFileByName opens the most recently uploaded file with the given name for
// streaming and returns the reader together with the file size in bytes. The caller
// closes the reader.
func (s *Store) OpenFileByName(fileName string) (io.ReadCloser, int64, error) {
	var fileID string
	err := s.main.QueryRow(`SELECT id FROM files WHERE name = ? ORDER BY upload_date DESC, rowid DESC LIMIT 1`, fileName).Scan(&fileID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, fmt.Errorf("%s is not present, have you uploaded it?", fileName)
	}
	if err != nil {
		return nil, 0, err
	}
	return s.OpenFileByID(fileID)
}

// DeleteFileByID removes a file and its content.
func (s *Store) DeleteFileByID(fileID string) error {
	result, err := s.main.Exec(`DELETE FROM files WHERE id = ?`, fileID)
	if err != nil {
		return fmt.Errorf("Failed to delete file `%s` - %s", fileID, err)
	}
	if deletedCount, _ := result.RowsAffected(); deletedCount == 0 {
		return fmt.Errorf("Failed to delete file `%s` - %w", fileID, ErrNotFound)
	}

	s.removeFileContent(fileID)
	s.publish(TopicFiles, fileID)
	return nil
}
