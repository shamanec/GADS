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
	"encoding/json"
	"errors"
	"reflect"
	"strings"
)

// Records are stored as JSON using the `json` struct tags. The `bson` tags the models
// carry from the MongoDB days still say what is persisted: a field tagged `bson:"-"`
// is runtime state and must not be written to the database.

// encodeRecord returns the JSON stored for a record, leaving out its runtime-only fields.
func encodeRecord[T any](record T) (string, error) {
	persisted := record
	clearRuntimeFields(reflect.ValueOf(&persisted).Elem())

	encoded, err := json.Marshal(persisted)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// clearRuntimeFields zeroes the struct fields tagged `bson:"-"`, descending into nested structs.
func clearRuntimeFields(value reflect.Value) {
	if value.Kind() != reflect.Struct {
		return
	}
	valueType := value.Type()
	for fieldIndex := range value.NumField() {
		field := value.Field(fieldIndex)
		if !field.CanSet() {
			continue
		}
		bsonTag := valueType.Field(fieldIndex).Tag.Get("bson")
		if strings.Split(bsonTag, ",")[0] == "-" {
			field.SetZero()
			continue
		}
		clearRuntimeFields(field)
	}
}

// decodeRecord parses the JSON stored for a record.
func decodeRecord[T any](encoded string) (T, error) {
	var record T
	err := json.Unmarshal([]byte(encoded), &record)
	return record, err
}

// queryRecord returns the record stored in the first column of the single row the
// query selects, or ErrNotFound when the query selects nothing.
func queryRecord[T any](database *sql.DB, query string, args ...any) (T, error) {
	var encoded string
	err := database.QueryRow(query, args...).Scan(&encoded)
	if errors.Is(err, sql.ErrNoRows) {
		var empty T
		return empty, ErrNotFound
	}
	if err != nil {
		var empty T
		return empty, err
	}
	return decodeRecord[T](encoded)
}

// queryRecords returns the records stored in the first column of every row the query selects.
func queryRecords[T any](database *sql.DB, query string, args ...any) ([]T, error) {
	rows, err := database.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	records := []T{}
	for rows.Next() {
		var encoded string
		if err := rows.Scan(&encoded); err != nil {
			return nil, err
		}
		record, err := decodeRecord[T](encoded)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

// modifyRecord reads the record the select query returns, lets modify change it and
// writes it back with the update query - whose first parameter is the new JSON,
// followed by the same arguments as the select. It runs in one transaction, so two
// concurrent modifications cannot overwrite each other's changes.
func modifyRecord[T any](database *sql.DB, selectQuery, updateQuery string, modify func(record *T), args ...any) error {
	transaction, err := database.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback() //nolint:errcheck // a no-op after a successful commit

	var encoded string
	err = transaction.QueryRow(selectQuery, args...).Scan(&encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	record, err := decodeRecord[T](encoded)
	if err != nil {
		return err
	}
	modify(&record)

	updated, err := encodeRecord(record)
	if err != nil {
		return err
	}
	updateArgs := append([]any{updated}, args...)
	if _, err := transaction.Exec(updateQuery, updateArgs...); err != nil {
		return err
	}
	return transaction.Commit()
}

// escapeLike escapes the wildcard characters of a LIKE pattern, to be used with `ESCAPE '\'`.
func escapeLike(text string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(text)
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
