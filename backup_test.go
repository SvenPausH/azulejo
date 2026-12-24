package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const testPassphrase = "korrekt pferd batterie"

func newBackupApp(t *testing.T) *App {
	t.Helper()
	t.Setenv("AZULEJO_DATA", t.TempDir())
	t.Setenv("AZULEJO_ADMIN_PASSWORD", "adminadmin")
	cfg := loadConfig()
	db, err := openDB(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a := &App{cfg: cfg, db: db, sso: &SSO{cfg: &cfg.OIDC}, icons: &iconIndex{}, limiter: &loginLimiter{}}
	if err := os.MkdirAll(a.iconDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := a.seedAdmin(); err != nil {
		t.Fatal(err)
	}
	a.backup = newBackupService(a)
	return a
}

func mustExec(t *testing.T, a *App, q string, args ...any) {
	t.Helper()
	if _, err := a.db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func tileTitles(t *testing.T, a *App) string {
	t.Helper()
	tiles, err := a.queryTiles("")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range tiles {
		out = append(out, x.Title)
	}
	return strings.Join(out, ",")
}

// client is a logged-in admin.
type client struct {
	t   *testing.T
	url string
	c   *http.Client
}

func newClient(t *testing.T, a *App) *client {
	srv := httptest.NewServer(a.routes())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, url: srv.URL, c: &http.Client{Jar: jar}}
	c.login()
	return c
}

func (c *client) login() {
	c.t.Helper()
	c.call("POST", "/api/login", map[string]string{"username": "admin", "password": "adminadmin"}, 200)
}

func (c *client) call(method, path string, body any, want int) map[string]any {
	c.t.Helper()
	data, _ := json.Marshal(body)
	return c.send(method, path, "application/json", bytes.NewReader(data), want)
}

func (c *client) send(method, path, ct string, body io.Reader, want int) map[string]any {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.url+path, body)
	req.Header.Set("X-Azulejo", "1")
	req.Header.Set("Content-Type", ct)
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		c.t.Fatalf("%s %s: %d, want %d: %s", method, path, resp.StatusCode, want, data)
	}
	var out map[string]any
	json.Unmarshal(data, &out)
	return out
}

func (c *client) importFile(data []byte, passphrase string, want int) map[string]any {
	c.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("passphrase", passphrase)
	part, _ := mw.CreateFormFile("file", "x.tar.gz")
	part.Write(data)
	mw.Close()
	return c.send("POST", "/api/admin/backups/import", mw.FormDataContentType(), &buf, want)
}

func TestBackupAndRestoreLocal(t *testing.T) {
	a := newBackupApp(t)
	c := newClient(t, a)
	icon, err := a.storeIcon([]byte("<svg></svg>"), "image/svg+xml")
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, a, `INSERT INTO tiles (title, icon) VALUES ('vorher', ?)`, icon)
	name := c.call("POST", "/api/admin/backups", nil, 200)["file"].(map[string]any)["name"].(string)

	// Change everything, also lose the logo.
	mustExec(t, a, `UPDATE tiles SET title = 'nachher'`)
	mustExec(t, a, `INSERT INTO tiles (title) VALUES ('neu')`)
	iconFile := filepath.Join(a.iconDir(), filepath.Base(icon))
	os.Remove(iconFile)

	opened := c.call("POST", "/api/admin/backups/open", map[string]string{"name": name}, 200)
	if n := opened["backup"].(map[string]any)["tiles"].(float64); n != 1 {
		t.Errorf("preview shows %v tiles", n)
	}
	if got := tileTitles(t, a); got != "nachher,neu" {
		t.Errorf("opening changed the data: %s", got)
	}
	c.call("POST", "/api/admin/backups/restore", map[string]string{"token": "falsch"}, 409)
	c.call("POST", "/api/admin/backups/restore", map[string]any{"token": opened["token"]}, 200)
	if got := tileTitles(t, a); got != "vorher" {
		t.Errorf("restored tiles: %s", got)
	}
	if _, err := os.Stat(iconFile); err != nil {
		t.Errorf("logo not restored: %v", err)
	}
	// Everybody has to log in again, foreign keys still work.
	c.call("GET", "/api/admin/backups", nil, 401)
	if _, err := a.db.Exec(`INSERT INTO favorites (user_id, tile_id) VALUES (999, 999)`); err == nil {
		t.Error("foreign keys are off after the restore")
	}

	// The safety backup brings the other state back.
	files, _ := listBackups(a.cfg.BackupDir)
	i := slices.IndexFunc(files, func(f BackupFile) bool { return f.Kind == kindSafety })
	if i < 0 {
		t.Fatal("no safety backup")
	}
	c.login()
	opened = c.call("POST", "/api/admin/backups/open", map[string]string{"name": files[i].Name}, 200)
	c.call("POST", "/api/admin/backups/restore", map[string]any{"token": opened["token"]}, 200)
	if got := tileTitles(t, a); got != "nachher,neu" {
		t.Errorf("after undo: %s", got)
	}
	// Nothing temporary stays behind.
	if left, _ := filepath.Glob(filepath.Join(a.cfg.BackupDir, ".tmp-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	// The data survives a restart.
	a.db.Close()
	if a.db, err = openDB(a.cfg.DataDir); err != nil {
		t.Fatal(err)
	}
	if got := tileTitles(t, a); got != "nachher,neu" {
		t.Errorf("after restart: %s", got)
	}
}

func TestBackupEncryptedImport(t *testing.T) {
	a := newBackupApp(t)
	c := newClient(t, a)
	mustExec(t, a, `INSERT INTO tiles (title) VALUES ('geheim')`)
	settings := map[string]any{"schedule": Schedule{Enabled: true, Weekday: -1, Time: "03:00"}, "keep": Keep{Daily: 7}, "encrypt": true}
	c.call("PUT", "/api/admin/backups/settings", settings, 400) // no passphrase
	settings["passphrase"] = testPassphrase
	c.call("PUT", "/api/admin/backups/settings", settings, 200)
	file := c.call("POST", "/api/admin/backups", nil, 200)["file"].(map[string]any)
	if !strings.HasSuffix(file["name"].(string), ".age") {
		t.Fatalf("not encrypted: %v", file)
	}
	data, err := os.ReadFile(filepath.Join(a.cfg.BackupDir, file["name"].(string)))
	if err != nil {
		t.Fatal(err)
	}

	// A new installation knows nothing about the passphrase.
	b := newBackupApp(t)
	c2 := newClient(t, b)
	if r := c2.importFile(data, "", 400); r["code"] != "passphrase" {
		t.Errorf("without passphrase: %v", r)
	}
	if r := c2.importFile(data, "falsche passphrase", 400); r["code"] != "passphrase" {
		t.Errorf("wrong passphrase: %v", r)
	}
	broken := slices.Clone(data)
	broken[len(broken)-20] ^= 1
	c2.importFile(broken, testPassphrase, 500)
	opened := c2.importFile(data, testPassphrase, 200)
	c2.call("POST", "/api/admin/backups/restore", map[string]any{"token": opened["token"]}, 200)
	if got := tileTitles(t, b); got != "geheim" {
		t.Errorf("imported: %s", got)
	}
}

func TestBackupSecretsStayInside(t *testing.T) {
	a := newBackupApp(t)
	c := newClient(t, a)
	c.call("PUT", "/api/admin/backups/settings", map[string]any{"schedule": Schedule{Time: "03:00"}, "keep": Keep{Daily: 1},
		"encrypt": true, "passphrase": testPassphrase}, 200)
	c.call("PUT", "/api/admin/backups/server", ServerConfig{Host: "nas", Port: 22, User: "u", Auth: "password", Password: "serverpass", Keep: Keep{Daily: 1}}, 200)
	list, _ := json.Marshal(c.call("GET", "/api/admin/backups", nil, 200))
	for _, secret := range []string{testPassphrase, "serverpass", "PRIVATE KEY"} {
		if bytes.Contains(list, []byte(secret)) {
			t.Errorf("API returns %q", secret)
		}
	}
	// The saved password is only kept for the same server.
	c.call("PUT", "/api/admin/backups/server", ServerConfig{Host: "nas", Port: 22, User: "u", Auth: "password", Keep: Keep{Daily: 1}}, 200)
	c.call("PUT", "/api/admin/backups/server", ServerConfig{Host: "evil", Port: 22, User: "u", Auth: "password", Keep: Keep{Daily: 1}}, 400)
	if info, _ := os.Stat(filepath.Join(a.cfg.DataDir, "backup.json")); info.Mode().Perm() != 0o600 {
		t.Errorf("backup.json has mode %v", info.Mode())
	}
	// Names are checked before they become paths.
	c.call("GET", "/api/admin/backups/files/..%2F..%2Fazulejo.db", nil, 400)
	c.call("DELETE", "/api/admin/backups/files/backup.json", nil, 400)

	mustExec(t, a, `INSERT INTO users (username, password_hash) VALUES ('anna', (SELECT password_hash FROM users WHERE username = 'admin'))`)
	c.call("POST", "/api/login", map[string]string{"username": "anna", "password": "adminadmin"}, 200)
	for _, p := range []string{"/api/admin/backups", "/api/admin/backups/server/files"} {
		c.call("GET", p, nil, 403)
	}
}

func TestRestoreRefusesBadFiles(t *testing.T) {
	a := newBackupApp(t)
	pack := func(change string) string {
		snap := filepath.Join(t.TempDir(), "azulejo.db")
		mustExec(t, a, `VACUUM INTO ?`, snap)
		db, err := openDB(filepath.Dir(snap))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(change); err != nil {
			t.Fatal(err)
		}
		db.Close()
		out := filepath.Join(t.TempDir(), "b")
		if err := a.packBackup(out, snap, nil, Manifest{Format: 1, Version: "9.9"}, ""); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for change, want := range map[string]string{
		`PRAGMA user_version = 99`: "neueren Azulejo-Version (9.9)",
		`CREATE TRIGGER x AFTER INSERT ON users BEGIN DELETE FROM users; END`: "fremde Elemente",
		`DELETE FROM users`: "keine Benutzer",
		`DROP TABLE tiles; CREATE TABLE tiles (id INTEGER)`: "beschädigt",
	} {
		if _, err := openBackup(pack(change), t.TempDir(), ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", change, err, want)
		}
	}
	// A backup from before a table existed gets the current schema.
	old := pack(`DROP TABLE avatars; PRAGMA user_version = 0; INSERT INTO sessions VALUES ('x', 1, 9999999999)`)
	dir := t.TempDir()
	if _, err := openBackup(old, dir, ""); err != nil {
		t.Fatalf("older backup: %v", err)
	}
	db, err := openDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM avatars) + (SELECT COUNT(*) FROM sessions)`).Scan(&n); err != nil || n != 0 {
		t.Errorf("avatars + sessions: %d, %v", n, err)
	}
	junk := filepath.Join(t.TempDir(), "junk")
	os.WriteFile(junk, []byte("kein Backup"), 0o600)
	if _, err := openBackup(junk, t.TempDir(), ""); err == nil {
		t.Error("junk accepted")
	}
}

func TestRetention(t *testing.T) {
	var files []BackupFile
	add := func(at time.Time, kind string) string {
		f, ok := parseBackupName("azulejo-" + at.Format(backupTimeLayout) + "-" + kind + ".tar.gz")
		if !ok {
			t.Fatal("bad name")
		}
		files = append(files, f)
		return f.Name
	}
	day := time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)
	for i := range 400 {
		add(day.AddDate(0, 0, -i), kindAuto)
	}
	second := add(day.Add(-time.Hour), kindAuto) // earlier on the same day
	manual := add(day.AddDate(-5, 0, 0), kindManual)
	for i := range 5 {
		add(day.AddDate(0, 0, -i), kindSafety)
	}
	gone := expired(files, Keep{Daily: 7, Weekly: 4, Monthly: 3}, time.UTC)
	var kept []string
	for _, f := range files {
		if f.Kind == kindAuto && !slices.Contains(gone, f.Name) {
			kept = append(kept, f.Created.Format("01-02"))
		}
	}
	// 7 days; weeks end on Sunday 20, 13, 6 (and the running one); months: December, November, October.
	if got := strings.Join(kept, " "); got != "12-24 12-23 12-22 12-21 12-20 12-19 12-18 12-13 12-06 11-30 10-31" {
		t.Errorf("kept %s", got)
	}
	if !slices.Contains(gone, second) || slices.Contains(gone, manual) {
		t.Error("second backup of a day must go, manual one must stay")
	}
	if n := len(expired(files[401:], Keep{}, time.UTC)); n != 2 {
		t.Errorf("%d safety backups deleted, want 2", n)
	}
	if n := len(expired(files[:3], Keep{}, time.UTC)); n != 2 {
		t.Errorf("without rules %d of 3 deleted, the newest must stay", n)
	}
}

func TestScheduleTimes(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	now := time.Date(2026, 12, 24, 2, 30, 0, 0, loc) // Thursday
	for _, x := range []struct {
		s          Schedule
		last, next string
	}{
		{Schedule{Weekday: -1, Time: "03:00"}, "2026-12-23 03:00", "2026-12-24 03:00"},
		{Schedule{Weekday: -1, Time: "02:30"}, "2026-12-24 02:30", "2026-12-25 02:30"},
		{Schedule{Weekday: 0, Time: "08:09"}, "2026-12-20 08:09", "2026-12-27 08:09"},
	} {
		if got := x.s.last(now).Format("2006-01-02 15:04"); got != x.last {
			t.Errorf("%v last: %s", x.s, got)
		}
		if got := x.s.next(now).Format("2006-01-02 15:04"); got != x.next {
			t.Errorf("%v next: %s", x.s, got)
		}
	}
}

// sshServer is a backup server with SFTP that serves the directory root.
type sshServer struct {
	addr string
	root string
	key  ssh.Signer
}

func newSigner(t *testing.T) ssh.Signer {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func startSSH(t *testing.T, addr, allowedKey, password string) *sshServer {
	s := &sshServer{root: t.TempDir(), key: newSigner(t)}
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if authorizedKey(k)+" azulejo" == allowedKey {
				return nil, nil
			}
			return nil, io.EOF
		},
		PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			if password != "" && string(p) == password {
				return nil, nil
			}
			return nil, io.EOF
		},
	}
	cfg.AddHostKey(s.key)
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	s.addr = l.Addr().String()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					ch, reqs, err := nc.Accept()
					if err != nil {
						return
					}
					go func() {
						for r := range reqs {
							r.Reply(r.Type == "subsystem", nil)
						}
					}()
					srv, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(s.root))
					if err != nil {
						return
					}
					go func() { srv.Serve(); ch.Close() }()
				}
			}()
		}
	}()
	return s
}

func (s *sshServer) config(auth, password string) ServerConfig {
	host, port, _ := net.SplitHostPort(s.addr)
	p, _ := net.LookupPort("tcp", port)
	return ServerConfig{Enabled: true, Host: host, Port: p, User: "backup", Path: "sicherung/azulejo", Auth: auth, Password: password, Keep: Keep{Daily: 1}}
}

func TestBackupServer(t *testing.T) {
	a := newBackupApp(t)
	c := newClient(t, a)
	mustExec(t, a, `INSERT INTO tiles (title) VALUES ('vom Server')`)
	pub := c.call("GET", "/api/admin/backups", nil, 200)["public_key"].(string)
	srv := startSSH(t, "127.0.0.1:0", pub, "")
	c.call("PUT", "/api/admin/backups/server", srv.config("key", ""), 200)

	// Nothing is sent before the server's key is confirmed.
	if r := c.call("POST", "/api/admin/backups", nil, 200); !strings.Contains(r["upload_error"].(string), "nicht bestätigt") {
		t.Errorf("unconfirmed server: %v", r)
	}
	if st := c.call("GET", "/api/state", nil, 200); st["backup_failed"] != true {
		t.Error("failure is not reported")
	}
	r := c.call("POST", "/api/admin/backups/server/test", map[string]string{}, 200)
	if r["fingerprint"] != fingerprint(srv.key.PublicKey()) || r["changed"] != false {
		t.Fatalf("test: %v", r)
	}
	if r = c.call("POST", "/api/admin/backups/server/test", map[string]any{"accept": r["fingerprint"]}, 200); r["ok"] != true {
		t.Fatalf("accept: %v", r)
	}

	// Old files on the server: only expired automatic backups are deleted.
	dir := filepath.Join(srv.root, "sicherung/azulejo")
	for _, n := range []string{"azulejo-20200101T030000Z-auto.tar.gz", "azulejo-20200101T030000Z-manual.tar.gz", "urlaub.jpg"} {
		os.WriteFile(filepath.Join(dir, n), nil, 0o600)
	}
	f, err := a.backup.run(kindAuto)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		names = append(names, e.Name())
	}
	// The one that failed before was sent now as well.
	if len(names) != 4 || !slices.Contains(names, f.Name) || !slices.Contains(names, "urlaub.jpg") ||
		slices.Contains(names, "azulejo-20200101T030000Z-auto.tar.gz") {
		t.Errorf("on the server: %v", names)
	}
	if a.backup.failed() || len(a.backup.settings().State.Pending) > 0 {
		t.Errorf("state: %+v", a.backup.settings().State)
	}

	// Restore from the server, the local file is gone.
	c.call("DELETE", "/api/admin/backups/files/"+f.Name, nil, 200)
	mustExec(t, a, `DELETE FROM tiles`)
	opened := c.call("POST", "/api/admin/backups/open", map[string]string{"name": f.Name}, 200)
	c.call("POST", "/api/admin/backups/restore", map[string]any{"token": opened["token"]}, 200)
	if got := tileTitles(t, a); got != "vom Server" {
		t.Errorf("restored: %s", got)
	}
	c.login()
	c.call("DELETE", "/api/admin/backups/files/"+f.Name+"?where=server", nil, 200)
	if _, err := os.Stat(filepath.Join(dir, f.Name)); err == nil {
		t.Error("not deleted on the server")
	}

	// Another key at the same address is refused and reported.
	a.backup.update(func(s *backupStore) { s.Server.HostKey = authorizedKey(newSigner(t).PublicKey()) })
	if err := a.backup.upload(); err == nil || !strings.Contains(err.Error(), "geändert") {
		t.Errorf("changed key: %v", err)
	}
	if r = c.call("POST", "/api/admin/backups/server/test", map[string]string{}, 200); r["changed"] != true {
		t.Errorf("test with changed key: %v", r)
	}
}

func TestBackupServerPassword(t *testing.T) {
	a := newBackupApp(t)
	c := newClient(t, a)
	srv := startSSH(t, "127.0.0.1:0", "", "richtig")
	c.call("PUT", "/api/admin/backups/server", srv.config("password", "falsch"), 200)
	accept := map[string]string{"accept": fingerprint(srv.key.PublicKey())}
	if r := c.call("POST", "/api/admin/backups/server/test", accept, 500); !strings.Contains(r["error"].(string), "abgelehnt") {
		t.Errorf("wrong password: %v", r)
	}
	c.call("PUT", "/api/admin/backups/server", srv.config("password", "richtig"), 200)
	if r := c.call("POST", "/api/admin/backups/server/test", accept, 200); r["ok"] != true {
		t.Errorf("right password: %v", r)
	}
}
