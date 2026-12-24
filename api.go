package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeErr(w, 400, "Ungültige Anfrage: "+err.Error())
		return false
	}
	return true
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil
}

func requireUser(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if currentUser(r) == nil {
			writeErr(w, 401, "Bitte anmelden.")
			return
		}
		h(w, r)
	}
}

func requireAdmin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := currentUser(r)
		if u == nil {
			writeErr(w, 401, "Bitte anmelden.")
			return
		}
		if !u.IsAdmin {
			writeErr(w, 403, "Nur für Administratoren.")
			return
		}
		h(w, r)
	}
}

// ---------- state ----------

func (a *App) handleState(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	tiles, err := a.visibleTiles(u)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	resp := map[string]any{
		"title":   a.cfg.Title,
		"user":    u,
		"network": a.detectNetwork(r),
		"tiles":   tiles,
		"sso":     map[string]any{"enabled": a.cfg.OIDC.Enabled, "name": a.cfg.OIDC.Name},
		"version": version,
	}
	if u != nil && u.IsAdmin && a.backup != nil {
		resp["backup_failed"] = a.backup.failed()
	}
	if u != nil {
		groups, err := a.listGroups()
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		resp["groups"] = groups
		// Only favorites the user can still see.
		visible := map[int64]bool{}
		for _, t := range tiles {
			visible[t.ID] = true
		}
		favs, err := a.favorites(u.ID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		shown := []int64{}
		for _, id := range favs {
			if visible[id] {
				shown = append(shown, id)
			}
		}
		resp["favorites"] = shown
	}
	writeJSON(w, resp)
}

// ---------- tiles ----------

var colorRe = regexp.MustCompile(`^(#[0-9a-fA-F]{3,8})?$`)
var iconPathRe = regexp.MustCompile(`^(/icons/[A-Za-z0-9_-]+\.(png|svg|jpg|webp|gif|ico))?$`)

func cleanURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("Ungültige Adresse: " + s)
	}
	return u.String(), nil
}

type tileInput struct {
	Tile
	Shared bool `json:"shared"`
}

func (a *App) validateTile(t *Tile) error {
	t.Title = strings.TrimSpace(t.Title)
	if t.Title == "" {
		return errors.New("Bitte einen Namen angeben.")
	}
	var err error
	if t.InternalURL, err = cleanURL(t.InternalURL); err != nil {
		return err
	}
	if t.ExternalURL, err = cleanURL(t.ExternalURL); err != nil {
		return err
	}
	if t.InternalURL == "" && t.ExternalURL == "" {
		return errors.New("Bitte mindestens eine Adresse angeben.")
	}
	if t.Preferred != "internal" {
		t.Preferred = "external"
	}
	switch t.Visibility {
	case "public", "users", "groups":
	default:
		t.Visibility = "public"
	}
	if !colorRe.MatchString(t.Color) {
		return errors.New("Ungültige Farbe.")
	}
	if !iconPathRe.MatchString(t.Icon) {
		return errors.New("Ungültiges Logo.")
	}
	t.Category = strings.TrimSpace(t.Category)
	t.Description = strings.TrimSpace(t.Description)
	if t.Groups == nil {
		t.Groups = []int64{}
	}
	return nil
}

func (a *App) canEditTile(u *User, t *Tile) bool {
	if t.OwnerID == nil {
		return u.IsAdmin
	}
	return *t.OwnerID == u.ID
}

func (a *App) handleTileCreate(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in tileInput
	if !readJSON(w, r, &in) {
		return
	}
	t := &in.Tile
	if err := a.validateTile(t); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var owner any = u.ID
	if in.Shared {
		if !u.IsAdmin {
			writeErr(w, 403, "Nur Administratoren können freigegebene Kacheln anlegen.")
			return
		}
		owner = nil
	} else {
		t.Visibility, t.Groups = "users", []int64{}
	}
	tx, err := a.db.Begin()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO tiles (title, description, category, internal_url, external_url, preferred, icon, color, owner_id, visibility, new_tab, sort)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.Title, t.Description, t.Category, t.InternalURL, t.ExternalURL, t.Preferred, t.Icon, t.Color, owner, t.Visibility, t.NewTab, t.Sort)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	id, _ := res.LastInsertId()
	if err := a.setTileGroups(tx, id, t.Groups); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	nt, _ := a.tileByID(id)
	writeJSON(w, nt)
}

func (a *App) handleTileUpdate(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "Ungültige ID.")
		return
	}
	old, err := a.tileByID(id)
	if err != nil {
		writeErr(w, 404, "Kachel nicht gefunden.")
		return
	}
	if !a.canEditTile(u, old) {
		writeErr(w, 403, "Diese Kachel darfst du nicht ändern.")
		return
	}
	var in tileInput
	if !readJSON(w, r, &in) {
		return
	}
	t := &in.Tile
	if err := a.validateTile(t); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// Admins may turn a personal tile into a shared one and back. Taking a
	// shared tile back makes it the admin's own personal tile.
	var owner any
	if old.OwnerID != nil {
		owner = *old.OwnerID
	}
	if u.IsAdmin {
		if in.Shared {
			owner = nil
		} else if old.OwnerID == nil {
			owner = u.ID
		}
	}
	if owner != nil {
		t.Visibility, t.Groups = "users", []int64{}
	}
	tx, err := a.db.Begin()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	_, err = tx.Exec(`UPDATE tiles SET title=?, description=?, category=?, internal_url=?, external_url=?, preferred=?, icon=?, color=?, owner_id=?, visibility=?, new_tab=?, sort=? WHERE id=?`,
		t.Title, t.Description, t.Category, t.InternalURL, t.ExternalURL, t.Preferred, t.Icon, t.Color, owner, t.Visibility, t.NewTab, t.Sort, id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := a.setTileGroups(tx, id, t.Groups); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	nt, _ := a.tileByID(id)
	writeJSON(w, nt)
}

func (a *App) handleTileDelete(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "Ungültige ID.")
		return
	}
	t, err := a.tileByID(id)
	if err != nil {
		writeErr(w, 404, "Kachel nicht gefunden.")
		return
	}
	if !a.canEditTile(u, t) {
		writeErr(w, 403, "Diese Kachel darfst du nicht löschen.")
		return
	}
	a.db.Exec(`DELETE FROM tiles WHERE id = ?`, id)
	writeJSON(w, map[string]any{"ok": true})
}

// handleTileOrder saves a new order: a list of tile ids, first = top.
func (a *App) handleTileOrder(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var ids []int64
	if !readJSON(w, r, &ids) {
		return
	}
	tx, err := a.db.Begin()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	for i, id := range ids {
		if u.IsAdmin {
			tx.Exec(`UPDATE tiles SET sort = ? WHERE id = ? AND (owner_id IS NULL OR owner_id = ?)`, i*10, id, u.ID)
		} else {
			tx.Exec(`UPDATE tiles SET sort = ? WHERE id = ? AND owner_id = ?`, i*10, id, u.ID)
		}
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// ---------- admin: users ----------

type userInput struct {
	Username    string  `json:"username"`
	DisplayName string  `json:"display_name"`
	Email       string  `json:"email"`
	Password    string  `json:"password"`
	IsAdmin     bool    `json:"is_admin"`
	Disabled    bool    `json:"disabled"`
	Groups      []int64 `json:"groups"`
}

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)

func (a *App) handleUserList(w http.ResponseWriter, r *http.Request) {
	users, err := a.listUsers()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, users)
}

func (a *App) handleUserCreate(w http.ResponseWriter, r *http.Request) {
	var in userInput
	if !readJSON(w, r, &in) {
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if !usernameRe.MatchString(in.Username) {
		writeErr(w, 400, "Benutzername: nur Buchstaben, Zahlen und . _ @ -")
		return
	}
	if len(in.Password) < 8 {
		writeErr(w, 400, "Das Passwort muss mindestens 8 Zeichen haben.")
		return
	}
	hash, err := hashPassword(in.Password)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	tx, err := a.db.Begin()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO users (username, display_name, email, password_hash, is_admin, disabled) VALUES (?, ?, ?, ?, ?, ?)`,
		in.Username, strings.TrimSpace(in.DisplayName), strings.TrimSpace(in.Email), hash, in.IsAdmin, in.Disabled)
	if err != nil {
		writeErr(w, 400, "Benutzer existiert bereits.")
		return
	}
	id, _ := res.LastInsertId()
	if err := a.setUserGroups(tx, id, in.Groups); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	nu, _ := a.userByID(id)
	writeJSON(w, nu)
}

func (a *App) adminCount(exclude int64) int {
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM users WHERE is_admin = 1 AND disabled = 0 AND id != ?`, exclude).Scan(&n)
	return n
}

func (a *App) handleUserUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "Ungültige ID.")
		return
	}
	old, err := a.userByID(id)
	if err != nil {
		writeErr(w, 404, "Benutzer nicht gefunden.")
		return
	}
	var in userInput
	if !readJSON(w, r, &in) {
		return
	}
	if old.IsAdmin && (!in.IsAdmin || in.Disabled) && a.adminCount(id) == 0 {
		writeErr(w, 400, "Mindestens ein aktiver Administrator muss bleiben.")
		return
	}
	tx, err := a.db.Begin()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	_, err = tx.Exec(`UPDATE users SET display_name = ?, email = ?, is_admin = ?, disabled = ? WHERE id = ?`,
		strings.TrimSpace(in.DisplayName), strings.TrimSpace(in.Email), in.IsAdmin, in.Disabled, id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if in.Password != "" {
		if len(in.Password) < 8 {
			writeErr(w, 400, "Das Passwort muss mindestens 8 Zeichen haben.")
			return
		}
		hash, err := hashPassword(in.Password)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		tx.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, hash, id)
	}
	if err := a.setUserGroups(tx, id, in.Groups); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if in.Disabled {
		tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, id)
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	nu, _ := a.userByID(id)
	writeJSON(w, nu)
}

func (a *App) handleUserDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "Ungültige ID.")
		return
	}
	u, err := a.userByID(id)
	if err != nil {
		writeErr(w, 404, "Benutzer nicht gefunden.")
		return
	}
	if u.ID == currentUser(r).ID {
		writeErr(w, 400, "Du kannst dich nicht selbst löschen.")
		return
	}
	if u.IsAdmin && a.adminCount(id) == 0 {
		writeErr(w, 400, "Mindestens ein aktiver Administrator muss bleiben.")
		return
	}
	a.db.Exec(`DELETE FROM users WHERE id = ?`, id)
	writeJSON(w, map[string]any{"ok": true})
}

// ---------- admin: groups ----------

func (a *App) handleGroupCreate(w http.ResponseWriter, r *http.Request) {
	var g Group
	if !readJSON(w, r, &g) {
		return
	}
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" {
		writeErr(w, 400, "Bitte einen Gruppennamen angeben.")
		return
	}
	res, err := a.db.Exec(`INSERT INTO groups (name, description) VALUES (?, ?)`, g.Name, strings.TrimSpace(g.Description))
	if err != nil {
		writeErr(w, 400, "Gruppe existiert bereits.")
		return
	}
	g.ID, _ = res.LastInsertId()
	writeJSON(w, g)
}

func (a *App) handleGroupUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "Ungültige ID.")
		return
	}
	var g Group
	if !readJSON(w, r, &g) {
		return
	}
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" {
		writeErr(w, 400, "Bitte einen Gruppennamen angeben.")
		return
	}
	if _, err := a.db.Exec(`UPDATE groups SET name = ?, description = ? WHERE id = ?`, g.Name, strings.TrimSpace(g.Description), id); err != nil {
		writeErr(w, 400, "Name bereits vergeben.")
		return
	}
	g.ID = id
	writeJSON(w, g)
}

func (a *App) handleGroupDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "Ungültige ID.")
		return
	}
	a.db.Exec(`DELETE FROM groups WHERE id = ?`, id)
	writeJSON(w, map[string]any{"ok": true})
}

// handleAllTiles lists every shared tile for the admin view.
func (a *App) handleAllTiles(w http.ResponseWriter, r *http.Request) {
	tiles, err := a.queryTiles(`WHERE owner_id IS NULL`)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, tiles)
}

// ---------- favorites ----------

func (a *App) handleFavoriteAdd(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "Ungültige ID.")
		return
	}
	tiles, err := a.visibleTiles(u)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	found := false
	for _, t := range tiles {
		found = found || t.ID == id
	}
	if !found {
		writeErr(w, 404, "Kachel nicht gefunden.")
		return
	}
	_, err = a.db.Exec(`INSERT OR IGNORE INTO favorites (user_id, tile_id, sort)
		VALUES (?, ?, (SELECT COALESCE(MAX(sort), 0) + 10 FROM favorites WHERE user_id = ?))`, u.ID, id, u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (a *App) handleFavoriteRemove(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "Ungültige ID.")
		return
	}
	a.db.Exec(`DELETE FROM favorites WHERE user_id = ? AND tile_id = ?`, currentUser(r).ID, id)
	writeJSON(w, map[string]any{"ok": true})
}

// handleFavoriteOrder saves the order of the user's favorites (ids, first = top).
func (a *App) handleFavoriteOrder(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var ids []int64
	if !readJSON(w, r, &ids) {
		return
	}
	tx, err := a.db.Begin()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	for i, id := range ids {
		tx.Exec(`UPDATE favorites SET sort = ? WHERE user_id = ? AND tile_id = ?`, i*10, u.ID, id)
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
