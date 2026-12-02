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
	"math"
	"time"
)

// ErrAuditLogNotFound is returned when the requested audit record does not exist.
var ErrAuditLogNotFound = errors.New("audit log not found")

// SecretKeyAuditLog represents an audit record for Secret Key operations
type SecretKeyAuditLog struct {
	ID            string    `bson:"_id,omitempty" json:"id,omitempty"`
	Username      string    `bson:"username" json:"user"`
	SecretKeyID   string    `bson:"secret_key_id" json:"secret_key_id"`
	Origin        string    `bson:"origin" json:"origin"`
	Action        string    `bson:"action" json:"action"` // "create", "update", "disable"
	Timestamp     time.Time `bson:"timestamp" json:"timestamp"`
	IsDefault     bool      `bson:"is_default" json:"is_default"`
	PreviousKey   *string   `bson:"previous_key,omitempty" json:"-"` // Not exposed in API for security reasons
	NewKey        *string   `bson:"new_key,omitempty" json:"-"`      // Not exposed in API for security reasons
	Justification string    `bson:"justification,omitempty" json:"justification,omitempty"`
}

// SecretKeyAuditStore manages audit records for Secret Keys.
// The records live in the `secret_key_audit_logs` table of the hub's configuration database.
type SecretKeyAuditStore struct {
	database *sql.DB
}

// NewSecretKeyAuditStore creates a new AuditStore instance
func NewSecretKeyAuditStore(database *sql.DB) *SecretKeyAuditStore {
	return &SecretKeyAuditStore{
		database: database,
	}
}

// The key values are excluded from an audit record's JSON, so they are stored in their
// own columns and put back on the record when it is read.
const auditLogColumns = `data, previous_key, new_key`

func scanAuditLog(row interface{ Scan(dest ...any) error }) (SecretKeyAuditLog, error) {
	var encoded string
	var previousKey, newKey sql.NullString
	if err := row.Scan(&encoded, &previousKey, &newKey); err != nil {
		return SecretKeyAuditLog{}, err
	}

	var auditLog SecretKeyAuditLog
	if err := json.Unmarshal([]byte(encoded), &auditLog); err != nil {
		return SecretKeyAuditLog{}, err
	}
	if previousKey.Valid {
		auditLog.PreviousKey = &previousKey.String
	}
	if newKey.Valid {
		auditLog.NewKey = &newKey.String
	}
	return auditLog, nil
}

// LogAction records a Secret Key change action
func (a *SecretKeyAuditStore) LogAction(auditLog *SecretKeyAuditLog) error {
	// Set timestamp if not defined
	if auditLog.Timestamp.IsZero() {
		auditLog.Timestamp = time.Now()
	}
	if auditLog.ID == "" {
		auditLog.ID = db.NewID()
	}

	encoded, err := json.Marshal(auditLog)
	if err != nil {
		return err
	}
	_, err = a.database.Exec(`
		INSERT INTO secret_key_audit_logs (id, username, origin, action, timestamp, previous_key, new_key, data)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		auditLog.ID, auditLog.Username, auditLog.Origin, auditLog.Action, auditLog.Timestamp.UnixMilli(),
		auditLog.PreviousKey, auditLog.NewKey, string(encoded))
	return err
}

// GetHistory retrieves history with pagination and filters, most recent first.
// Supported filters: `origin`, `action` and `username` (exact match), `from_date` and
// `to_date` (time.Time, inclusive). Unknown filters are ignored.
func (a *SecretKeyAuditStore) GetHistory(page, limit int, filters map[string]interface{}) ([]SecretKeyAuditLog, int64, error) {
	whereClause := ` WHERE 1 = 1`
	var filterArgs []any

	for filterName, filterValue := range filters {
		switch filterName {
		case "origin", "action", "username":
			whereClause += ` AND ` + filterName + ` = ?`
			filterArgs = append(filterArgs, filterValue)
		case "user_id":
			// The API calls the filter `user_id`, the record stores the username
			whereClause += ` AND username = ?`
			filterArgs = append(filterArgs, filterValue)
		case "from_date":
			if fromDate, ok := filterValue.(time.Time); ok {
				whereClause += ` AND timestamp >= ?`
				filterArgs = append(filterArgs, fromDate.UnixMilli())
			}
		case "to_date":
			if toDate, ok := filterValue.(time.Time); ok {
				whereClause += ` AND timestamp <= ?`
				filterArgs = append(filterArgs, toDate.UnixMilli())
			}
		}
	}

	// Count total records (without pagination)
	var total int64
	err := a.database.QueryRow(`SELECT COUNT(*) FROM secret_key_audit_logs`+whereClause, filterArgs...).Scan(&total)
	if err != nil {
		return nil, 0, err
	}

	pageArgs := append(append([]any{}, filterArgs...), limit, (page-1)*limit)
	rows, err := a.database.Query(
		`SELECT `+auditLogColumns+` FROM secret_key_audit_logs`+whereClause+` ORDER BY timestamp DESC, rowid DESC LIMIT ? OFFSET ?`,
		pageArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var auditLogs []SecretKeyAuditLog
	for rows.Next() {
		auditLog, err := scanAuditLog(rows)
		if err != nil {
			return nil, 0, err
		}
		auditLogs = append(auditLogs, auditLog)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	return auditLogs, total, nil
}

// GetAuditLogByID retrieves a specific record, or ErrAuditLogNotFound
func (a *SecretKeyAuditStore) GetAuditLogByID(id string) (*SecretKeyAuditLog, error) {
	auditLog, err := scanAuditLog(a.database.QueryRow(
		`SELECT `+auditLogColumns+` FROM secret_key_audit_logs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAuditLogNotFound
	}
	if err != nil {
		return nil, err
	}
	return &auditLog, nil
}

// FormatHistoryResponse formats the API response with pagination
func FormatHistoryResponse(logs []SecretKeyAuditLog, total int64, page, limit int) map[string]interface{} {
	totalPages := int(math.Ceil(float64(total) / float64(limit)))

	return map[string]interface{}{
		"items": logs,
		"total": total,
		"page":  page,
		"limit": limit,
		"pages": totalPages,
	}
}
