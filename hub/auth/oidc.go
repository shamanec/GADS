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
	"GADS/common/models"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/mongo"
	"golang.org/x/oauth2"
)

// OIDCConfig configures single sign-on through an OpenID Connect provider.
// Only members of UserGroup or AdminGroup may sign in; AdminGroup members get
// the admin role, everyone else the user role. The role is taken from the
// provider on every login, so removing someone from a group takes effect the
// next time they sign in.
type OIDCConfig struct {
	Issuer        string
	ClientID      string
	ClientSecret  string
	RedirectURL   string
	Scopes        []string
	UsernameClaim string
	GroupsClaim   string
	UserGroup     string
	AdminGroup    string
	ButtonLabel   string
}

const (
	oidcLoginPath    = "/auth/oidc/login"
	oidcCallbackPath = "/auth/oidc/callback"
	oidcButtonPath   = "/auth/oidc/button.js"
	oidcCookieName   = "gads_oidc"
	oidcCookieTTL    = 10 * time.Minute
)

var (
	oidcCfg *OIDCConfig

	// The provider is discovered on first use rather than at startup, so the
	// hub still comes up (and password logins still work) while the identity
	// provider is unreachable.
	oidcMu       sync.Mutex
	oidcProvider *oidc.Provider
	oidcVerifier *oidc.IDTokenVerifier
)

// ConfigureOIDC enables single sign-on. It is a no-op when cfg.Issuer is empty.
func ConfigureOIDC(cfg OIDCConfig) error {
	if cfg.Issuer == "" {
		return nil
	}
	if cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.RedirectURL == "" {
		return errors.New("--oidc-issuer needs --oidc-client-id, --oidc-redirect-url and a client secret")
	}
	if cfg.UserGroup == "" && cfg.AdminGroup == "" {
		return errors.New("--oidc-issuer needs --oidc-user-group and/or --oidc-admin-group, otherwise nobody could sign in")
	}
	if _, err := url.Parse(cfg.RedirectURL); err != nil {
		return fmt.Errorf("invalid --oidc-redirect-url: %w", err)
	}
	if cfg.UsernameClaim == "" {
		cfg.UsernameClaim = "preferred_username"
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{oidc.ScopeOpenID, "profile", "email", "groups"}
	}
	if cfg.ButtonLabel == "" {
		cfg.ButtonLabel = "Log in with SSO"
	}
	oidcCfg = &cfg
	return nil
}

func OIDCEnabled() bool {
	return oidcCfg != nil
}

// RegisterOIDCRoutes adds the login, callback and button script endpoints.
func RegisterOIDCRoutes(r gin.IRoutes) {
	if !OIDCEnabled() {
		return
	}
	r.GET(oidcLoginPath, oidcLoginHandler)
	r.GET(oidcCallbackPath, oidcCallbackHandler)
	r.GET(oidcButtonPath, oidcButtonHandler)
}

// InjectOIDCButton adds the login button script to the UI's index.html.
func InjectOIDCButton(index []byte) []byte {
	if !OIDCEnabled() {
		return index
	}
	tag := `<script src="` + oidcButtonPath + `" defer></script>`
	s := string(index)
	if i := strings.LastIndex(s, "</body>"); i >= 0 {
		return []byte(s[:i] + tag + s[i:])
	}
	return []byte(s + tag)
}

func oidcClient(ctx context.Context) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	oidcMu.Lock()
	defer oidcMu.Unlock()
	if oidcProvider == nil {
		dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		p, err := oidc.NewProvider(dctx, oidcCfg.Issuer)
		if err != nil {
			return nil, nil, fmt.Errorf("discovering %s: %w", oidcCfg.Issuer, err)
		}
		oidcProvider = p
		oidcVerifier = p.Verifier(&oidc.Config{ClientID: oidcCfg.ClientID})
	}
	return &oauth2.Config{
		ClientID:     oidcCfg.ClientID,
		ClientSecret: oidcCfg.ClientSecret,
		RedirectURL:  oidcCfg.RedirectURL,
		Endpoint:     oidcProvider.Endpoint(),
		Scopes:       oidcCfg.Scopes,
	}, oidcVerifier, nil
}

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

type oidcFlowState struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
}

func setFlowCookie(c *gin.Context, value string, maxAge int) {
	secure := strings.HasPrefix(oidcCfg.RedirectURL, "https://")
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     oidcCookieName,
		Value:    value,
		Path:     "/auth/oidc/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func oidcLoginHandler(c *gin.Context) {
	cfg, _, err := oidcClient(c.Request.Context())
	if err != nil {
		slog.Error("OIDC login unavailable", "error", err)
		oidcErrorPage(c, http.StatusBadGateway, "The identity provider is not reachable right now.")
		return
	}

	flow := oidcFlowState{State: randomString(16), Nonce: randomString(16), Verifier: oauth2.GenerateVerifier()}
	raw, _ := json.Marshal(flow)
	setFlowCookie(c, url.QueryEscape(string(raw)), int(oidcCookieTTL.Seconds()))

	c.Redirect(http.StatusFound, cfg.AuthCodeURL(flow.State,
		oidc.Nonce(flow.Nonce), oauth2.S256ChallengeOption(flow.Verifier)))
}

func oidcCallbackHandler(c *gin.Context) {
	ctx := c.Request.Context()
	cfg, verifier, err := oidcClient(ctx)
	if err != nil {
		slog.Error("OIDC callback unavailable", "error", err)
		oidcErrorPage(c, http.StatusBadGateway, "The identity provider is not reachable right now.")
		return
	}

	cookie, err := c.Cookie(oidcCookieName)
	setFlowCookie(c, "", -1)
	var flow oidcFlowState
	if err == nil {
		if raw, uerr := url.QueryUnescape(cookie); uerr == nil {
			err = json.Unmarshal([]byte(raw), &flow)
		} else {
			err = uerr
		}
	}
	if err != nil || flow.State == "" || c.Query("state") != flow.State {
		oidcErrorPage(c, http.StatusBadRequest, "The sign-in attempt expired or did not start here. Please try again.")
		return
	}
	if e := c.Query("error"); e != "" {
		oidcErrorPage(c, http.StatusUnauthorized, "Sign-in was cancelled or refused: "+e)
		return
	}

	tok, err := cfg.Exchange(ctx, c.Query("code"), oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		slog.Error("OIDC code exchange failed", "error", err)
		oidcErrorPage(c, http.StatusUnauthorized, "Sign-in failed.")
		return
	}
	rawID, ok := tok.Extra("id_token").(string)
	if !ok {
		oidcErrorPage(c, http.StatusUnauthorized, "Sign-in failed: no ID token.")
		return
	}
	idToken, err := verifier.Verify(ctx, rawID)
	if err != nil || idToken.Nonce != flow.Nonce {
		slog.Error("OIDC ID token rejected", "error", err)
		oidcErrorPage(c, http.StatusUnauthorized, "Sign-in failed.")
		return
	}

	var claims map[string]any
	if err := idToken.Claims(&claims); err != nil {
		oidcErrorPage(c, http.StatusUnauthorized, "Sign-in failed.")
		return
	}
	// Pocket ID and most providers put groups in the ID token; fall back to the
	// userinfo endpoint for those that only list them there.
	if _, has := claims[oidcCfg.GroupsClaim]; !has {
		if info, err := oidcProvider.UserInfo(ctx, oauth2.StaticTokenSource(tok)); err == nil {
			var extra map[string]any
			if info.Claims(&extra) == nil {
				for k, v := range extra {
					if _, exists := claims[k]; !exists {
						claims[k] = v
					}
				}
			}
		}
	}

	username, _ := claims[oidcCfg.UsernameClaim].(string)
	username = strings.TrimSpace(username)
	if username == "" {
		oidcErrorPage(c, http.StatusForbidden, fmt.Sprintf("Your account has no `%s` claim.", oidcCfg.UsernameClaim))
		return
	}
	// The built-in admin is a local account; SSO must never sign in as it.
	if username == "admin" {
		oidcErrorPage(c, http.StatusForbidden, "The `admin` account cannot sign in through SSO.")
		return
	}

	groups := claimStrings(claims[oidcCfg.GroupsClaim])
	role := ""
	switch {
	case oidcCfg.AdminGroup != "" && slices.Contains(groups, oidcCfg.AdminGroup):
		role = "admin"
	case oidcCfg.UserGroup != "" && slices.Contains(groups, oidcCfg.UserGroup):
		role = "user"
	default:
		slog.Warn("OIDC sign-in refused: not in an allowed group", "username", username, "groups", groups)
		oidcErrorPage(c, http.StatusForbidden, "Your account is not allowed to use GADS.")
		return
	}

	if err := provisionOIDCUser(username, role); err != nil {
		slog.Error("OIDC user provisioning failed", "username", username, "error", err)
		oidcErrorPage(c, http.StatusInternalServerError, "Could not set up your GADS account.")
		return
	}

	defaultTenant, err := db.GlobalMongoStore.GetOrCreateDefaultTenant()
	if err != nil {
		oidcErrorPage(c, http.StatusInternalServerError, "Failed to get default tenant.")
		return
	}
	scopes := []string{"user"}
	if role == "admin" {
		scopes = append(scopes, "admin")
	}
	token, err := GenerateJWT(username, role, defaultTenant, scopes, oidcOrigin())
	if err != nil {
		oidcErrorPage(c, http.StatusInternalServerError, "Failed to generate token.")
		return
	}

	slog.Info("OIDC sign-in", "username", username, "role", role)
	oidcSessionPage(c, token, username, role)
}

// provisionOIDCUser creates the user on first sign-in and keeps its role in
// line with the identity provider afterwards. Workspaces stay as an admin set
// them; a user without any gets the default workspace, as the UI requires.
func provisionOIDCUser(username, role string) error {
	user, err := db.GlobalMongoStore.GetUser(username)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}

	workspaces := user.WorkspaceIDs
	if len(workspaces) == 0 {
		ws, err := db.GlobalMongoStore.GetDefaultWorkspace()
		if err != nil {
			return fmt.Errorf("default workspace: %w", err)
		}
		workspaces = []string{ws.ID}
	}

	if user.Username == "" {
		// A password nobody knows: the account is reachable through SSO only,
		// unless an admin sets one in the UI.
		return db.GlobalMongoStore.AddOrUpdateUser(models.User{
			Username:     username,
			Password:     randomString(32),
			Role:         role,
			WorkspaceIDs: workspaces,
		})
	}
	if user.Role == role && len(user.WorkspaceIDs) > 0 {
		return nil
	}
	return db.GlobalMongoStore.UpdateUserRoleAndWorkspaces(username, role, workspaces)
}

func claimStrings(v any) []string {
	switch t := v.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return t
	case string:
		return strings.FieldsFunc(t, func(r rune) bool { return r == ',' || r == ' ' })
	}
	return nil
}

// oidcOrigin is the UI's origin, which is what the password login records for
// sessions started from the browser.
func oidcOrigin() string {
	u, err := url.Parse(oidcCfg.RedirectURL)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func noStore(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.Header("Referrer-Policy", "no-referrer")
}

var oidcSessionTmpl = template.Must(template.New("s").Parse(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>Signing in…</title></head>
<body><script>
localStorage.setItem('accessToken', {{.Token}});
localStorage.setItem('username', {{.Username}});
localStorage.setItem('userRole', {{.Role}});
window.location.replace('/');
</script></body></html>`))

// oidcSessionPage hands the session to the UI the way its own login form does:
// through localStorage. The token travels in the response body, never a URL.
func oidcSessionPage(c *gin.Context, token, username, role string) {
	noStore(c)
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Status(http.StatusOK)
	_ = oidcSessionTmpl.Execute(c.Writer, map[string]string{"Token": token, "Username": username, "Role": role})
}

var oidcErrorTmpl = template.Must(template.New("e").Parse(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>Sign-in failed</title>
<style>body{font-family:system-ui,sans-serif;max-width:32rem;margin:4rem auto;padding:0 1rem}</style></head>
<body><h1>Sign-in failed</h1><p>{{.}}</p><p><a href="/">Back to GADS</a></p></body></html>`))

func oidcErrorPage(c *gin.Context, status int, msg string) {
	noStore(c)
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Status(status)
	_ = oidcErrorTmpl.Execute(c.Writer, msg)
}

// The UI's source is not public, so the button is added from outside: shown
// whenever the UI holds no session, i.e. on its login page.
const oidcButtonJS = `(function () {
  var btn = document.createElement('a');
  btn.href = %s;
  btn.textContent = %s;
  btn.style.cssText = 'position:fixed;left:50%%;bottom:2.5rem;transform:translateX(-50%%);z-index:2147483647;' +
    'padding:.75rem 1.5rem;border-radius:.5rem;background:#1f6feb;color:#fff;font:600 15px system-ui,sans-serif;' +
    'text-decoration:none;box-shadow:0 2px 8px rgba(0,0,0,.25)';
  function sync() {
    var show = !localStorage.getItem('accessToken');
    if (show && !btn.isConnected) document.body.appendChild(btn);
    if (!show && btn.isConnected) btn.remove();
  }
  sync();
  setInterval(sync, 500);
  window.addEventListener('storage', sync);
})();
`

func oidcButtonHandler(c *gin.Context) {
	href, _ := json.Marshal(oidcLoginPath)
	label, _ := json.Marshal(oidcCfg.ButtonLabel)
	c.Header("Cache-Control", "no-cache")
	c.Data(http.StatusOK, "application/javascript; charset=utf-8", []byte(fmt.Sprintf(oidcButtonJS, href, label)))
}
