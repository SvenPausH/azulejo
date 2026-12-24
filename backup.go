package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"filippo.io/age"
	"modernc.org/sqlite"
)

// A backup is one file: a .tar.gz with manifest.json, a snapshot of the
// database and the logos the tiles use. With a passphrase it is wrapped in the
// age format (.age), so it can also be opened without Azulejo:
// age -d backup.tar.gz.age | tar xz

const (
	backupFormat  = 1
	kindAuto      = "auto"
	kindManual    = "manual"
	kindSafety    = "safety" // made right before a restore
	keepSafety    = 3
	maxBackupSize = 2 << 30 // unpacked, protects the disk from broken or malicious archives
)

var iconNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]+\.(png|svg|jpg|webp|gif|ico)$`)
var backupNameRe = regexp.MustCompile(`^azulejo-(\d{8}T\d{6}Z)-(auto|manual|safety)\.tar\.gz(\.age)?$`)

const backupTimeLayout = "20060102T150405Z"

var errPassphraseNeeded = errors.New("Die Sicherung ist verschlüsselt. Bitte die Passphrase angeben.")
var errPassphraseWrong = errors.New("Die Passphrase passt nicht zu dieser Sicherung.")

type Manifest struct {
	Format  int       `json:"format"`
	Version string    `json:"version"` // Azulejo version that wrote the backup
	Schema  int       `json:"schema"`
	Created time.Time `json:"created"`
	Kind    string    `json:"kind"`
	Users   int       `json:"users"`
	Groups  int       `json:"groups"`
	Tiles   int       `json:"tiles"`
}

type BackupFile struct {
	Name      string    `json:"name"`
	Created   time.Time `json:"created"`
	Kind      string    `json:"kind"`
	Encrypted bool      `json:"encrypted"`
	Size      int64     `json:"size"`
}

// parseBackupName reads date and kind from a file name. Everything that is
// not named like a backup is never listed, read or deleted.
func parseBackupName(name string) (BackupFile, bool) {
	m := backupNameRe.FindStringSubmatch(name)
	if m == nil {
		return BackupFile{}, false
	}
	t, err := time.Parse(backupTimeLayout, m[1])
	if err != nil {
		return BackupFile{}, false
	}
	return BackupFile{Name: name, Created: t, Kind: m[2], Encrypted: m[3] != ""}, true
}

func sortNewestFirst(files []BackupFile) {
	slices.SortFunc(files, func(a, b BackupFile) int { return strings.Compare(b.Name, a.Name) })
}

func listBackups(dir string) ([]BackupFile, error) {
	files := []BackupFile{}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return files, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		f, ok := parseBackupName(e.Name())
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		f.Size = info.Size()
		files = append(files, f)
	}
	sortNewestFirst(files)
	return files, nil
}

// ---------- retention ----------

// Keep says how many days, weeks and months with a backup are kept. The newest
// backup of each counts.
type Keep struct {
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
}

// expired returns the backups that no rule keeps. Manual backups are never
// deleted automatically, and the newest automatic one always stays.
func expired(files []BackupFile, keep Keep, loc *time.Location) []string {
	files = slices.Clone(files)
	sortNewestFirst(files)
	rules := []struct {
		n    int
		slot func(time.Time) string
	}{
		{max(keep.Daily, 1), func(t time.Time) string { return t.Format("2006-01-02") }},
		{keep.Weekly, func(t time.Time) string { y, w := t.ISOWeek(); return fmt.Sprint(y, "-", w) }},
		{keep.Monthly, func(t time.Time) string { return t.Format("2006-01") }},
	}
	seen := make([]map[string]bool, len(rules))
	for i := range seen {
		seen[i] = map[string]bool{}
	}
	var out []string
	safety := 0
	for _, f := range files {
		switch f.Kind {
		case kindSafety:
			if safety++; safety > keepSafety {
				out = append(out, f.Name)
			}
		case kindAuto:
			kept := false
			for i, r := range rules {
				slot := r.slot(f.Created.In(loc))
				if !seen[i][slot] && len(seen[i]) < r.n {
					seen[i][slot] = true
					kept = true
				}
			}
			if !kept {
				out = append(out, f.Name)
			}
		}
	}
	return out
}

// ---------- create ----------

// createBackup writes a new backup into the backup directory. It is read back
// completely before it gets its final name, so a listed backup is a good one.
func (a *App) createBackup(kind, passphrase string) (BackupFile, error) {
	none := BackupFile{}
	dir := a.cfg.BackupDir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return none, err
	}
	tmp, err := os.MkdirTemp(dir, ".tmp-")
	if err != nil {
		return none, err
	}
	defer os.RemoveAll(tmp)

	// A consistent copy, also while the portal is in use.
	snap := filepath.Join(tmp, "azulejo.db")
	if _, err := a.db.Exec(`VACUUM INTO ?`, snap); err != nil {
		return none, fmt.Errorf("Kopie der Datenbank: %w", err)
	}
	created := time.Now().UTC().Truncate(time.Second)
	m := Manifest{Format: backupFormat, Version: version, Created: created, Kind: kind}
	icons, err := inspectSnapshot(snap, &m)
	if err != nil {
		return none, err
	}

	packed := filepath.Join(tmp, "packed")
	if err := a.packBackup(packed, snap, icons, m, passphrase); err != nil {
		return none, err
	}
	check := filepath.Join(tmp, "check")
	if _, err := openBackup(packed, check, passphrase); err != nil {
		return none, fmt.Errorf("Prüfung der neuen Sicherung: %w", err)
	}

	for {
		name := "azulejo-" + created.Format(backupTimeLayout) + "-" + kind + ".tar.gz"
		if passphrase != "" {
			name += ".age"
		}
		final := filepath.Join(dir, name)
		if _, err := os.Lstat(final); err == nil {
			created = created.Add(time.Second)
			continue
		}
		if err := os.Rename(packed, final); err != nil {
			return none, err
		}
		f, _ := parseBackupName(name)
		if info, err := os.Stat(final); err == nil {
			f.Size = info.Size()
		}
		log.Printf("backup: created %s (%d bytes)", name, f.Size)
		return f, nil
	}
}

// inspectSnapshot fills the manifest, removes the login sessions and returns
// the names of the logos in use.
func inspectSnapshot(path string, m *Manifest) ([]string, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`DELETE FROM sessions`); err != nil {
		return nil, err
	}
	if err := countRows(db, m); err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT DISTINCT icon FROM tiles WHERE icon LIKE '/icons/%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var icons []string
	for rows.Next() {
		var icon string
		if err := rows.Scan(&icon); err != nil {
			return nil, err
		}
		if name := strings.TrimPrefix(icon, "/icons/"); iconNameRe.MatchString(name) {
			icons = append(icons, name)
		}
	}
	return icons, rows.Err()
}

func countRows(db *sql.DB, m *Manifest) error {
	return db.QueryRow(`SELECT (SELECT user_version FROM pragma_user_version), (SELECT COUNT(*) FROM users),
		(SELECT COUNT(*) FROM groups), (SELECT COUNT(*) FROM tiles)`).Scan(&m.Schema, &m.Users, &m.Groups, &m.Tiles)
}

func (a *App) packBackup(dst, snap string, icons []string, m Manifest, passphrase string) (err error) {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	var out io.Writer = f
	var enc io.WriteCloser
	if passphrase != "" {
		r, err := age.NewScryptRecipient(passphrase)
		if err != nil {
			return err
		}
		r.SetWorkFactor(16) // 64 MB of memory instead of 256, for a Raspberry Pi
		if enc, err = age.Encrypt(f, r); err != nil {
			return err
		}
		out = enc
	}
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)

	head, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(head)), ModTime: m.Created}); err != nil {
		return err
	}
	if _, err := tw.Write(head); err != nil {
		return err
	}
	add := func(name, path string) error {
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		info, err := in.Stat()
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: info.Size(), ModTime: m.Created}); err != nil {
			return err
		}
		_, err = io.Copy(tw, in)
		return err
	}
	if err := add("azulejo.db", snap); err != nil {
		return err
	}
	for _, name := range icons {
		err := add("icons/"+name, filepath.Join(a.iconDir(), name))
		if errors.Is(err, os.ErrNotExist) {
			log.Printf("backup: logo %s is missing, skipped", name)
			continue
		}
		if err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if enc != nil {
		if err := enc.Close(); err != nil {
			return err
		}
	}
	return f.Sync()
}

// ---------- open and check ----------

// openBackup unpacks a backup into dir and prepares it for a restore: the
// database is checked and brought to the current schema.
func openBackup(path, dir, passphrase string) (*Manifest, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m, err := unpackBackup(f, dir, passphrase)
	if err != nil {
		return nil, err
	}
	if err := prepareDB(filepath.Join(dir, "azulejo.db"), m); err != nil {
		return nil, err
	}
	return m, nil
}

func unpackBackup(r io.Reader, dir, passphrase string) (*Manifest, error) {
	bad := func(err error) error { return fmt.Errorf("Die Datei ist keine lesbare Azulejo-Sicherung: %w", err) }
	if err := os.MkdirAll(filepath.Join(dir, "icons"), 0o700); err != nil {
		return nil, err
	}
	br := bufio.NewReader(r)
	var in io.Reader = br
	if head, _ := br.Peek(len("age-encryption.org/")); string(head) == "age-encryption.org/" {
		if passphrase == "" {
			return nil, errPassphraseNeeded
		}
		id, err := age.NewScryptIdentity(passphrase)
		if err != nil {
			return nil, err
		}
		id.SetMaxWorkFactor(18)
		in, err = age.Decrypt(br, id)
		var noMatch *age.NoIdentityMatchError
		if errors.As(err, &noMatch) {
			return nil, errPassphraseWrong
		}
		if err != nil {
			return nil, bad(err)
		}
	}
	gz, err := gzip.NewReader(in)
	if err != nil {
		return nil, bad(err)
	}
	limited := &io.LimitedReader{R: gz, N: maxBackupSize}
	tr := tar.NewReader(limited)
	var m *Manifest
	hasDB := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, bad(err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if m == nil {
			// The manifest comes first, so a newer format is recognized early.
			if hdr.Name != "manifest.json" {
				return nil, bad(errors.New("manifest.json fehlt"))
			}
			m = &Manifest{}
			if err := json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(m); err != nil {
				return nil, bad(err)
			}
			if m.Format > backupFormat {
				return nil, errNewerBackup(m)
			}
			continue
		}
		var dst string
		if hdr.Name == "azulejo.db" {
			dst, hasDB = filepath.Join(dir, "azulejo.db"), true
		} else if name, ok := strings.CutPrefix(hdr.Name, "icons/"); ok && iconNameRe.MatchString(name) {
			dst = filepath.Join(dir, "icons", name)
		} else {
			continue
		}
		if err := writeFile(dst, tr); err != nil {
			return nil, bad(err)
		}
	}
	if m == nil || !hasDB {
		return nil, bad(errors.New("Inhalt unvollständig"))
	}
	// Read to the end, so that the checksums are verified.
	if _, err := io.Copy(io.Discard, limited); err != nil {
		return nil, bad(err)
	}
	return m, nil
}

func errNewerBackup(m *Manifest) error {
	return fmt.Errorf("Die Sicherung stammt von einer neueren Azulejo-Version (%s). Bitte zuerst Azulejo aktualisieren.", m.Version)
}

func writeFile(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// prepareDB checks a database from a backup and updates it to the current
// schema. It works on the unpacked copy, the live database is not touched.
func prepareDB(path string, m *Manifest) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	damaged := func(err error) error { return fmt.Errorf("Die Datenbank in der Sicherung ist beschädigt: %w", err) }

	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return damaged(err)
	}
	if v > schemaVersion {
		return errNewerBackup(m)
	}
	var result string
	if err := db.QueryRow(`PRAGMA integrity_check(1)`).Scan(&result); err != nil {
		return damaged(err)
	}
	if result != "ok" {
		return damaged(errors.New(result))
	}
	// Azulejo uses neither, so they can only come from a manipulated file.
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type IN ('trigger', 'view')`).Scan(&n); err != nil {
		return damaged(err)
	}
	if n > 0 {
		return errors.New("Die Datenbank in der Sicherung enthält fremde Elemente (Trigger oder Views).")
	}
	if err := migrate(db); err != nil {
		return damaged(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&n); err != nil {
		return damaged(err)
	}
	if n > 0 {
		return damaged(fmt.Errorf("%d ungültige Verweise", n))
	}
	for _, q := range []string{`SELECT ` + userCols + ` FROM users LIMIT 1`, `SELECT ` + tileCols + ` FROM tiles LIMIT 1`} {
		rows, err := db.Query(q)
		if err != nil {
			return damaged(err)
		}
		rows.Close()
	}
	// Old logins must not come back to life.
	if _, err := db.Exec(`DELETE FROM sessions`); err != nil {
		return damaged(err)
	}
	if err := countRows(db, m); err != nil {
		return damaged(err)
	}
	if m.Users == 0 {
		return errors.New("Die Sicherung enthält keine Benutzer.")
	}
	return nil
}

// ---------- restore ----------

// applyBackup replaces the live data with a backup unpacked by openBackup.
// SQLite copies the database in one transaction: it works while the portal is
// running, and a crash halfway leaves the old data in place.
func (a *App) applyBackup(dir string) error {
	icons, err := os.ReadDir(filepath.Join(dir, "icons"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(a.iconDir(), 0o755); err != nil {
		return err
	}
	// Logo names are random and never reused, so existing files can stay.
	for _, e := range icons {
		data, err := os.ReadFile(filepath.Join(dir, "icons", e.Name()))
		if err != nil {
			return err
		}
		dst := filepath.Join(a.iconDir(), e.Name())
		if err := os.WriteFile(dst+".tmp", data, 0o644); err != nil {
			return err
		}
		if err := os.Rename(dst+".tmp", dst); err != nil {
			return err
		}
	}

	conn, err := a.db.Conn(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(dc any) error {
		c, ok := dc.(interface {
			NewRestore(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("sqlite driver cannot restore")
		}
		b, err := c.NewRestore(filepath.Join(dir, "azulejo.db"))
		if err != nil {
			return err
		}
		if _, err := b.Step(-1); err != nil {
			b.Finish()
			return err
		}
		return b.Finish()
	})
}

// restoreBackup makes a safety backup of the current state and then applies
// the unpacked one.
func (a *App) restoreBackup(dir, passphrase string) (BackupFile, error) {
	safety, err := a.createBackup(kindSafety, passphrase)
	if err != nil {
		return safety, fmt.Errorf("Sicherung des aktuellen Stands fehlgeschlagen, es wurde nichts geändert: %w", err)
	}
	if err := a.applyBackup(dir); err != nil {
		return safety, fmt.Errorf("Wiederherstellung fehlgeschlagen: %w", err)
	}
	return safety, nil
}

// ---------- command line ----------

// The command line works without a login, for the case that nobody gets in.

func (a *App) cliListBackups() error {
	files, err := listBackups(a.cfg.BackupDir)
	if err != nil {
		return err
	}
	for _, f := range files {
		fmt.Printf("%s  %8d KB  %s\n", f.Created.Local().Format("2006-01-02 15:04"), (f.Size+1023)/1024, f.Name)
	}
	if len(files) == 0 {
		fmt.Println("No backups in", a.cfg.BackupDir)
	}
	return nil
}

func (a *App) cliRestore(name, passphrase string) error {
	path := name
	if _, ok := parseBackupName(name); ok {
		path = filepath.Join(a.cfg.BackupDir, name)
	}
	configured := loadBackupStore(a.cfg.DataDir).passphrase()
	if passphrase == "" {
		passphrase = configured
	}
	if err := os.MkdirAll(a.cfg.BackupDir, 0o700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(a.cfg.BackupDir, ".tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	m, err := openBackup(path, filepath.Join(dir, "content"), passphrase)
	if err != nil {
		return err
	}
	safety, err := a.restoreBackup(filepath.Join(dir, "content"), configured)
	if err != nil {
		return err
	}
	fmt.Printf("Restored the state of %s: %d users, %d groups, %d tiles.\nThe previous state was saved as %s\n",
		m.Created.Local().Format("2006-01-02 15:04"), m.Users, m.Groups, m.Tiles, safety.Name)
	return nil
}
