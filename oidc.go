package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// SSO supports two modes:
//   - discovery (OIDC_ISSUER): standard OpenID Connect with ID token check
//   - manual endpoints (OIDC_EGROUPWARE_URL or OIDC_AUTH_URL/TOKEN_URL/USERINFO_URL):
//     authorization code flow, user data from the userinfo endpoint. This is
//     what EGroupware needs, since it has no discovery document.
type SSO struct {
	cfg      *OIDCConfig
	mu       sync.Mutex
	oauth    *oauth2.Config
	verifier *oidc.IDTokenVerifier
	userinfo string
}

func (s *SSO) setup(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.oauth != nil {
		return nil
	}
	c := s.cfg
	oc := &oauth2.Config{ClientID: c.ClientID, ClientSecret: c.ClientSecret, RedirectURL: c.RedirectURL, Scopes: c.Scopes}
	if c.AuthURL != "" {
		oc.Endpoint = oauth2.Endpoint{AuthURL: c.AuthURL, TokenURL: c.TokenURL}
		s.userinfo = c.UserInfoURL
	} else {
		p, err := oidc.NewProvider(ctx, c.Issuer)
		if err != nil {
			return fmt.Errorf("OIDC discovery: %w", err)
		}
		oc.Endpoint = p.Endpoint()
		s.verifier = p.Verifier(&oidc.Config{ClientID: c.ClientID})
		var meta struct {
			UserInfo string `json:"userinfo_endpoint"`
		}
		p.Claims(&meta)
		s.userinfo = meta.UserInfo
	}
	s.oauth = oc
	return nil
}

func pkceChallenge(v string) string {
	h := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func (a *App) handleOIDCStart(w http.ResponseWriter, r *http.Request) {
	if err := a.sso.setup(r.Context()); err != nil {
		log.Printf("sso: %v", err)
		http.Redirect(w, r, "/?error=sso", http.StatusFound)
		return
	}
	state, nonce, verifier := randomToken(16), randomToken(16), randomToken(32)
	val := state + "|" + nonce + "|" + verifier
	http.SetCookie(w, &http.Cookie{Name: "azulejo_oidc", Value: val, Path: "/auth/oidc", MaxAge: 600,
		HttpOnly: true, Secure: a.isHTTPS(r), SameSite: http.SameSiteLaxMode})
	url := a.sso.oauth.AuthCodeURL(state, oidc.Nonce(nonce),
		oauth2.SetAuthURLParam("code_challenge", pkceChallenge(verifier)),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"))
	http.Redirect(w, r, url, http.StatusFound)
}

func (a *App) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	fail := func(msg string, err error) {
		log.Printf("sso: %s: %v", msg, err)
		http.Redirect(w, r, "/?error=sso", http.StatusFound)
	}
	if err := a.sso.setup(r.Context()); err != nil {
		fail("setup", err)
		return
	}
	c, err := r.Cookie("azulejo_oidc")
	if err != nil {
		fail("missing state cookie", err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "azulejo_oidc", Value: "", Path: "/auth/oidc", MaxAge: -1})
	parts := strings.Split(c.Value, "|")
	if len(parts) != 3 || r.URL.Query().Get("state") != parts[0] {
		fail("state mismatch", nil)
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		fail("provider error", errors.New(e+": "+r.URL.Query().Get("error_description")))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	tok, err := a.sso.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.SetAuthURLParam("code_verifier", parts[2]))
	if err != nil {
		fail("token exchange", err)
		return
	}
	claims := map[string]any{}
	if a.sso.verifier != nil {
		raw, _ := tok.Extra("id_token").(string)
		idt, err := a.sso.verifier.Verify(ctx, raw)
		if err != nil {
			fail("id token", err)
			return
		}
		if idt.Nonce != parts[1] {
			fail("nonce mismatch", nil)
			return
		}
		idt.Claims(&claims)
	}
	if a.sso.userinfo != "" {
		ui, err := fetchUserInfo(ctx, a.sso.oauth.Client(ctx, tok), a.sso.userinfo)
		if err != nil {
			if a.sso.verifier == nil {
				fail("userinfo", err)
				return
			}
			log.Printf("sso: userinfo (ignored): %v", err)
		}
		if a.sso.verifier != nil && ui["sub"] != nil && fmt.Sprint(ui["sub"]) != fmt.Sprint(claims["sub"]) {
			fail("userinfo sub mismatch", nil)
			return
		}
		for k, v := range ui {
			claims[k] = v
		}
	}
	u, err := a.upsertOIDCUser(claims)
	if err != nil {
		fail("user", err)
		return
	}
	if u.Disabled {
		http.Redirect(w, r, "/?error=disabled", http.StatusFound)
		return
	}
	if err := a.createSession(w, r, u.ID); err != nil {
		fail("session", err)
		return
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

func fetchUserInfo(ctx context.Context, client *http.Client, url string) (map[string]any, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, body)
	}
	out := map[string]any{}
	return out, json.Unmarshal(body, &out)
}

func claimString(c map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := c[k]; ok && v != nil {
			if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

func claimList(c map[string]any, key string) ([]string, bool) {
	v, ok := c[key]
	if !ok || v == nil {
		return nil, false
	}
	var out []string
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			out = append(out, strings.TrimSpace(fmt.Sprint(x)))
		}
	case string:
		for _, x := range strings.Split(t, ",") {
			out = append(out, strings.TrimSpace(x))
		}
	}
	return out, true
}

// upsertOIDCUser finds or creates the local account for an SSO login and
// syncs groups and the admin flag from the provider.
func (a *App) upsertOIDCUser(claims map[string]any) (*User, error) {
	sub := claimString(claims, "sub")
	if sub == "" {
		return nil, errors.New("no sub claim")
	}
	username := claimString(claims, a.cfg.OIDC.UsernameClaim, "preferred_username", "email", "sub")
	display := claimString(claims, "name", "given_name")
	email := claimString(claims, "email")

	tx, err := a.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRow(`SELECT id FROM users WHERE oidc_sub = ?`, sub).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		// Link an existing account with the same username, if not yet linked.
		err = tx.QueryRow(`SELECT id FROM users WHERE username = ? AND oidc_sub IS NULL`, username).Scan(&id)
		if err == nil {
			_, err = tx.Exec(`UPDATE users SET oidc_sub = ? WHERE id = ?`, sub, id)
		} else if errors.Is(err, sql.ErrNoRows) {
			if !a.cfg.OIDC.AutoCreate {
				return nil, errors.New("user unknown and OIDC_AUTO_CREATE=false")
			}
			res, e := tx.Exec(`INSERT INTO users (username, display_name, email, source, oidc_sub) VALUES (?, ?, ?, 'oidc', ?)`,
				username, display, email, sub)
			if e != nil {
				return nil, e
			}
			id, err = res.LastInsertId()
		}
	}
	if err != nil {
		return nil, err
	}
	if display != "" || email != "" {
		tx.Exec(`UPDATE users SET display_name = COALESCE(NULLIF(?, ''), display_name), email = COALESCE(NULLIF(?, ''), email) WHERE id = ?`, display, email, id)
	}
	if groups, ok := claimList(claims, a.cfg.OIDC.GroupsClaim); ok {
		var ids []int64
		isAdmin := false
		for _, g := range groups {
			if g == "" {
				continue
			}
			if a.cfg.OIDC.AdminGroup != "" && strings.EqualFold(g, a.cfg.OIDC.AdminGroup) {
				isAdmin = true
			}
			tx.Exec(`INSERT OR IGNORE INTO groups (name, description) VALUES (?, 'aus SSO')`, g)
			var gid int64
			if tx.QueryRow(`SELECT id FROM groups WHERE name = ?`, g).Scan(&gid) == nil {
				ids = append(ids, gid)
			}
		}
		if err := a.setUserGroups(tx, id, ids); err != nil {
			return nil, err
		}
		if a.cfg.OIDC.AdminGroup != "" {
			tx.Exec(`UPDATE users SET is_admin = ? WHERE id = ?`, isAdmin, id)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return a.userByID(id)
}
