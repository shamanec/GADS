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
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateAndValidateJWT(t *testing.T) {
	token, err := GenerateJWT("testuser", "user", []string{"user"})
	require.NoError(t, err)
	require.NotEmpty(t, token)

	claims, err := ValidateJWT(token)
	require.NoError(t, err)
	assert.Equal(t, "testuser", claims.Username)
	assert.Equal(t, "user", claims.Role)
	assert.Equal(t, []string{"user"}, claims.Scope)
	assert.Equal(t, TokenIssuer, claims.Issuer)
	assert.NotEmpty(t, claims.SessionID)
}

func TestSigningKeyIsStable(t *testing.T) {
	firstKey := getSigningKey()
	assert.Len(t, firstKey, signingKeyLength)
	assert.Equal(t, firstKey, getSigningKey())
}

// signTestToken signs arbitrary claims, so tests can build tokens the hub would not issue
func signTestToken(t *testing.T, method jwt.SigningMethod, claims jwt.MapClaims, key any) string {
	t.Helper()
	tokenString, err := jwt.NewWithClaims(method, claims).SignedString(key)
	require.NoError(t, err)
	return tokenString
}

func TestValidateJWTRejectsForeignTokens(t *testing.T) {
	validClaims := func() jwt.MapClaims {
		return jwt.MapClaims{
			"iss":      TokenIssuer,
			"username": "testuser",
			"role":     "admin",
			"exp":      time.Now().Add(time.Hour).Unix(),
		}
	}

	t.Run("signed with another key", func(t *testing.T) {
		tokenString := signTestToken(t, jwt.SigningMethodHS256, validClaims(), []byte("some-other-key"))
		_, err := ValidateJWT(tokenString)
		assert.Error(t, err)
	})

	t.Run("issued by someone else", func(t *testing.T) {
		claims := validClaims()
		claims["iss"] = "https://auth.example.com"
		tokenString := signTestToken(t, jwt.SigningMethodHS256, claims, getSigningKey())
		_, err := ValidateJWT(tokenString)
		assert.Error(t, err)
	})

	t.Run("without an issuer", func(t *testing.T) {
		claims := validClaims()
		delete(claims, "iss")
		tokenString := signTestToken(t, jwt.SigningMethodHS256, claims, getSigningKey())
		_, err := ValidateJWT(tokenString)
		assert.Error(t, err)
	})

	t.Run("another HMAC algorithm", func(t *testing.T) {
		tokenString := signTestToken(t, jwt.SigningMethodHS512, validClaims(), getSigningKey())
		_, err := ValidateJWT(tokenString)
		assert.Error(t, err)
	})

	t.Run("unsigned", func(t *testing.T) {
		tokenString := signTestToken(t, jwt.SigningMethodNone, validClaims(), jwt.UnsafeAllowNoneSignatureType)
		_, err := ValidateJWT(tokenString)
		assert.Error(t, err)
	})

	t.Run("expired", func(t *testing.T) {
		claims := validClaims()
		claims["exp"] = time.Now().Add(-time.Minute).Unix()
		tokenString := signTestToken(t, jwt.SigningMethodHS256, claims, getSigningKey())
		_, err := ValidateJWT(tokenString)
		assert.Error(t, err)
	})

	t.Run("garbage", func(t *testing.T) {
		_, err := ValidateJWT("not-a-token")
		assert.Error(t, err)
	})
}

func TestExtractTokenFromBearer(t *testing.T) {
	testCases := []struct {
		name        string
		authHeader  string
		expectToken string
		expectError bool
	}{
		{
			name:        "Valid Bearer Token",
			authHeader:  "Bearer abcdef123456",
			expectToken: "abcdef123456",
			expectError: false,
		},
		{
			name:        "Invalid Format - No Bearer Prefix",
			authHeader:  "abcdef123456",
			expectToken: "",
			expectError: true,
		},
		{
			name:        "Invalid Format - Empty",
			authHeader:  "",
			expectToken: "",
			expectError: true,
		},
		{
			name:        "Invalid Format - Just Bearer",
			authHeader:  "Bearer",
			expectToken: "",
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			token, err := ExtractTokenFromBearer(tc.authHeader)

			if tc.expectError {
				assert.Error(t, err)
				assert.Empty(t, token)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectToken, token)
			}
		})
	}
}
