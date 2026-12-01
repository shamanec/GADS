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
	"GADS/common/api"
	"GADS/common/constants"
	"GADS/common/db"
	"GADS/common/models"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
)

// providerNicknameContextKey is the gin context key holding the nickname of the
// provider that authenticated the current request
const providerNicknameContextKey = "provider_nickname"

// lookupProvider fetches the provider record holding the secret hash.
// A variable so the middleware can be tested without a database.
var lookupProvider = func(nickname string) (models.Provider, error) {
	return db.GlobalMongoStore.GetProvider(nickname)
}

// GenerateProviderSecret creates a new random provider secret and the hash to store for it.
// The secret itself is never persisted - only the provider operator gets to see it once.
func GenerateProviderSecret() (secret string, secretHash string, err error) {
	randomBytes := make([]byte, 32)
	if _, err := rand.Read(randomBytes); err != nil {
		return "", "", fmt.Errorf("failed to generate provider secret - %s", err)
	}
	secret = constants.ProviderSecretPrefix + base64.RawURLEncoding.EncodeToString(randomBytes)
	return secret, HashProviderSecret(secret), nil
}

// HashProviderSecret returns the hex SHA-256 of a provider secret. The secret is
// 32 random bytes so a fast hash is enough - there is nothing to brute force.
func HashProviderSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// ProviderAuthMiddleware authenticates requests coming from a provider instance.
// The provider identifies itself with its nickname and proves it with its secret.
// It applies regardless of the hub `--auth` flag - provider endpoints hand out
// configuration and files and accept device state, so they are never left open.
func ProviderAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		nickname := c.GetHeader(constants.ProviderNicknameHeader)
		authHeader := c.GetHeader("Authorization")
		secret, hasBearerPrefix := strings.CutPrefix(authHeader, "Bearer ")
		if nickname == "" || !hasBearerPrefix || secret == "" {
			api.AbortUnauthorized(c, "Provider nickname and secret are required")
			return
		}

		provider, err := lookupProvider(nickname)
		if err != nil || provider.Nickname == "" || provider.SecretHash == "" {
			// Same answer for an unknown provider and one without a secret yet, so the
			// endpoint does not reveal which provider nicknames exist
			api.AbortUnauthorized(c, "Invalid provider credentials")
			return
		}

		presentedHash := HashProviderSecret(secret)
		if subtle.ConstantTimeCompare([]byte(presentedHash), []byte(provider.SecretHash)) != 1 {
			api.AbortUnauthorized(c, "Invalid provider credentials")
			return
		}

		SetAuthenticatedProviderNickname(c, nickname)
		c.Next()
	}
}

// SetAuthenticatedProviderNickname marks the request as coming from the given provider.
// Called by ProviderAuthMiddleware once the secret checked out; exported so handler
// tests can stand in for the middleware.
func SetAuthenticatedProviderNickname(c *gin.Context, nickname string) {
	c.Set(providerNicknameContextKey, nickname)
}

// AuthenticatedProviderNickname returns the nickname of the provider that
// authenticated the request. Handlers must use it instead of any nickname in the
// request body, which the provider could set to anything.
func AuthenticatedProviderNickname(c *gin.Context) string {
	return c.GetString(providerNicknameContextKey)
}
