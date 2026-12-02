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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"GADS/common/db"
)

func setupTestRouter(secretStore *SecretStore) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()

	// Create a mock middleware that puts the URL parameter ID in the context
	router.Use(func(c *gin.Context) {
		// Simulate the behavior that getURLParam expects
		idParam := c.Param("id")
		if idParam != "" {
			vars := map[string]string{"id": idParam}
			c.Set("urlParams", vars)
		}
		c.Next()
	})

	// Add routes
	router.GET("/admin/secret-keys/history", gin.WrapF(AdminSecretKeyHistoryHandler(secretStore)))
	router.GET("/admin/secret-keys/history/:id", gin.WrapF(AdminSecretKeyHistoryByIDHandler(secretStore)))

	return router
}

func TestAdminSecretKeyHistoryHandler(t *testing.T) {
	secretStore := newTestSecretStore(t)
	auditStore := secretStore.GetSecretKeyAuditStore()

	// Add some test records to the audit log
	logs := []SecretKeyAuditLog{
		{
			ID:            db.NewID(),
			Username:      "user1@example.com",
			SecretKeyID:   db.NewID(),
			Origin:        "test-origin-1",
			Action:        "create",
			Timestamp:     time.Now().Add(-1 * time.Hour),
			IsDefault:     true,
			Justification: "Test log 1",
		},
		{
			ID:            db.NewID(),
			Username:      "user2@example.com",
			SecretKeyID:   db.NewID(),
			Origin:        "test-origin-2",
			Action:        "update",
			Timestamp:     time.Now().Add(-2 * time.Hour),
			IsDefault:     false,
			Justification: "Test log 2",
		},
	}

	// Insert test records
	for logIndex := range logs {
		require.NoError(t, auditStore.LogAction(&logs[logIndex]))
	}

	// Create test router
	router := setupTestRouter(secretStore)

	t.Run("Should return all logs", func(t *testing.T) {
		w := httptest.NewRecorder()
		req, _ := http.NewRequest("GET", "/admin/secret-keys/history", nil)
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)

		var response map[string]interface{}
		json.Unmarshal(w.Body.Bytes(), &response)

		// Verify the response
		items, ok := response["items"].([]interface{})
		assert.True(t, ok)
		assert.Equal(t, 2, len(items))
		assert.Equal(t, float64(2), response["total"])
		assert.Equal(t, float64(1), response["page"])
		assert.Equal(t, float64(10), response["limit"])
	})

	t.Run("Should filter by origin", func(t *testing.T) {
		w := httptest.NewRecorder()
		req, _ := http.NewRequest("GET", "/admin/secret-keys/history?origin=test-origin-1", nil)
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)

		var response map[string]interface{}
		json.Unmarshal(w.Body.Bytes(), &response)

		// Verify the response
		items, ok := response["items"].([]interface{})
		assert.True(t, ok)
		assert.Equal(t, 1, len(items))
		assert.Equal(t, float64(1), response["total"])
	})

	t.Run("Should filter by action", func(t *testing.T) {
		w := httptest.NewRecorder()
		req, _ := http.NewRequest("GET", "/admin/secret-keys/history?action=update", nil)
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)

		var response map[string]interface{}
		json.Unmarshal(w.Body.Bytes(), &response)

		// Verify the response
		items, ok := response["items"].([]interface{})
		assert.True(t, ok)
		assert.Equal(t, 1, len(items))
		assert.Equal(t, float64(1), response["total"])
	})
}

func TestAdminSecretKeyHistoryByIDHandler(t *testing.T) {
	secretStore := newTestSecretStore(t)

	// Create a known ID for testing
	logID := db.NewID()

	// Add a test record with the known ID
	log := SecretKeyAuditLog{
		ID:            logID,
		Username:      "user1@example.com",
		SecretKeyID:   db.NewID(),
		Origin:        "test-origin",
		Action:        "create",
		Timestamp:     time.Now(),
		IsDefault:     true,
		Justification: "Test log for ID lookup",
	}

	// Insert test record
	require.NoError(t, secretStore.GetSecretKeyAuditStore().LogAction(&log))

	// Create test router
	router := setupTestRouter(secretStore)

	t.Run("Should return a specific log by ID", func(t *testing.T) {
		w := httptest.NewRecorder()
		req, _ := http.NewRequest("GET", "/admin/secret-keys/history/"+logID, nil)
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)

		var response SecretKeyAuditLog
		json.Unmarshal(w.Body.Bytes(), &response)

		// Verify the response
		assert.Equal(t, logID, response.ID)
		assert.Equal(t, "user1@example.com", response.Username)
		assert.Equal(t, "test-origin", response.Origin)
		assert.Equal(t, "create", response.Action)
		assert.Equal(t, "Test log for ID lookup", response.Justification)
	})

	t.Run("Should return 404 for invalid ID", func(t *testing.T) {
		invalidID := db.NewID()
		w := httptest.NewRecorder()
		req, _ := http.NewRequest("GET", "/admin/secret-keys/history/"+invalidID, nil)
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNotFound, w.Code)

		var response map[string]interface{}
		json.Unmarshal(w.Body.Bytes(), &response)

		// Verify the response
		assert.Equal(t, "Audit log not found", response["error"])
	})
}
