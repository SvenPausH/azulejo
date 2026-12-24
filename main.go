package main

import (
	"context"
	"database/sql"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// version is set at build time with -ldflags "-X main.version=..."
var version = "dev"

//go:embed web
var webFS embed.FS

type App struct {
	cfg     *Config
	db      *sql.DB
	sso     *SSO
	icons   *iconIndex
	limiter *loginLimiter
	backup  *backupService
}

func main() {
	healthcheck := flag.Bool("healthcheck", false, "check if the server answers and exit")
	resetAdminFlag := flag.Bool("reset-admin", false, "reset the initial admin's password and exit")
	backupFlag := flag.Bool("backup", false, "write a backup to the backup directory and exit")
	listFlag := flag.Bool("list-backups", false, "list the local backups and exit")
	restoreFlag := flag.String("restore", "", "restore a backup (name from -list-backups, or a path) and exit; AZULEJO_BACKUP_PASSPHRASE for an encrypted one")
	versionFlag := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *versionFlag {
		fmt.Println(version)
		return
	}
	cfg := loadConfig()
	if *healthcheck {
		os.Exit(runHealthcheck(cfg))
	}
	if *resetAdminFlag {
		db, err := openDB(cfg.DataDir)
		if err != nil {
			log.Fatalf("database: %v", err)
		}
		pass, err := (&App{cfg: cfg, db: db}).resetAdmin(os.Getenv("AZULEJO_RESET_PASSWORD"))
		db.Close()
		if err != nil {
			log.Fatalf("reset admin: %v", err)
		}
		fmt.Printf("Admin %q reset. New password: %s\n", cfg.AdminUser, pass)
		return
	}

	if *backupFlag || *listFlag || *restoreFlag != "" {
		db, err := openDB(cfg.DataDir)
		if err != nil {
			log.Fatalf("database: %v", err)
		}
		a := &App{cfg: cfg, db: db}
		switch {
		case *restoreFlag != "":
			err = a.cliRestore(*restoreFlag, os.Getenv("AZULEJO_BACKUP_PASSPHRASE"))
		case *listFlag:
			err = a.cliListBackups()
		default:
			_, err = a.createBackup(kindManual, loadBackupStore(cfg.DataDir).passphrase())
		}
		db.Close()
		if err != nil {
			log.Fatalf("backup: %v", err)
		}
		return
	}

	log.Printf("Azulejo %s starting", version)
	if err := os.MkdirAll(cfg.DataDir+"/icons", 0o755); err != nil {
		log.Fatalf("data dir: %v", err)
	}
	db, err := openDB(cfg.DataDir)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	a := &App{cfg: cfg, db: db, sso: &SSO{cfg: &cfg.OIDC}, icons: &iconIndex{}, limiter: &loginLimiter{}}
	if err := a.seedAdmin(); err != nil {
		log.Fatalf("seed admin: %v", err)
	}
	if envBool("AZULEJO_RESET_ADMIN", false) {
		pass, err := a.resetAdmin(cfg.AdminPass)
		if err != nil {
			log.Fatalf("reset admin: %v", err)
		}
		log.Printf("==============================================================")
		if cfg.AdminPass == "" {
			log.Printf(" AZULEJO_RESET_ADMIN: admin %q reset, password %q", cfg.AdminUser, pass)
		} else {
			log.Printf(" AZULEJO_RESET_ADMIN: admin %q reset to AZULEJO_ADMIN_PASSWORD", cfg.AdminUser)
		}
		log.Printf(" Remove AZULEJO_RESET_ADMIN now, otherwise every restart resets it again.")
		log.Printf("==============================================================")
	}
	go a.cleanupSessions()
	a.backup = newBackupService(a)
	go a.backup.schedule()
	if cfg.OIDC.Enabled {
		log.Printf("SSO enabled (%s), redirect URL %s", cfg.OIDC.Name, cfg.OIDC.RedirectURL)
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           a.routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Printf("listening on %s", cfg.Listen)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
	db.Close()
}

func runHealthcheck(cfg *Config) int {
	addr := cfg.Listen
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + addr + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		fmt.Fprintln(os.Stderr, "unhealthy", err)
		return 1
	}
	return 0
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })

	mux.HandleFunc("GET /api/state", a.handleState)
	mux.HandleFunc("POST /api/login", a.handleLogin)
	mux.HandleFunc("POST /api/logout", a.handleLogout)
	mux.HandleFunc("POST /api/password", requireUser(a.handlePassword))
	mux.HandleFunc("GET /api/avatar/{hash}", requireUser(a.handleAvatar))

	mux.HandleFunc("POST /api/tiles", requireUser(a.handleTileCreate))
	mux.HandleFunc("PUT /api/tiles/{id}", requireUser(a.handleTileUpdate))
	mux.HandleFunc("DELETE /api/tiles/{id}", requireUser(a.handleTileDelete))
	mux.HandleFunc("POST /api/tiles/order", requireUser(a.handleTileOrder))

	mux.HandleFunc("PUT /api/favorites", requireUser(a.handleFavoriteOrder))
	mux.HandleFunc("POST /api/favorites/{id}", requireUser(a.handleFavoriteAdd))
	mux.HandleFunc("DELETE /api/favorites/{id}", requireUser(a.handleFavoriteRemove))

	mux.HandleFunc("POST /api/icons/upload", requireUser(a.handleIconUpload))
	mux.HandleFunc("POST /api/icons/fetch", requireUser(a.handleIconFetch))
	mux.HandleFunc("GET /api/icons/search", requireUser(a.handleIconSearch))
	mux.HandleFunc("GET /api/icons/preview/", requireUser(a.handleIconPreview))
	mux.HandleFunc("GET /icons/", a.handleIconFile)

	mux.HandleFunc("GET /api/admin/tiles", requireAdmin(a.handleAllTiles))
	mux.HandleFunc("GET /api/admin/users", requireAdmin(a.handleUserList))
	mux.HandleFunc("POST /api/admin/users", requireAdmin(a.handleUserCreate))
	mux.HandleFunc("PUT /api/admin/users/{id}", requireAdmin(a.handleUserUpdate))
	mux.HandleFunc("DELETE /api/admin/users/{id}", requireAdmin(a.handleUserDelete))
	mux.HandleFunc("POST /api/admin/groups", requireAdmin(a.handleGroupCreate))
	mux.HandleFunc("PUT /api/admin/groups/{id}", requireAdmin(a.handleGroupUpdate))
	mux.HandleFunc("DELETE /api/admin/groups/{id}", requireAdmin(a.handleGroupDelete))

	if b := a.backup; b != nil {
		mux.HandleFunc("GET /api/admin/backups", requireAdmin(b.handleList))
		mux.HandleFunc("POST /api/admin/backups", requireAdmin(b.handleCreate))
		mux.HandleFunc("PUT /api/admin/backups/settings", requireAdmin(b.handleSettings))
		mux.HandleFunc("PUT /api/admin/backups/server", requireAdmin(b.handleServer))
		mux.HandleFunc("POST /api/admin/backups/server/test", requireAdmin(b.handleServerTest))
		mux.HandleFunc("PUT /api/admin/backups/mail", requireAdmin(b.handleMail))
		mux.HandleFunc("POST /api/admin/backups/mail/test", requireAdmin(b.handleMailTest))
		mux.HandleFunc("GET /api/admin/backups/server/files", requireAdmin(b.handleServerFiles))
		mux.HandleFunc("GET /api/admin/backups/files/{name}", requireAdmin(b.handleDownload))
		mux.HandleFunc("DELETE /api/admin/backups/files/{name}", requireAdmin(b.handleDelete))
		mux.HandleFunc("POST /api/admin/backups/files/{name}/upload", requireAdmin(b.handleUpload))
		mux.HandleFunc("POST /api/admin/backups/open", requireAdmin(b.handleOpen))
		mux.HandleFunc("POST /api/admin/backups/import", requireAdmin(b.handleImport))
		mux.HandleFunc("POST /api/admin/backups/restore", requireAdmin(b.handleRestore))
	}

	if a.cfg.OIDC.Enabled {
		mux.HandleFunc("GET /auth/oidc/start", a.handleOIDCStart)
		mux.HandleFunc("GET /auth/oidc/callback", a.handleOIDCCallback)
	}

	static, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(static))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
	return a.withUser(csrfGuard(mux))
}

// csrfGuard requires a custom header on state-changing API calls. Browsers
// cannot send it cross-site without a CORS preflight, which we never allow.
func csrfGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Header.Get("X-Azulejo") != "1" {
				writeErr(w, http.StatusForbidden, "CSRF check failed")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
