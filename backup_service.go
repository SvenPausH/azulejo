package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// backupStore holds settings and state of the backups. It is a file next to
// the database, not a table: it contains the credentials for the backup server
// and the passphrase, which must not be part of the backups themselves, and a
// restore must not change where backups go.
type backupStore struct {
	path string

	Schedule   Schedule     `json:"schedule"`
	Keep       Keep         `json:"keep"`
	Encrypt    bool         `json:"encrypt"`
	Passphrase string       `json:"passphrase,omitempty"`
	Server     ServerConfig `json:"server"`
	SSHKey     string       `json:"ssh_key,omitempty"`
	Mail       MailConfig   `json:"mail"`
	State      backupState  `json:"state"`
}

type Schedule struct {
	Enabled bool   `json:"enabled"`
	Weekday int    `json:"weekday"` // 0 = Sunday, -1 = every day
	Time    string `json:"time"`    // HH:MM in the time zone of the container
}

type backupState struct {
	LastAuto    time.Time `json:"last_auto,omitzero"` // last good scheduled backup
	LastOK      time.Time `json:"last_ok,omitzero"`   // last good backup of any kind
	Error       string    `json:"error"`
	UploadOK    time.Time `json:"upload_ok,omitzero"`
	UploadError string    `json:"upload_error"`
	Pending     []string  `json:"pending"`            // not on the server yet
	MailedAt    time.Time `json:"mailed_at,omitzero"` // last email about a problem that still lasts
	MailError   string    `json:"mail_error"`
}

func loadBackupStore(dataDir string) *backupStore {
	s := &backupStore{
		path:     filepath.Join(dataDir, "backup.json"),
		Schedule: Schedule{Enabled: true, Weekday: -1, Time: "03:00"},
		Keep:     Keep{Daily: 7, Weekly: 4, Monthly: 6},
		Server:   ServerConfig{Port: 22, Path: "azulejo", Auth: "key", Keep: Keep{Daily: 7, Weekly: 4, Monthly: 6}},
		Mail:     MailConfig{Port: 587, Security: "starttls"},
	}
	data, err := os.ReadFile(s.path)
	if err == nil {
		err = json.Unmarshal(data, s)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("backup: settings not readable, using defaults: %v", err)
		s.State.Error = "Die Einstellungen der Sicherung sind nicht lesbar: " + err.Error()
	}
	return s
}

func (s *backupStore) save() error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s backupStore) passphrase() string {
	if s.Encrypt {
		return s.Passphrase
	}
	return ""
}

var clockRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// last returns the latest scheduled time that is not after now.
func (s Schedule) last(now time.Time) time.Time {
	var h, m int
	fmt.Sscanf(s.Time, "%d:%d", &h, &m)
	for d := 0; ; d++ {
		t := time.Date(now.Year(), now.Month(), now.Day()-d, h, m, 0, 0, now.Location())
		if !t.After(now) && (s.Weekday < 0 || int(t.Weekday()) == s.Weekday) {
			return t
		}
	}
}

func (s Schedule) next(now time.Time) time.Time {
	var h, m int
	fmt.Sscanf(s.Time, "%d:%d", &h, &m)
	for d := 0; ; d++ {
		t := time.Date(now.Year(), now.Month(), now.Day()+d, h, m, 0, 0, now.Location())
		if t.After(now) && (s.Weekday < 0 || int(t.Weekday()) == s.Weekday) {
			return t
		}
	}
}

type backupService struct {
	app *App

	mu    sync.Mutex // guards store and opened
	store *backupStore
	// The backup an admin has opened and may restore after looking at it.
	opened struct{ token, dir string }

	lastMailTry time.Time // last failed email, only used by the scheduler

	job sync.Mutex // one backup, transfer or restore at a time
}

var errBusy = errors.New("Es läuft gerade eine andere Sicherung oder Wiederherstellung. Bitte gleich noch einmal versuchen.")

func newBackupService(a *App) *backupService {
	b := &backupService{app: a, store: loadBackupStore(a.cfg.DataDir)}
	// Leftovers of an interrupted run.
	old, _ := filepath.Glob(filepath.Join(a.cfg.BackupDir, ".tmp-*"))
	for _, dir := range old {
		os.RemoveAll(dir)
	}
	return b
}

// settings returns a copy that can be used without holding the lock.
func (b *backupService) settings() backupStore {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := *b.store
	s.State.Pending = slices.Clone(s.State.Pending)
	return s
}

func (b *backupService) update(change func(*backupStore)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	change(b.store)
	err := b.store.save()
	if err != nil {
		log.Printf("backup: save settings: %v", err)
	}
	return err
}

func (b *backupService) failed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.store.State
	return st.Error != "" || (b.store.Mail.Enabled && st.MailError != "") || (b.store.Server.Enabled && st.UploadError != "")
}

// ---------- running ----------

// schedule runs forever. A backup that was missed because the container was
// off is made up for, and a failed one or a failed upload is retried hourly.
func (b *backupService) schedule() {
	var lastTry, lastUpload time.Time
	time.Sleep(20 * time.Second) // let the start finish first
	for {
		now := time.Now()
		s := b.settings()
		switch {
		case s.Schedule.Enabled && s.State.LastAuto.Before(s.Schedule.last(now)) && now.Sub(lastTry) >= time.Hour && !b.empty():
			if _, err := b.run(kindAuto); errors.Is(err, errBusy) {
				break // next minute
			}
			lastTry, lastUpload = now, now
		case s.Server.Enabled && len(s.State.Pending) > 0 && now.Sub(lastUpload) >= time.Hour:
			if b.job.TryLock() {
				b.upload()
				b.job.Unlock()
				lastUpload = now
			}
		}
		b.notify(time.Now())
		time.Sleep(time.Minute)
	}
}

// empty reports a portal without tiles. It is not backed up automatically: on
// a new installation that is about to be restored, such backups would push
// good ones out of the retention rules on the server.
func (b *backupService) empty() bool {
	var n int
	err := b.app.db.QueryRow(`SELECT COUNT(*) FROM tiles`).Scan(&n)
	return err == nil && n == 0
}

// run makes a backup, copies it to the server and applies the retention
// rules. Old backups are only deleted after a new one has succeeded.
func (b *backupService) run(kind string) (BackupFile, error) {
	if !b.job.TryLock() {
		return BackupFile{}, errBusy
	}
	defer b.job.Unlock()
	s := b.settings()
	f, err := b.app.createBackup(kind, s.passphrase())
	if err != nil {
		log.Printf("backup: failed: %v", err)
		b.update(func(s *backupStore) { s.State.Error = err.Error() })
		return f, err
	}
	b.update(func(s *backupStore) {
		s.State.Error = ""
		s.State.LastOK = f.Created
		if kind == kindAuto {
			s.State.LastAuto = time.Now()
		}
		if s.Server.Enabled {
			s.State.Pending = append(s.State.Pending, f.Name)
		}
	})
	if s.Server.Enabled {
		b.upload() // before deleting, so that pending ones are not lost
	}
	b.prune()
	return f, nil
}

// prune applies the local retention rules.
func (b *backupService) prune() {
	dir := b.app.cfg.BackupDir
	files, err := listBackups(dir)
	if err != nil {
		log.Printf("backup: %v", err)
		return
	}
	for _, name := range expired(files, b.settings().Keep, time.Local) {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			log.Printf("backup: delete old %s: %v", name, err)
			continue
		}
		log.Printf("backup: deleted old %s", name)
	}
}

func (b *backupService) dial() (*remote, error) {
	s := b.settings()
	if s.Server.Host == "" {
		return nil, errors.New("Es ist kein Sicherungsserver eingerichtet.")
	}
	return dialRemote(s.Server, s.SSHKey, false)
}

// upload copies all pending backups to the server and applies the retention
// rules there. The caller holds the job lock.
func (b *backupService) upload() error {
	err := b.uploadPending()
	b.update(func(s *backupStore) {
		s.State.UploadError = ""
		if err != nil {
			s.State.UploadError = err.Error()
		} else {
			s.State.UploadOK = time.Now()
		}
	})
	if err != nil {
		log.Printf("backup: server: %v", err)
	}
	return err
}

func (b *backupService) uploadPending() error {
	r, err := b.dial()
	if err != nil {
		return err
	}
	defer r.Close()
	s := b.settings()
	for _, name := range s.State.Pending {
		err := uploadFile(r, b.app.cfg.BackupDir, name)
		if err != nil && !errors.Is(err, errLocalGone) {
			return err
		}
		if err == nil {
			log.Printf("backup: %s is on the server", name)
		}
		b.update(func(s *backupStore) {
			s.State.Pending = slices.DeleteFunc(s.State.Pending, func(n string) bool { return n == name })
		})
	}
	files, err := r.list()
	if err != nil {
		return err
	}
	for _, name := range expired(files, s.Server.Keep, time.Local) {
		if err := r.Remove(r.file(name)); err != nil {
			return fmt.Errorf("Alte Sicherung auf dem Server löschen: %w", err)
		}
		log.Printf("backup: deleted old %s on the server", name)
	}
	return nil
}

var errLocalGone = errors.New("Die Sicherung gibt es lokal nicht mehr.")

func uploadFile(r *remote, dir, name string) error {
	f, err := os.Open(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return errLocalGone
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return r.put(name, f, info.Size())
}

// ---------- API ----------

func backupErr(w http.ResponseWriter, err error) {
	code, kind := 500, ""
	switch {
	case errors.Is(err, errPassphraseNeeded), errors.Is(err, errPassphraseWrong):
		code, kind = 400, "passphrase"
	case errors.Is(err, errBusy):
		code = http.StatusConflict
	case errors.Is(err, os.ErrNotExist):
		code, err = 404, errors.New("Die Sicherung gibt es nicht mehr.")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error(), "code": kind})
}

// handleList never returns passphrase, passwords or private key.
func (b *backupService) handleList(w http.ResponseWriter, r *http.Request) {
	s := b.settings()
	if s.SSHKey == "" {
		key, err := newSSHKey()
		if err != nil {
			backupErr(w, err)
			return
		}
		b.update(func(s *backupStore) {
			if s.SSHKey == "" {
				s.SSHKey = key
			}
		})
		s = b.settings()
	}
	files, err := listBackups(b.app.cfg.BackupDir)
	if err != nil {
		backupErr(w, err)
		return
	}
	server := s.Server
	server.Password, server.HostKey = "", ""
	mail := s.Mail
	mail.Password = ""
	now := time.Now()
	zone, _ := now.Zone()
	resp := map[string]any{
		"files":          files,
		"schedule":       s.Schedule,
		"keep":           s.Keep,
		"encrypt":        s.Encrypt,
		"has_passphrase": s.Passphrase != "",
		"server":         server,
		"has_password":   s.Server.Password != "",
		"trusted":        s.Server.HostKey != "",
		"mail":           mail,
		"has_mail_pass":  s.Mail.Password != "",
		"public_key":     publicKeyLine(s.SSHKey),
		"state":          s.State,
		"zone":           zone,
		"now":            now.Format("15:04"),
	}
	if s.Schedule.Enabled {
		resp["next"] = s.Schedule.next(now)
	}
	writeJSON(w, resp)
}

func (b *backupService) handleCreate(w http.ResponseWriter, r *http.Request) {
	f, err := b.run(kindManual)
	if err != nil {
		backupErr(w, err)
		return
	}
	s := b.settings()
	resp := map[string]any{"file": f}
	if s.Server.Enabled {
		resp["upload_error"] = s.State.UploadError
	}
	writeJSON(w, resp)
}

func checkKeep(k Keep) error {
	if k.Daily < 1 || k.Weekly < 0 || k.Monthly < 0 || max(k.Daily, k.Weekly, k.Monthly) > 1000 {
		return errors.New("Löschregeln: mindestens 1 tägliche Sicherung, höchstens 1000.")
	}
	return nil
}

func (b *backupService) handleSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Schedule   Schedule `json:"schedule"`
		Keep       Keep     `json:"keep"`
		Encrypt    bool     `json:"encrypt"`
		Passphrase string   `json:"passphrase"` // empty = unchanged
	}
	if !readJSON(w, r, &in) {
		return
	}
	err := checkKeep(in.Keep)
	switch {
	case !clockRe.MatchString(in.Schedule.Time) || in.Schedule.Weekday < -1 || in.Schedule.Weekday > 6:
		err = errors.New("Bitte eine gültige Uhrzeit angeben.")
	case in.Passphrase != "" && len([]rune(in.Passphrase)) < 12:
		err = errors.New("Die Passphrase muss mindestens 12 Zeichen haben.")
	case in.Encrypt && in.Passphrase == "" && b.settings().Passphrase == "":
		err = errors.New("Für die Verschlüsselung bitte eine Passphrase angeben.")
	}
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := b.update(func(s *backupStore) {
		s.Schedule, s.Keep, s.Encrypt = in.Schedule, in.Keep, in.Encrypt
		if in.Passphrase != "" {
			s.Passphrase = in.Passphrase
		}
	}); err != nil {
		backupErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (b *backupService) handleServer(w http.ResponseWriter, r *http.Request) {
	var in ServerConfig
	if !readJSON(w, r, &in) {
		return
	}
	in.Host, in.User, in.Path = strings.TrimSpace(in.Host), strings.TrimSpace(in.User), strings.TrimSpace(in.Path)
	old := b.settings().Server
	sameServer := in.Host == old.Host && in.Port == old.Port
	err := checkKeep(in.Keep)
	switch {
	case in.Host == "" && !in.Enabled:
	case in.Host == "" || strings.ContainsAny(in.Host, " /@") || in.User == "":
		err = errors.New("Bitte Server und Benutzer angeben.")
	case in.Port < 1 || in.Port > 65535:
		err = errors.New("Ungültiger Port.")
	case in.Auth != "key" && in.Auth != "password":
		err = errors.New("Ungültige Anmeldeart.")
	case in.Auth == "password" && in.Password == "" && !(sameServer && old.Password != ""):
		// A saved password is never sent to another server.
		err = errors.New("Bitte das Passwort für den Server angeben.")
	}
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := b.update(func(s *backupStore) {
		in.HostKey = ""
		if sameServer {
			in.HostKey = s.Server.HostKey
			if in.Password == "" {
				in.Password = s.Server.Password
			}
		}
		if in.Auth == "key" {
			in.Password = ""
		}
		s.Server = in
		if !in.Enabled {
			s.State.Pending, s.State.UploadError = nil, ""
		}
	}); err != nil {
		backupErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// handleServerTest connects with the saved settings. If the server's key is
// not confirmed yet, it returns the fingerprint; the admin compares it and
// calls again with "accept".
func (b *backupService) handleServerTest(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Accept string `json:"accept"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !b.job.TryLock() {
		backupErr(w, errBusy)
		return
	}
	defer b.job.Unlock()
	s := b.settings()
	if s.Server.Host == "" {
		writeErr(w, 400, "Es ist kein Sicherungsserver eingerichtet.")
		return
	}
	rem, err := dialRemote(s.Server, s.SSHKey, true)
	var hostErr *hostKeyError
	if errors.As(err, &hostErr) {
		fp := fingerprint(hostErr.key)
		if in.Accept != fp {
			writeJSON(w, map[string]any{"fingerprint": fp, "type": hostErr.key.Type(), "changed": hostErr.changed})
			return
		}
		s.Server.HostKey = authorizedKey(hostErr.key)
		b.update(func(st *backupStore) {
			if st.Server.Host == s.Server.Host && st.Server.Port == s.Server.Port {
				st.Server.HostKey = s.Server.HostKey
			}
		})
		rem, err = dialRemote(s.Server, s.SSHKey, false)
	}
	if err != nil {
		backupErr(w, err)
		return
	}
	defer rem.Close()
	if err := rem.tryWrite(); err != nil {
		backupErr(w, err)
		return
	}
	files, err := rem.list()
	if err != nil {
		backupErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "files": len(files)})
}

func (b *backupService) handleServerFiles(w http.ResponseWriter, r *http.Request) {
	rem, err := b.dial()
	if err != nil {
		backupErr(w, err)
		return
	}
	defer rem.Close()
	files, err := rem.list()
	if err != nil {
		backupErr(w, err)
		return
	}
	writeJSON(w, files)
}

// fileArg returns the backup named in the address. The strict pattern also
// keeps every path outside of the backup directory out.
func fileArg(w http.ResponseWriter, name string) bool {
	if _, ok := parseBackupName(name); !ok {
		writeErr(w, 400, "Ungültiger Name.")
		return false
	}
	return true
}

// fetch puts a backup into dir, from the local directory or from the server.
func (b *backupService) fetch(name, dir string) (string, error) {
	local := filepath.Join(b.app.cfg.BackupDir, name)
	if _, err := os.Stat(local); err == nil {
		return local, nil
	}
	if b.settings().Server.Host == "" {
		return "", os.ErrNotExist
	}
	rem, err := b.dial()
	if err != nil {
		return "", err
	}
	defer rem.Close()
	dst := filepath.Join(dir, name)
	return dst, rem.get(name, dst)
}

func (b *backupService) tempDir() (string, error) {
	if err := os.MkdirAll(b.app.cfg.BackupDir, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(b.app.cfg.BackupDir, ".tmp-")
}

func (b *backupService) handleDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !fileArg(w, name) {
		return
	}
	dir, err := b.tempDir()
	if err != nil {
		backupErr(w, err)
		return
	}
	defer os.RemoveAll(dir)
	path, err := b.fetch(name, dir)
	if err != nil {
		backupErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, path)
}

func (b *backupService) handleDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !fileArg(w, name) {
		return
	}
	if !b.job.TryLock() {
		backupErr(w, errBusy)
		return
	}
	defer b.job.Unlock()
	var err error
	if r.URL.Query().Get("where") == "server" {
		var rem *remote
		if rem, err = b.dial(); err == nil {
			err = rem.Remove(rem.file(name))
			rem.Close()
		}
	} else {
		err = os.Remove(filepath.Join(b.app.cfg.BackupDir, name))
	}
	if err != nil {
		backupErr(w, err)
		return
	}
	log.Printf("backup: %s deleted by %q (%s)", name, currentUser(r).Username, r.URL.Query().Get("where"))
	writeJSON(w, map[string]any{"ok": true})
}

func (b *backupService) handleUpload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !fileArg(w, name) {
		return
	}
	if !b.job.TryLock() {
		backupErr(w, errBusy)
		return
	}
	defer b.job.Unlock()
	rem, err := b.dial()
	if err == nil {
		err = uploadFile(rem, b.app.cfg.BackupDir, name)
		rem.Close()
	}
	if err != nil {
		backupErr(w, err)
		return
	}
	b.update(func(s *backupStore) {
		s.State.Pending = slices.DeleteFunc(s.State.Pending, func(n string) bool { return n == name })
	})
	writeJSON(w, map[string]any{"ok": true})
}

// ---------- restore: open, look at it, confirm ----------

// open unpacks and checks a backup and remembers it for handleRestore.
func (b *backupService) open(w http.ResponseWriter, passphrase string, get func(dir string) (string, error)) {
	if !b.job.TryLock() {
		backupErr(w, errBusy)
		return
	}
	defer b.job.Unlock()
	b.forget()
	dir, err := b.tempDir()
	if err != nil {
		backupErr(w, err)
		return
	}
	path, err := get(dir)
	var m *Manifest
	if err == nil {
		if passphrase == "" {
			passphrase = b.settings().Passphrase
		}
		m, err = openBackup(path, filepath.Join(dir, "content"), passphrase)
	}
	if err != nil {
		os.RemoveAll(dir)
		backupErr(w, err)
		return
	}
	var now Manifest
	if err := countRows(b.app.db, &now); err != nil {
		os.RemoveAll(dir)
		backupErr(w, err)
		return
	}
	token := randomToken(16)
	b.mu.Lock()
	b.opened.token, b.opened.dir = token, dir
	b.mu.Unlock()
	time.AfterFunc(30*time.Minute, func() {
		b.job.Lock()
		defer b.job.Unlock()
		b.mu.Lock()
		same := b.opened.token == token
		b.mu.Unlock()
		if same {
			b.forget()
		}
	})
	writeJSON(w, map[string]any{"token": token, "backup": m, "current": now})
}

func (b *backupService) forget() {
	b.mu.Lock()
	dir := b.opened.dir
	b.opened.token, b.opened.dir = "", ""
	b.mu.Unlock()
	if dir != "" {
		os.RemoveAll(dir)
	}
}

func (b *backupService) handleOpen(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name       string `json:"name"`
		Passphrase string `json:"passphrase"`
	}
	if !readJSON(w, r, &in) || !fileArg(w, in.Name) {
		return
	}
	b.open(w, in.Passphrase, func(dir string) (string, error) { return b.fetch(in.Name, dir) })
}

// handleImport takes an uploaded file. The form field "passphrase" has to come
// before "file", because the upload is written to disk while it arrives.
func (b *backupService) handleImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBackupSize)
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, 400, "Ungültige Anfrage.")
		return
	}
	passphrase := ""
	for {
		part, err := mr.NextPart()
		if err != nil {
			writeErr(w, 400, "Bitte eine Datei auswählen.")
			return
		}
		switch part.FormName() {
		case "passphrase":
			data, err := io.ReadAll(io.LimitReader(part, 4096))
			if err != nil {
				writeErr(w, 400, "Ungültige Anfrage.")
				return
			}
			passphrase = string(data)
		case "file":
			b.open(w, passphrase, func(dir string) (string, error) {
				dst := filepath.Join(dir, "import")
				return dst, writeFile(dst, part)
			})
			return
		}
	}
}

func (b *backupService) handleRestore(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !b.job.TryLock() {
		backupErr(w, errBusy)
		return
	}
	defer b.job.Unlock()
	b.mu.Lock()
	token, dir := b.opened.token, b.opened.dir
	b.mu.Unlock()
	if token == "" || in.Token != token {
		writeErr(w, 409, "Die geöffnete Sicherung ist abgelaufen. Bitte noch einmal auswählen.")
		return
	}
	defer b.forget()
	safety, err := b.app.restoreBackup(filepath.Join(dir, "content"), b.settings().passphrase())
	if err != nil {
		log.Printf("backup: restore: %v", err)
		backupErr(w, err)
		return
	}
	b.prune()
	log.Printf("backup: restored by %q, previous state saved as %s", currentUser(r).Username, safety.Name)
	writeJSON(w, map[string]any{"ok": true, "safety": safety})
}
