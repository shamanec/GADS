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
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"GADS/common/constants"
	"GADS/common/models"
)

func TestGenerateProviderSecret(t *testing.T) {
	secret, secretHash, err := GenerateProviderSecret()
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(secret, constants.ProviderSecretPrefix))
	assert.Equal(t, HashProviderSecret(secret), secretHash)
	assert.NotEqual(t, secret, secretHash, "the stored value must not be the secret itself")

	otherSecret, _, err := GenerateProviderSecret()
	require.NoError(t, err)
	assert.NotEqual(t, secret, otherSecret)
}

func TestProviderAuthMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)

	validSecret, validSecretHash, err := GenerateProviderSecret()
	require.NoError(t, err)

	// Stand in for the providers collection
	originalLookup := lookupProvider
	defer func() { lookupProvider = originalLookup }()
	lookupProvider = func(nickname string) (models.Provider, error) {
		switch nickname {
		case "registered":
			return models.Provider{Nickname: "registered", SecretHash: validSecretHash}, nil
		case "without-secret":
			return models.Provider{Nickname: "without-secret"}, nil
		default:
			return models.Provider{}, errors.New("no documents in result")
		}
	}

	router := gin.New()
	router.Use(ProviderAuthMiddleware())
	router.GET("/whoami", func(c *gin.Context) {
		c.String(http.StatusOK, AuthenticatedProviderNickname(c))
	})

	tests := []struct {
		name          string
		nickname      string
		authorization string
		wantStatus    int
	}{
		{name: "valid credentials", nickname: "registered", authorization: "Bearer " + validSecret, wantStatus: http.StatusOK},
		{name: "wrong secret", nickname: "registered", authorization: "Bearer " + validSecret + "x", wantStatus: http.StatusUnauthorized},
		{name: "secret of another provider's nickname", nickname: "unknown", authorization: "Bearer " + validSecret, wantStatus: http.StatusUnauthorized},
		{name: "provider that has no secret yet", nickname: "without-secret", authorization: "Bearer " + validSecret, wantStatus: http.StatusUnauthorized},
		// An empty stored hash must never match an empty presented secret
		{name: "provider without secret and empty bearer", nickname: "without-secret", authorization: "Bearer ", wantStatus: http.StatusUnauthorized},
		{name: "missing nickname header", nickname: "", authorization: "Bearer " + validSecret, wantStatus: http.StatusUnauthorized},
		{name: "missing authorization header", nickname: "registered", authorization: "", wantStatus: http.StatusUnauthorized},
		{name: "secret without bearer prefix", nickname: "registered", authorization: validSecret, wantStatus: http.StatusUnauthorized},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/whoami", nil)
			if test.nickname != "" {
				req.Header.Set(constants.ProviderNicknameHeader, test.nickname)
			}
			if test.authorization != "" {
				req.Header.Set("Authorization", test.authorization)
			}
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)

			assert.Equal(t, test.wantStatus, recorder.Code)
			if test.wantStatus == http.StatusOK {
				assert.Equal(t, test.nickname, recorder.Body.String(), "handlers must see the authenticated nickname")
			}
		})
	}
}
