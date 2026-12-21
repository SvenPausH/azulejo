package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

type ctxKey int

const userKey ctxKey = 1

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func hashPassword(p string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(p), bcrypt.DefaultCost)
	return string(b), err
}

// seedAdmin creates the first administrator when the database has no users.
func (a *App) seedAdmin() error {
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	pass := a.cfg.AdminPass
	generated := pass == ""
	if generated {
		pass = randomToken(12)
	}
	hash, err := hashPassword(pass)
	if err != nil {
		return err
	}
	_, err = a.db.Exec(`INSERT INTO users (username, display_name, password_hash, is_admin, source) VALUES (?, ?, ?, 1, 'local')`,
		a.cfg.AdminUser, "Administrator", hash)
	if err != nil {
		return err
	}
	if generated {
		log.Printf("==============================================================")
		log.Printf(" Initial admin created: user %q  password %q", a.cfg.AdminUser, pass)
		log.Printf(" Change it after the first login.")
		log.Printf("==============================================================")
	} else {
		log.Printf("initial admin %q created from AZULEJO_ADMIN_PASSWORD", a.cfg.AdminUser)
	}
	return nil
}

// resetAdmin restores access for the initial admin: sets a new password,
// makes the account a local admin again and unlocks it. The account is
// created if it no longer exists. Returns the password that was set.
func (a *App) resetAdmin(password string) (string, error) {
	if password == "" {
		password = randomToken(12)
	}
	if len(password) < 8 {
		return "", errors.New("password must have at least 8 characters")
	}
	hash, err := hashPassword(password)
	if err != nil {
		return "", err
	}
	tx, err := a.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE users SET password_hash = ?, is_admin = 1, disabled = 0 WHERE username = ?`, hash, a.cfg.AdminUser)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := tx.Exec(`INSERT INTO users (username, display_name, password_hash, is_admin, source) VALUES (?, 'Administrator', ?, 1, 'local')`,
			a.cfg.AdminUser, hash); err != nil {
			return "", err
		}
	}
	// Log out all sessions of this account.
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = (SELECT id FROM users WHERE username = ?)`, a.cfg.AdminUser); err != nil {
		return "", err
	}
	return password, tx.Commit()
}

func (a *App) createSession(w http.ResponseWriter, r *http.Request, userID int64) error {
	tok := randomToken(32)
	exp := time.Now().Add(a.cfg.SessionTTL)
	if _, err := a.db.Exec(`INSERT INTO sessions (token_hash, user_id, expires_at) VALUES (?, ?, ?)`,
		hashToken(tok), userID, exp.Unix()); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: a.cfg.CookieName, Value: tok, Path: "/", Expires: exp,
		HttpOnly: true, Secure: a.isHTTPS(r), SameSite: http.SameSiteLaxMode,
	})
	return nil
}

func (a *App) destroySession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(a.cfg.CookieName); err == nil {
		a.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: a.cfg.CookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: a.isHTTPS(r), SameSite: http.SameSiteLaxMode})
}

func (a *App) sessionUser(r *http.Request) *User {
	c, err := r.Cookie(a.cfg.CookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	var uid int64
	err = a.db.QueryRow(`SELECT user_id FROM sessions WHERE token_hash = ? AND expires_at > ?`,
		hashToken(c.Value), time.Now().Unix()).Scan(&uid)
	if err != nil {
		return nil
	}
	u, err := a.userByID(uid)
	if err != nil || u.Disabled {
		return nil
	}
	return u
}

func (a *App) cleanupSessions() {
	for {
		a.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, time.Now().Unix())
		time.Sleep(time.Hour)
	}
}

// withUser attaches the logged-in user (if any) to the request context.
func (a *App) withUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := a.sessionUser(r); u != nil {
			r = r.WithContext(context.WithValue(r.Context(), userKey, u))
		}
		next.ServeHTTP(w, r)
	})
}

func currentUser(r *http.Request) *User {
	u, _ := r.Context().Value(userKey).(*User)
	return u
}

// loginLimiter slows down password guessing per client IP.
type loginLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func (l *loginLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hits == nil {
		l.hits = map[string][]time.Time{}
	}
	cut := time.Now().Add(-10 * time.Minute)
	var keep []time.Time
	for _, t := range l.hits[key] {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	l.hits[key] = keep
	return len(keep) < 10
}

func (l *loginLimiter) fail(key string) {
	l.mu.Lock()
	l.hits[key] = append(l.hits[key], time.Now())
	l.mu.Unlock()
}

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	key := a.clientIP(r).String()
	if !a.limiter.allow(key) {
		writeErr(w, http.StatusTooManyRequests, "Zu viele Fehlversuche, bitte später erneut versuchen.")
		return
	}
	u, hash, err := a.userByName(req.Username)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 500, err.Error())
		return
	}
	if u == nil || hash == "" || u.Disabled || bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		a.limiter.fail(key)
		writeErr(w, http.StatusUnauthorized, "Benutzername oder Passwort falsch.")
		return
	}
	if err := a.createSession(w, r, u.ID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	a.destroySession(w, r)
	writeJSON(w, map[string]any{"ok": true})
}

func (a *App) handlePassword(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if len(req.New) < 8 {
		writeErr(w, 400, "Das neue Passwort muss mindestens 8 Zeichen haben.")
		return
	}
	_, hash, err := a.userByName(u.Username)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if hash != "" && bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Current)) != nil {
		writeErr(w, 400, "Das aktuelle Passwort stimmt nicht.")
		return
	}
	nh, err := hashPassword(req.New)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.db.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, nh, u.ID)
	writeJSON(w, map[string]any{"ok": true})
}
