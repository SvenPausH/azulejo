package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Logos are always stored locally under DATA/icons so tiles never depend on
// an outside CDN at display time.

const maxIconSize = 2 << 20

const dashboardIconsTree = "https://raw.githubusercontent.com/homarr-labs/dashboard-icons/main/tree.json"
const dashboardIconsBase = "https://raw.githubusercontent.com/homarr-labs/dashboard-icons/main/"

var iconExt = map[string]string{
	"image/png": ".png", "image/svg+xml": ".svg", "image/jpeg": ".jpg", "image/webp": ".webp",
	"image/gif": ".gif", "image/x-icon": ".ico", "image/vnd.microsoft.icon": ".ico",
}

func (a *App) iconDir() string { return filepath.Join(a.cfg.DataDir, "icons") }

func sniffImage(data []byte, declared string) (string, bool) {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(declared, ";")[0]))
	head := strings.ToLower(string(data[:min(len(data), 512)]))
	if strings.Contains(head, "<svg") {
		return ".svg", true
	}
	if ext, ok := iconExt[http.DetectContentType(data)]; ok {
		return ext, true
	}
	if len(data) > 4 && data[0] == 0 && data[1] == 0 && data[2] == 1 && data[3] == 0 {
		return ".ico", true
	}
	if ext, ok := iconExt[ct]; ok && ext != ".svg" {
		return ext, true
	}
	return "", false
}

func (a *App) storeIcon(data []byte, contentType string) (string, error) {
	ext, ok := sniffImage(data, contentType)
	if !ok {
		return "", errors.New("Die Datei ist kein unterstütztes Bild (PNG, SVG, JPG, WebP, GIF, ICO).")
	}
	name := randomToken(12) + ext
	if err := os.WriteFile(filepath.Join(a.iconDir(), name), data, 0o644); err != nil {
		return "", err
	}
	return "/icons/" + name, nil
}

func (a *App) handleIconUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxIconSize+1<<16)
	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "Datei fehlt oder ist größer als 2 MB.")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxIconSize+1))
	if err != nil || len(data) > maxIconSize {
		writeErr(w, 400, "Datei ist größer als 2 MB.")
		return
	}
	path, err := a.storeIcon(data, hdr.Header.Get("Content-Type"))
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, map[string]string{"icon": path})
}

var iconClient = &http.Client{
	Timeout: 10 * time.Second,
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		// Home-lab services often use self-signed certificates; we only
		// download a picture here, so accept them for favicon fetching.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	},
}

var strictClient = &http.Client{Timeout: 15 * time.Second}

func download(ctx context.Context, rawURL string) ([]byte, string, error) {
	return fetchWith(ctx, strictClient, rawURL)
}

func downloadLax(ctx context.Context, rawURL string) ([]byte, string, error) {
	return fetchWith(ctx, iconClient, rawURL)
}

type httpStatusError int

func (e httpStatusError) Error() string { return fmt.Sprintf("HTTP %d", int(e)) }

func fetchWith(ctx context.Context, client *http.Client, rawURL string) ([]byte, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, "", errors.New("nur http(s)-Adressen")
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	req.Header.Set("User-Agent", "Azulejo/1.0 (+self-hosted app portal)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, "", httpStatusError(resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxIconSize+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxIconSize {
		return nil, "", errors.New("zu groß")
	}
	return data, resp.Header.Get("Content-Type"), nil
}

var linkIconRe = regexp.MustCompile(`(?is)<link[^>]+>`)
var relRe = regexp.MustCompile(`(?i)rel\s*=\s*["']?([^"'>]+)`)
var hrefRe = regexp.MustCompile(`(?i)href\s*=\s*["']?([^"'\s>]+)`)

// findFavicon looks for the best icon link on a web page.
func findFavicon(ctx context.Context, page string) ([]byte, string, error) {
	base, err := url.Parse(page)
	if err != nil {
		return nil, "", err
	}
	var candidates []string
	if html, _, err := downloadLax(ctx, page); err == nil {
		best := map[string]string{}
		for _, tag := range linkIconRe.FindAllString(string(html), -1) {
			rel := relRe.FindStringSubmatch(tag)
			href := hrefRe.FindStringSubmatch(tag)
			if rel == nil || href == nil {
				continue
			}
			r := strings.ToLower(rel[1])
			if strings.Contains(r, "icon") {
				best[r] = href[1]
			}
		}
		for _, k := range []string{"apple-touch-icon", "apple-touch-icon-precomposed", "icon", "shortcut icon"} {
			if h, ok := best[k]; ok {
				candidates = append(candidates, h)
			}
		}
		for _, h := range best {
			candidates = append(candidates, h)
		}
	}
	candidates = append(candidates, "/favicon.ico")
	for _, c := range candidates {
		ref, err := url.Parse(c)
		if err != nil {
			continue
		}
		data, ct, err := downloadLax(ctx, base.ResolveReference(ref).String())
		if err == nil {
			if _, ok := sniffImage(data, ct); ok {
				return data, ct, nil
			}
		}
	}
	return nil, "", errors.New("kein Icon gefunden")
}

func (a *App) handleIconFetch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"` // dashboard-icons file, e.g. "svg/nextcloud.svg"
		URL  string `json:"url"`  // direct image URL
		Site string `json:"site"` // web page to take the favicon from
	}
	if !readJSON(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	var data []byte
	var ct string
	var err error
	switch {
	case req.Name != "":
		if strings.Contains(req.Name, "..") || !regexp.MustCompile(`^(svg|png|webp)/[a-z0-9._-]+$`).MatchString(req.Name) {
			writeErr(w, 400, "Ungültiger Icon-Name.")
			return
		}
		data, ct, err = download(ctx, dashboardIconsBase+req.Name)
	case req.URL != "":
		data, ct, err = downloadLax(ctx, req.URL)
	case req.Site != "":
		data, ct, err = findFavicon(ctx, req.Site)
	default:
		writeErr(w, 400, "Nichts angegeben.")
		return
	}
	if err != nil {
		writeErr(w, 502, "Icon konnte nicht geladen werden: "+err.Error())
		return
	}
	path, err := a.storeIcon(data, ct)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, map[string]string{"icon": path})
}

// iconIndex caches the dashboard-icons file list.
type iconIndex struct {
	mu      sync.Mutex
	fetched time.Time
	names   map[string][]string // base name -> available files
}

func (ix *iconIndex) load(ctx context.Context) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.names != nil && time.Since(ix.fetched) < 24*time.Hour {
		return nil
	}
	data, _, err := download(ctx, dashboardIconsTree)
	if err != nil && ix.names == nil {
		return err
	}
	if err != nil {
		log.Printf("icons: refresh failed, keeping old list: %v", err)
		return nil
	}
	var tree map[string][]string
	if err := json.Unmarshal(data, &tree); err != nil {
		return err
	}
	names := map[string][]string{}
	for _, dir := range []string{"svg", "png", "webp"} {
		for _, f := range tree[dir] {
			base := strings.TrimSuffix(f, filepath.Ext(f))
			names[base] = append(names[base], dir+"/"+f)
		}
	}
	ix.names, ix.fetched = names, time.Now()
	return nil
}

func (a *App) handleIconSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if len(q) < 2 {
		writeJSON(w, []any{})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := a.icons.load(ctx); err != nil {
		writeErr(w, 502, "Icon-Sammlung nicht erreichbar: "+err.Error())
		return
	}
	a.icons.mu.Lock()
	var hits []string
	for name := range a.icons.names {
		if strings.Contains(name, q) {
			hits = append(hits, name)
		}
	}
	a.icons.mu.Unlock()
	sort.Slice(hits, func(i, j int) bool {
		pi, pj := strings.HasPrefix(hits[i], q), strings.HasPrefix(hits[j], q)
		if pi != pj {
			return pi
		}
		if len(hits[i]) != len(hits[j]) {
			return len(hits[i]) < len(hits[j])
		}
		return hits[i] < hits[j]
	})
	if len(hits) > 40 {
		hits = hits[:40]
	}
	type hit struct {
		Name    string `json:"name"`
		File    string `json:"file"`
		Preview string `json:"preview"`
	}
	out := []hit{}
	a.icons.mu.Lock()
	for _, h := range hits {
		files := a.icons.names[h]
		file := files[0]
		for _, f := range files {
			if strings.HasPrefix(f, "svg/") {
				file = f
			}
		}
		png := file
		for _, f := range files {
			if strings.HasPrefix(f, "png/") {
				png = f
			}
		}
		out = append(out, hit{Name: h, File: file, Preview: "/api/icons/preview/" + png})
	}
	a.icons.mu.Unlock()
	writeJSON(w, out)
}

// handleIconPreview proxies a dashboard-icons file so the browser does not
// need to talk to GitHub directly.
func (a *App) handleIconPreview(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/api/icons/preview/")
	if !regexp.MustCompile(`^(svg|png|webp)/[a-z0-9._-]+$`).MatchString(name) || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	data, ct, err := download(r.Context(), dashboardIconsBase+name)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	ext, ok := sniffImage(data, ct)
	if !ok {
		http.Error(w, "not an image", 502)
		return
	}
	setIconHeaders(w, ext)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(data)
}

func setIconHeaders(w http.ResponseWriter, ext string) {
	types := map[string]string{".png": "image/png", ".svg": "image/svg+xml", ".jpg": "image/jpeg",
		".webp": "image/webp", ".gif": "image/gif", ".ico": "image/x-icon"}
	w.Header().Set("Content-Type", types[ext])
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Uploaded SVGs must never run scripts.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
}

func (a *App) handleIconFile(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(r.URL.Path)
	if !regexp.MustCompile(`^[A-Za-z0-9_-]+\.(png|svg|jpg|webp|gif|ico)$`).MatchString(name) {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(filepath.Join(a.iconDir(), name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	setIconHeaders(w, filepath.Ext(name))
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Write(data)
}
