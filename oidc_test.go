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
