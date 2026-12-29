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
	"crypto/rand"
	"errors"
	"fmt"
	"sync"

	"github.com/golang-jwt/jwt/v4"
)

// signingKeyLength is the size in bytes of the HS256 key tokens are signed with
const signingKeyLength = 32

// The key the hub signs and validates its tokens with. It lives only in memory:
// every token is bound to a session and sessions are in memory too, so a hub
// restart invalidates all tokens anyway and there is nothing worth persisting
var (
	signingKey     []byte
	signingKeyOnce sync.Once
)

// TokenIssuer is the `iss` claim stamped on every token the hub issues. Tokens
// from any other issuer are refused.
const TokenIssuer = "gads"

// JWTClaims defines the structure of claims in the JWT token
type JWTClaims struct {
	jwt.RegisteredClaims
	Username string   `json:"username"`
	Role     string   `json:"role"`
	Scope    []string `json:"scope"`
	// SessionID points at the session this token was issued for. The session is
	// what decides whether the token still works - see session.go
	SessionID string `json:"sid,omitempty"`
}

// getSigningKey returns the hub's signing key, generating it on first use
func getSigningKey() []byte {
	signingKeyOnce.Do(func() {
		key := make([]byte, signingKeyLength)
		if _, err := rand.Read(key); err != nil {
			// crypto/rand never fails on supported platforms - if it does, nothing
			// security related can work, so there is no sensible way to continue
			panic(fmt.Sprintf("failed to generate the JWT signing key - %s", err))
		}
		signingKey = key
	})

	return signingKey
}

// GenerateJWT starts a user session and returns a token for it. The token stops
// working as soon as that session is gone, so its own expiry is only a backstop
// for the absolute session age
func GenerateJWT(username, role string, scope []string) (string, error) {
	return generateSessionJWT(CreateSession(username, ""), role, scope)
}

// GenerateClientCredentialsJWT starts a session for a machine client authenticated
// through the OAuth2 client credentials flow and returns a token for it. Those
// sessions have no absolute age limit - the client holds a secret and could
// authenticate again at any time anyway
func GenerateClientCredentialsJWT(clientID, username, role string, scope []string) (string, error) {
	return generateSessionJWT(CreateSession(username, clientID), role, scope)
}

// generateSessionJWT signs a token bound to a session
func generateSessionJWT(session *Session, role string, scope []string) (string, error) {
	claims := JWTClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   session.Username,
			ExpiresAt: sessionTokenExpiry(session),
			IssuedAt:  jwt.NewNumericDate(session.AuthTime),
			Issuer:    TokenIssuer,
		},
		Username:  session.Username,
		Role:      role,
		Scope:     scope,
		SessionID: session.ID,
	}

	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(getSigningKey())
}

// sessionTokenExpiry returns the `exp` claim for a session token. The session is
// what actually ends a login, so the only expiry worth signing into the token is
// the absolute session age - sessions without one get a token without an expiry
func sessionTokenExpiry(session *Session) *jwt.NumericDate {
	maxAge := MaxSessionAge()
	if session.ClientID != "" || maxAge <= 0 {
		return nil
	}

	return jwt.NewNumericDate(session.AuthTime.Add(maxAge))
}

// ValidateJWT checks that the token was signed by this hub and returns its claims.
// It does not look at the session behind the token - see GetClaimsFromRequest
func ValidateJWT(tokenString string) (*JWTClaims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &JWTClaims{}, func(token *jwt.Token) (any, error) {
		// Only accept the algorithm the hub signs with, so a token cannot pick
		// another one (e.g. `none`) to get around the signature check
		if token.Method != jwt.SigningMethodHS256 {
			return nil, errors.New("invalid signing method")
		}
		return getSigningKey(), nil
	})
	if err != nil {
		return nil, err
	}

	claims, ok := token.Claims.(*JWTClaims)
	if !ok || !token.Valid {
		return nil, errors.New("invalid token")
	}

	if claims.Issuer != TokenIssuer {
		return nil, errors.New("token was not issued by GADS")
	}

	return claims, nil
}

// ExtractTokenFromBearer extracts the JWT token from an Authorization Bearer header
func ExtractTokenFromBearer(authHeader string) (string, error) {
	if len(authHeader) < 7 || authHeader[:7] != "Bearer " {
		return "", errors.New("invalid Authorization header format")
	}
	return authHeader[7:], nil
}
