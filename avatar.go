package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Profile pictures come from the "picture" claim of the SSO provider. They are
// copied into the database at login, so the browser never talks to the
// provider and temporary links (EGroupware sends a sharing link) keep working.

const avatarTimeout = 5 * time.Second

// Only bitmap formats: a profile picture has no need for SVG and its scripts.
var avatarTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}

func isGravatar(u *url.URL) bool {
	h := strings.ToLower(u.Hostname())
	return h == "gravatar.com" || strings.HasSuffix(h, ".gravatar.com")
}

// syncAvatar updates the user's picture from the claims. It never fails the
// login. If the provider has no picture, an old one is removed; if it just
// cannot be loaded right now, the old one stays.
func (a *App) syncAvatar(ctx context.Context, u *User, claims map[string]any) {
	remove := func(why string) {
		if _, err := a.db.Exec(`DELETE FROM avatars WHERE user_id = ?`, u.ID); err != nil {
			log.Printf("sso: picture of %q: %v", u.Username, err)
			return
		}
		log.Printf("sso: no picture for %q: %s", u.Username, why)
	}
	raw := claimString(claims, "picture")
	if raw == "" {
		remove(`claim "picture" is missing or empty`)
		return
	}
	link, err := url.Parse(raw)
	if err != nil {
		log.Printf("sso: picture of %q not loaded: invalid address", u.Username)
		return
	}
	if isGravatar(link) {
		// EGroupware sends a Gravatar link for everyone without a photo.
		if !a.cfg.OIDC.Gravatar {
			remove("the provider only sent a Gravatar link (OIDC_GRAVATAR is off)")
			return
		}
		q := link.Query()
		q.Set("d", "404") // no placeholder picture for unknown addresses
		link.RawQuery = q.Encode()
	}
	ctx, cancel := context.WithTimeout(ctx, avatarTimeout)
	defer cancel()
	data, _, err := download(ctx, link.String())
	var status httpStatusError
	if errors.As(err, &status) && (status == http.StatusNotFound || status == http.StatusGone) {
		remove(status.Error())
		return
	}
	if err != nil {
		// Leave out the address: a sharing link works for anyone who has it.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		log.Printf("sso: picture of %q not loaded from %s: %v", u.Username, link.Hostname(), err)
		return
	}
	ct := http.DetectContentType(data)
	if !avatarTypes[ct] {
		log.Printf("sso: picture of %q not used: %s sent %s", u.Username, link.Hostname(), ct)
		return
	}
	sum := sha256.Sum256(data)
	if _, err := a.db.Exec(`INSERT INTO avatars (user_id, type, hash, data) VALUES (?, ?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET type = excluded.type, hash = excluded.hash, data = excluded.data`,
		u.ID, ct, hex.EncodeToString(sum[:8]), data); err != nil {
		log.Printf("sso: picture of %q: %v", u.Username, err)
		return
	}
	log.Printf("sso: picture of %q loaded from %s", u.Username, link.Hostname())
}

// handleAvatar serves the logged-in user's own picture.
func (a *App) handleAvatar(w http.ResponseWriter, r *http.Request) {
	var ct string
	var data []byte
	if err := a.db.QueryRow(`SELECT type, data FROM avatars WHERE user_id = ?`, currentUser(r).ID).Scan(&ct, &data); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// The address contains the hash, so a new picture gets a new address.
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Write(data)
}
