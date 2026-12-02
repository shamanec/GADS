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
	"slices"
)

var (
	ErrInvalidPagination = errors.New("invalid pagination parameters")
	ErrAggregationFailed = errors.New("aggregation query failed")
)

const workspaceColumns = `id, name, description, tenant, is_default`

// rowScanner is satisfied by both *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanWorkspace(row rowScanner) (models.Workspace, error) {
	var workspace models.Workspace
	err := row.Scan(&workspace.ID, &workspace.Name, &workspace.Description, &workspace.Tenant, &workspace.IsDefault)
	return workspace, err
}

func (s *Store) queryWorkspace(query string, args ...any) (models.Workspace, error) {
	workspace, err := scanWorkspace(s.main.QueryRow(query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return models.Workspace{}, ErrNotFound
	}
	return workspace, err
}

func (s *Store) queryWorkspaces(query string, args ...any) ([]models.Workspace, error) {
	rows, err := s.main.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	workspaces := []models.Workspace{}
	for rows.Next() {
		workspace, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		workspaces = append(workspaces, workspace)
	}
	return workspaces, rows.Err()
}

// AddWorkspace stores a new workspace and sets its generated ID on the passed value.
// An ID that is already set is kept - records imported from MongoDB keep theirs.
func (s *Store) AddWorkspace(workspace *models.Workspace) error {
	if workspace.ID == "" {
		workspace.ID = NewID()
	}
	_, err := s.main.Exec(`
		INSERT INTO workspaces (id, name, description, tenant, is_default, position)
		VALUES (?, ?, ?, ?, ?, (SELECT COALESCE(MAX(position), 0) + 1 FROM workspaces))`,
		workspace.ID, workspace.Name, workspace.Description, workspace.Tenant, boolToInt(workspace.IsDefault))
	if err != nil {
		return err
	}
	s.publish(TopicWorkspaces, workspace.ID)
	return nil
}

// UpdateWorkspace changes the name, description and tenant of a workspace.
func (s *Store) UpdateWorkspace(workspace *models.Workspace) error {
	_, err := s.main.Exec(`UPDATE workspaces SET name = ?, description = ?, tenant = ? WHERE id = ?`,
		workspace.Name, workspace.Description, workspace.Tenant, workspace.ID)
	if err != nil {
		return err
	}
	s.publish(TopicWorkspaces, workspace.ID)
	return nil
}

func (s *Store) DeleteWorkspace(id string) error {
	if _, err := s.main.Exec(`DELETE FROM workspaces WHERE id = ?`, id); err != nil {
		return err
	}
	s.publish(TopicWorkspaces, id)
	return nil
}

func (s *Store) GetWorkspaces() ([]models.Workspace, error) {
	return s.queryWorkspaces(`SELECT ` + workspaceColumns + ` FROM workspaces ORDER BY position`)
}

func (s *Store) WorkspaceHasDevices(workspaceID string) bool {
	var hasDevices bool
	err := s.main.QueryRow(`SELECT EXISTS (SELECT 1 FROM devices WHERE workspace_id = ?)`, workspaceID).Scan(&hasDevices)
	return err == nil && hasDevices
}

func (s *Store) WorkspaceHasUsers(workspaceID string) bool {
	var hasUsers bool
	// The workspaces of a user are an array inside its JSON
	err := s.main.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM users, json_each(users.data, '$.workspace_ids') AS user_workspace
			WHERE user_workspace.value = ?
		)`, workspaceID).Scan(&hasUsers)
	return err == nil && hasUsers
}

func (s *Store) GetWorkspaceByID(workspaceID string) (models.Workspace, error) {
	return s.queryWorkspace(`SELECT `+workspaceColumns+` FROM workspaces WHERE id = ?`, workspaceID)
}

func (s *Store) GetWorkspaceByName(workspaceName string) (models.Workspace, error) {
	return s.queryWorkspace(`SELECT `+workspaceColumns+` FROM workspaces WHERE name = ? ORDER BY position LIMIT 1`, workspaceName)
}

func (s *Store) GetDefaultWorkspace() (models.Workspace, error) {
	return s.queryWorkspace(`SELECT ` + workspaceColumns + ` FROM workspaces WHERE is_default = 1 ORDER BY position LIMIT 1`)
}

// workspaceSearchFilter builds the WHERE clause shared by the paginated workspace
// listings: a case-insensitive text search over name, description and tenant, and an
// optional exact tenant match. Empty values do not filter.
func workspaceSearchFilter(search, tenant string) (string, []any) {
	whereClause := ` WHERE 1 = 1`
	var args []any

	if search != "" {
		pattern := "%" + escapeLike(search) + "%"
		whereClause += ` AND (name LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\' OR tenant LIKE ? ESCAPE '\')`
		args = append(args, pattern, pattern, pattern)
	}
	if tenant != "" {
		whereClause += ` AND tenant = ?`
		args = append(args, tenant)
	}
	return whereClause, args
}

func (s *Store) GetWorkspacesPaginated(page, limit int, search string) ([]models.Workspace, int64) {
	whereClause, filterArgs := workspaceSearchFilter(search, "")

	var workspaceCount int64
	err := s.main.QueryRow(`SELECT COUNT(*) FROM workspaces`+whereClause, filterArgs...).Scan(&workspaceCount)
	if err != nil {
		return []models.Workspace{}, 0
	}

	pageArgs := append(slices.Clone(filterArgs), limit, (page-1)*limit)
	workspaces, err := s.queryWorkspaces(
		`SELECT `+workspaceColumns+` FROM workspaces`+whereClause+` ORDER BY position LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return []models.Workspace{}, 0
	}
	return workspaces, workspaceCount
}

// GetUserWorkspaces returns the workspaces the user is assigned to.
func (s *Store) GetUserWorkspaces(username string) []models.Workspace {
	user, err := s.GetUser(username)
	if err != nil {
		return []models.Workspace{}
	}

	dbWorkspaces, err := s.GetWorkspaces()
	if err != nil {
		return []models.Workspace{}
	}

	userWorkspaces := []models.Workspace{}
	for _, dbWorkspace := range dbWorkspaces {
		if slices.Contains(user.WorkspaceIDs, dbWorkspace.ID) {
			userWorkspaces = append(userWorkspaces, dbWorkspace)
		}
	}
	return userWorkspaces
}

// GetWorkspacesWithDeviceCount returns a page of workspaces, each with the number of
// devices assigned to it, and the total number of workspaces matching the filter.
func (s *Store) GetWorkspacesWithDeviceCount(page, limit int, search, tenant string) ([]models.WorkspaceWithDeviceCount, int64, error) {
	if page < 1 || limit < 1 || limit > 1000 {
		return nil, 0, ErrInvalidPagination
	}

	whereClause, filterArgs := workspaceSearchFilter(search, tenant)

	pageArgs := append(slices.Clone(filterArgs), limit, (page-1)*limit)
	rows, err := s.main.Query(`
		SELECT `+workspaceColumns+`,
			(SELECT COUNT(*) FROM devices WHERE devices.workspace_id = workspaces.id) AS device_count
		FROM workspaces`+whereClause+` ORDER BY position LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %v", ErrAggregationFailed, err)
	}
	defer rows.Close()

	workspaces := []models.WorkspaceWithDeviceCount{}
	for rows.Next() {
		var workspace models.WorkspaceWithDeviceCount
		err := rows.Scan(&workspace.ID, &workspace.Name, &workspace.Description, &workspace.Tenant, &workspace.IsDefault, &workspace.DeviceCount)
		if err != nil {
			return nil, 0, fmt.Errorf("%w: %v", ErrAggregationFailed, err)
		}
		workspaces = append(workspaces, workspace)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("%w: %v", ErrAggregationFailed, err)
	}

	var totalCount int64
	err = s.main.QueryRow(`SELECT COUNT(*) FROM workspaces`+whereClause, filterArgs...).Scan(&totalCount)
	if err != nil {
		return workspaces, 0, fmt.Errorf("failed to get total count: %v", err)
	}
	return workspaces, totalCount, nil
}
