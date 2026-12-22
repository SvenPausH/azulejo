package main

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"testing"
)

// A fake EGroupware: manual endpoints, no discovery, user data via userinfo.
func TestOIDCManualFlow(t *testing.T) {
	idp := http.NewServeMux()
	idp.HandleFunc("/openid/endpoint.php/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge") == "" {
			t.Error("missing PKCE challenge")
		}
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=abc&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	idp.HandleFunc("/openid/endpoint.php/access_token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("code") != "abc" || r.Form.Get("code_verifier") == "" {
			http.Error(w, "bad code", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"tok","token_type":"Bearer","expires_in":3600}`))
	})
	idp.HandleFunc("/openid/endpoint.php/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unauthorized", 401)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"sub": "42", "preferred_username": "sven", "name": "Sven", "email": "s@example.org", "groups": []string{"Familie", "Admins"}})
	})
	idpSrv := httptest.NewServer(idp)
	defer idpSrv.Close()

	t.Setenv("AZULEJO_DATA", t.TempDir())
	t.Setenv("OIDC_EGROUPWARE_URL", idpSrv.URL)
	t.Setenv("OIDC_CLIENT_ID", "azulejo")
	t.Setenv("OIDC_CLIENT_SECRET", "s3cret")
	t.Setenv("OIDC_ADMIN_GROUP", "admins")
	t.Setenv("AZULEJO_BASE_URL", "http://placeholder")
	cfg := loadConfig()
	db, err := openDB(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: cfg, db: db, sso: &SSO{cfg: &cfg.OIDC}, icons: &iconIndex{}, limiter: &loginLimiter{}}
	app := httptest.NewServer(a.routes())
	defer app.Close()
	cfg.OIDC.RedirectURL = app.URL + "/auth/oidc/callback"

	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	resp, err := c.Get(app.URL + "/auth/oidc/start")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Request.URL.Path != "/" || resp.Request.URL.RawQuery != "" {
		t.Fatalf("ended at %s", resp.Request.URL)
	}
	resp, _ = c.Get(app.URL + "/api/state")
	var st struct {
		User *User `json:"user"`
	}
	json.NewDecoder(resp.Body).Decode(&st)
	if st.User == nil || st.User.Username != "sven" || !st.User.IsAdmin || len(st.User.GroupNames) != 2 {
		t.Fatalf("unexpected user: %+v", st.User)
	}
}

func newSSOApp(t *testing.T, env map[string]string) *App {
	t.Helper()
	t.Setenv("AZULEJO_DATA", t.TempDir())
	t.Setenv("OIDC_CLIENT_ID", "azulejo")
	t.Setenv("AZULEJO_BASE_URL", "http://placeholder")
	if env["OIDC_ISSUER"] == "" {
		t.Setenv("OIDC_EGROUPWARE_URL", "https://egw.example.org/egroupware")
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	cfg := loadConfig()
	db, err := openDB(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &App{cfg: cfg, db: db}
}

func TestOIDCAccountLinking(t *testing.T) {
	const (
		sven  = `INSERT INTO users (username, email, is_admin, password_hash) VALUES ('sven', 'Sven@Example.org', 1, 'x')`
		admin = `INSERT INTO users (username, is_admin) VALUES ('admin', 1)`
	)
	login := func(kv ...any) map[string]any {
		c := map[string]any{"sub": "5", "preferred_username": "s.muster", "email": "sven@example.org"}
		for i := 0; i < len(kv); i += 2 {
			c[kv[i].(string)] = kv[i+1]
		}
		return c
	}
	issuer := map[string]string{"OIDC_ISSUER": "https://id.example.org"}
	cases := []struct {
		name   string
		env    map[string]string
		setup  []string
		claims map[string]any
		want   string // user name of the account that gets logged in
	}{
		{"email", nil, []string{sven}, login(), "sven"},
		{"email verified", issuer, []string{sven}, login("email_verified", true), "sven"},
		{"email unverified", nil, []string{sven}, login("email_verified", false), "s.muster"},
		{"email unknown state, public provider", issuer, []string{sven}, login(), "s.muster"},
		{"email switched off", map[string]string{"OIDC_LINK_EMAIL": "false"}, []string{sven}, login(), "s.muster"},
		{"email ambiguous", nil, []string{sven, `INSERT INTO users (username, email) VALUES ('b', 'sven@example.org')`}, login(), "s.muster"},
		{"email of a linked account", nil, []string{sven, `UPDATE users SET oidc_sub = '9'`}, login(), "s.muster"},
		{"no email", nil, []string{admin}, login("email", ""), "s.muster"},
		{"user name", nil, []string{`INSERT INTO users (username) VALUES ('S.Muster')`}, login(), "S.Muster"},
		{"user name switched off", map[string]string{"OIDC_LINK_USERNAME": "false"}, []string{`INSERT INTO users (username) VALUES ('s.muster')`}, login(), "s.muster-2"},
		{"user name, other email", nil, []string{`INSERT INTO users (username, email) VALUES ('s.muster', 'x@example.org')`}, login(), "s.muster-2"},
		{"user name of an admin", nil, []string{admin}, login("preferred_username", "admin"), "admin-2"},
		{"unverified email as user name", nil, []string{`INSERT INTO users (username) VALUES ('sven@example.org')`}, login("preferred_username", "", "email_verified", false), "sven@example.org-2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := newSSOApp(t, c.env)
			for _, q := range c.setup {
				if _, err := a.db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			u, err := a.upsertOIDCUser(c.claims)
			if err != nil {
				t.Fatal(err)
			}
			if u.Username != c.want || !u.SSOLinked {
				t.Fatalf("got %q (linked %v), want %q", u.Username, u.SSOLinked, c.want)
			}
			if wantAdmin := c.want == "sven"; u.IsAdmin != wantAdmin {
				t.Fatalf("admin = %v, want %v", u.IsAdmin, wantAdmin)
			}
			// Later logins go by sub, whatever happens to name and address.
			c.claims["email"], c.claims["preferred_username"] = "new@example.org", "new"
			if again, err := a.upsertOIDCUser(c.claims); err != nil || again.ID != u.ID {
				t.Fatalf("second login: %+v, %v", again, err)
			}
		})
	}
}

// The way out for someone who already has two accounts: delete the SSO one,
// then the next SSO login is linked to the older account, which keeps its data.
func TestOIDCMergeByDeletingDuplicate(t *testing.T) {
	a := newSSOApp(t, nil)
	claims := map[string]any{"sub": "5", "preferred_username": "s.muster", "email": "sven@example.org"}
	for _, q := range []string{
		`INSERT INTO users (id, username, email, is_admin) VALUES (1, 'sven', 'sven@example.org', 1)`,
		`INSERT INTO users (id, username, email, source, oidc_sub) VALUES (2, 's.muster', 'sven@example.org', 'oidc', '5')`,
		`INSERT INTO groups (id, name) VALUES (1, 'Familie')`,
		`INSERT INTO user_groups VALUES (1, 1)`,
		`INSERT INTO tiles (id, title, owner_id) VALUES (1, 'Wiki', 1)`,
		`INSERT INTO favorites (user_id, tile_id) VALUES (1, 1)`,
	} {
		if _, err := a.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if u, err := a.upsertOIDCUser(claims); err != nil || u.ID != 2 {
		t.Fatalf("before: %+v, %v", u, err)
	}
	if _, err := a.db.Exec(`DELETE FROM users WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	u, err := a.upsertOIDCUser(claims)
	if err != nil || u.ID != 1 || !u.IsAdmin || len(u.Groups) != 1 {
		t.Fatalf("after: %+v, %v", u, err)
	}
	tiles, _ := a.visibleTiles(u)
	favs, _ := a.favorites(u.ID)
	if len(tiles) != 1 || len(favs) != 1 {
		t.Fatalf("tiles %d, favorites %d", len(tiles), len(favs))
	}
}

func TestClaimListFormats(t *testing.T) {
	for _, v := range []any{[]any{"Admins", "Familie"}, "Admins, Familie", map[string]any{"-1": "Admins", "-2": "Familie"}} {
		got, ok := claimList(map[string]any{"groups": v}, "groups")
		if !ok || len(got) != 2 || got[0] != "Admins" || got[1] != "Familie" {
			t.Errorf("%T: %q %v", v, got, ok)
		}
	}
}
