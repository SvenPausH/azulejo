package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func testPNG(t *testing.T, size int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, size, size))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestAvatarSync(t *testing.T) {
	first, second := testPNG(t, 2), testPNG(t, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/first":
			w.Write(first)
		case "/second":
			w.Write(second)
		case "/svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`))
		case "/html":
			w.Header().Set("Content-Type", "image/png") // must not be believed
			w.Write([]byte(`<html>login</html>`))
		case "/broken":
			w.WriteHeader(500)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cases := []struct {
		name    string
		picture any
		keeps   bool // the old picture stays
	}{
		{"missing", nil, false},
		{"empty", "", false},
		{"not found", srv.URL + "/gone", false},
		{"gravatar link", "https://www.gravatar.com/avatar/abc", false},
		{"server error", srv.URL + "/broken", true},
		{"svg", srv.URL + "/svg", true},
		{"not a picture", srv.URL + "/html", true},
		{"not http", "file:///etc/passwd", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := newSSOApp(t, nil)
			sync := func(picture any) *User {
				claims := map[string]any{"sub": "5", "preferred_username": "anna", "picture": picture}
				u, err := a.upsertOIDCUser(claims)
				if err != nil {
					t.Fatal(err)
				}
				a.syncAvatar(context.Background(), u, claims)
				u, _ = a.userByID(u.ID)
				return u
			}
			one := sync(srv.URL + "/first").Avatar
			if one == "" {
				t.Fatal("picture was not stored")
			}
			got := sync(c.picture).Avatar
			if c.keeps && got != one || !c.keeps && got != "" {
				t.Fatalf("avatar %q after %q", got, one)
			}
			if two := sync(srv.URL + "/second").Avatar; two == "" || two == one {
				t.Fatalf("new picture: %q after %q", two, one)
			}
		})
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAvatarGravatarOptIn(t *testing.T) {
	a := newSSOApp(t, map[string]string{"OIDC_GRAVATAR": "true"})
	var asked *url.URL
	old := strictClient.Transport
	defer func() { strictClient.Transport = old }()
	strictClient.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		asked = r.URL
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(testPNG(t, 2)))}, nil
	})
	claims := map[string]any{"sub": "5", "preferred_username": "anna", "picture": "https://www.gravatar.com/avatar/abc"}
	u, err := a.upsertOIDCUser(claims)
	if err != nil {
		t.Fatal(err)
	}
	a.syncAvatar(context.Background(), u, claims)
	if u, _ = a.userByID(u.ID); u.Avatar == "" || asked == nil || asked.Query().Get("d") != "404" {
		t.Fatalf("avatar %q, asked %v", u.Avatar, asked)
	}
}

func TestAvatarLinkNotLogged(t *testing.T) {
	a := newSSOApp(t, nil)
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	srv := httptest.NewServer(nil)
	srv.Close() // connection refused
	a.syncAvatar(context.Background(), &User{ID: 1, Username: "anna"}, map[string]any{"picture": srv.URL + "/share.php/secret"})
	if s := out.String(); !strings.Contains(s, "not loaded") || strings.Contains(s, "secret") {
		t.Fatalf("log: %s", s)
	}
}

func TestAvatarNeedsLoginAndGoesWithUser(t *testing.T) {
	a := newSSOApp(t, nil)
	for _, q := range []string{
		`INSERT INTO users (id, username) VALUES (1, 'anna'), (2, 'ben')`,
		`INSERT INTO avatars (user_id, type, hash, data) VALUES (1, 'image/png', 'h', x'89')`,
	} {
		if _, err := a.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	h := a.routes()
	get := func(user int64) int {
		r := httptest.NewRequest("GET", "/api/avatar/h", nil)
		if user != 0 {
			w := httptest.NewRecorder()
			if err := a.createSession(w, r, user); err != nil {
				t.Fatal(err)
			}
			r.AddCookie(w.Result().Cookies()[0])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if anon, anna, ben := get(0), get(1), get(2); anon != 401 || anna != 200 || ben != 404 {
		t.Fatalf("anonymous %d, anna %d, ben %d", anon, anna, ben)
	}
	a.db.Exec(`DELETE FROM users WHERE id = 1`)
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM avatars`).Scan(&n)
	if n != 0 {
		t.Fatal("picture outlived its user")
	}
}
