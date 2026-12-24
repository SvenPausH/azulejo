package main

import (
	"database/sql"
	"fmt"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// schemaVersion is stored in the database (PRAGMA user_version). Raise it with
// every change of the schema: a backup from a newer version is not restored.
const schemaVersion = 1

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	username      TEXT NOT NULL UNIQUE COLLATE NOCASE,
	display_name  TEXT NOT NULL DEFAULT '',
	email         TEXT NOT NULL DEFAULT '',
	password_hash TEXT NOT NULL DEFAULT '',
	is_admin      INTEGER NOT NULL DEFAULT 0,
	source        TEXT NOT NULL DEFAULT 'local',
	oidc_sub      TEXT UNIQUE,
	disabled      INTEGER NOT NULL DEFAULT 0,
	created_at    TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE TABLE IF NOT EXISTS groups (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	name        TEXT NOT NULL UNIQUE COLLATE NOCASE,
	description TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS user_groups (
	user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	group_id INTEGER NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
	PRIMARY KEY (user_id, group_id)
);
CREATE TABLE IF NOT EXISTS tiles (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	title        TEXT NOT NULL,
	description  TEXT NOT NULL DEFAULT '',
	category     TEXT NOT NULL DEFAULT '',
	internal_url TEXT NOT NULL DEFAULT '',
	external_url TEXT NOT NULL DEFAULT '',
	preferred    TEXT NOT NULL DEFAULT 'external',
	icon         TEXT NOT NULL DEFAULT '',
	color        TEXT NOT NULL DEFAULT '',
	owner_id     INTEGER REFERENCES users(id) ON DELETE CASCADE,
	visibility   TEXT NOT NULL DEFAULT 'public',
	new_tab      INTEGER NOT NULL DEFAULT 1,
	sort         INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS tile_groups (
	tile_id  INTEGER NOT NULL REFERENCES tiles(id) ON DELETE CASCADE,
	group_id INTEGER NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
	PRIMARY KEY (tile_id, group_id)
);
CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS favorites (
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	tile_id INTEGER NOT NULL REFERENCES tiles(id) ON DELETE CASCADE,
	sort    INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, tile_id)
);
CREATE TABLE IF NOT EXISTS avatars (
	user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	type    TEXT NOT NULL,
	hash    TEXT NOT NULL,
	data    BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

func openDB(dataDir string) (*sql.DB, error) {
	path := filepath.Join(dataDir, "azulejo.db")
	dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: one writer, keeps things simple and safe
	if err := migrate(db); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	return db, nil
}

// migrate brings a database to the current schema.
func migrate(db *sql.DB) error {
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	if v >= schemaVersion {
		return nil
	}
	_, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion))
	return err
}

type User struct {
	ID          int64    `json:"id"`
	Username    string   `json:"username"`
	DisplayName string   `json:"display_name"`
	Email       string   `json:"email"`
	IsAdmin     bool     `json:"is_admin"`
	Source      string   `json:"source"`
	Disabled    bool     `json:"disabled"`
	Groups      []int64  `json:"groups"`
	GroupNames  []string `json:"group_names,omitempty"`
	HasPassword bool     `json:"has_password"`
	SSOLinked   bool     `json:"sso_linked"`
	CreatedAt   string   `json:"created_at,omitempty"`
	Avatar      string   `json:"avatar,omitempty"` // hash of the profile picture, empty if there is none
}

type Group struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type Tile struct {
	ID          int64   `json:"id"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Category    string  `json:"category"`
	InternalURL string  `json:"internal_url"`
	ExternalURL string  `json:"external_url"`
	Preferred   string  `json:"preferred"`
	Icon        string  `json:"icon"`
	Color       string  `json:"color"`
	OwnerID     *int64  `json:"owner_id"`
	Visibility  string  `json:"visibility"` // public | users | groups
	NewTab      bool    `json:"new_tab"`
	Sort        int     `json:"sort"`
	Groups      []int64 `json:"groups"`
}

const userCols = `id, username, display_name, email, password_hash, is_admin, source, disabled, created_at, oidc_sub IS NOT NULL,
	COALESCE((SELECT hash FROM avatars WHERE user_id = users.id), '')`

func scanUser(row interface{ Scan(...any) error }) (*User, string, error) {
	u := &User{}
	var hash string
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.Email, &hash, &u.IsAdmin, &u.Source, &u.Disabled, &u.CreatedAt, &u.SSOLinked, &u.Avatar)
	if err != nil {
		return nil, "", err
	}
	u.HasPassword = hash != ""
	return u, hash, nil
}

func (a *App) userByID(id int64) (*User, error) {
	u, _, err := scanUser(a.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	return u, a.loadUserGroups(u)
}

func (a *App) userByName(name string) (*User, string, error) {
	return scanUser(a.db.QueryRow(`SELECT `+userCols+` FROM users WHERE username = ?`, name))
}

func (a *App) loadUserGroups(u *User) error {
	rows, err := a.db.Query(`SELECT g.id, g.name FROM user_groups ug JOIN groups g ON g.id = ug.group_id WHERE ug.user_id = ? ORDER BY g.name`, u.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	u.Groups, u.GroupNames = []int64{}, []string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		u.Groups = append(u.Groups, id)
		u.GroupNames = append(u.GroupNames, name)
	}
	return rows.Err()
}

func (a *App) listUsers() ([]*User, error) {
	rows, err := a.db.Query(`SELECT ` + userCols + ` FROM users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	var users []*User
	for rows.Next() {
		u, _, err := scanUser(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		users = append(users, u)
	}
	rows.Close()
	for _, u := range users {
		if err := a.loadUserGroups(u); err != nil {
			return nil, err
		}
	}
	return users, nil
}

func (a *App) setUserGroups(tx *sql.Tx, userID int64, groups []int64) error {
	if _, err := tx.Exec(`DELETE FROM user_groups WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, g := range groups {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO user_groups (user_id, group_id) SELECT ?, id FROM groups WHERE id = ?`, userID, g); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) listGroups() ([]Group, error) {
	rows, err := a.db.Query(`SELECT id, name, description FROM groups ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Group{}
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.Name, &g.Description); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

const tileCols = `id, title, description, category, internal_url, external_url, preferred, icon, color, owner_id, visibility, new_tab, sort`

func (a *App) queryTiles(where string, args ...any) ([]*Tile, error) {
	rows, err := a.db.Query(`SELECT `+tileCols+` FROM tiles `+where+` ORDER BY sort, title COLLATE NOCASE`, args...)
	if err != nil {
		return nil, err
	}
	tiles := []*Tile{}
	byID := map[int64]*Tile{}
	for rows.Next() {
		t := &Tile{Groups: []int64{}}
		var owner sql.NullInt64
		if err := rows.Scan(&t.ID, &t.Title, &t.Description, &t.Category, &t.InternalURL, &t.ExternalURL,
			&t.Preferred, &t.Icon, &t.Color, &owner, &t.Visibility, &t.NewTab, &t.Sort); err != nil {
			rows.Close()
			return nil, err
		}
		if owner.Valid {
			t.OwnerID = &owner.Int64
		}
		tiles = append(tiles, t)
		byID[t.ID] = t
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	grows, err := a.db.Query(`SELECT tile_id, group_id FROM tile_groups`)
	if err != nil {
		return nil, err
	}
	defer grows.Close()
	for grows.Next() {
		var tid, gid int64
		if err := grows.Scan(&tid, &gid); err != nil {
			return nil, err
		}
		if t := byID[tid]; t != nil {
			t.Groups = append(t.Groups, gid)
		}
	}
	return tiles, grows.Err()
}

func (a *App) tileByID(id int64) (*Tile, error) {
	tiles, err := a.queryTiles(`WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(tiles) == 0 {
		return nil, sql.ErrNoRows
	}
	return tiles[0], nil
}

// visibleTiles returns the shared tiles the user may see plus their own.
func (a *App) visibleTiles(u *User) ([]*Tile, error) {
	if u == nil {
		return a.queryTiles(`WHERE owner_id IS NULL AND visibility = 'public'`)
	}
	all, err := a.queryTiles(`WHERE owner_id IS NULL OR owner_id = ?`, u.ID)
	if err != nil {
		return nil, err
	}
	mine := map[int64]bool{}
	for _, g := range u.Groups {
		mine[g] = true
	}
	out := []*Tile{}
	for _, t := range all {
		switch {
		case t.OwnerID != nil:
			out = append(out, t)
		case t.Visibility == "public", t.Visibility == "users":
			out = append(out, t)
		case t.Visibility == "groups":
			for _, g := range t.Groups {
				if mine[g] {
					out = append(out, t)
					break
				}
			}
			if len(t.Groups) == 0 && u.IsAdmin {
				out = append(out, t)
			}
		}
	}
	return out, nil
}

func (a *App) setTileGroups(tx *sql.Tx, tileID int64, groups []int64) error {
	if _, err := tx.Exec(`DELETE FROM tile_groups WHERE tile_id = ?`, tileID); err != nil {
		return err
	}
	for _, g := range groups {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO tile_groups (tile_id, group_id) SELECT ?, id FROM groups WHERE id = ?`, tileID, g); err != nil {
			return err
		}
	}
	return nil
}

// favorites returns the user's favorite tile ids in their chosen order.
func (a *App) favorites(userID int64) ([]int64, error) {
	rows, err := a.db.Query(`SELECT tile_id FROM favorites WHERE user_id = ? ORDER BY sort, rowid`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
