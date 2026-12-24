package main

import (
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime settings. Everything comes from environment
// variables so the container can be configured from docker-compose.
type Config struct {
	Listen      string
	DataDir     string
	BackupDir   string
	BaseURL     string // public base URL, used for the OIDC redirect
	Title       string
	SessionTTL  time.Duration
	CookieName  string
	AdminUser   string
	AdminPass   string
	AllowSignup bool

	TrustedProxies   []netip.Prefix
	InternalNetworks []netip.Prefix
	InternalHosts    []string
	ExternalHosts    []string

	OIDC OIDCConfig
}

type OIDCConfig struct {
	Enabled       bool
	Name          string // button label
	Issuer        string // discovery mode
	AuthURL       string // manual mode
	TokenURL      string
	UserInfoURL   string
	ClientID      string
	ClientSecret  string
	RedirectURL   string
	Scopes        []string
	UsernameClaim string
	GroupsClaim   string
	AdminGroup    string
	AutoCreate    bool
	LinkEmail     bool // link existing accounts by email on first SSO login
	LinkUsername  bool // same, by user name
	Gravatar      bool // load profile pictures from gravatar.com
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func envBool(key string, def bool) bool {
	v := env(key, "")
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		log.Printf("config: %s=%q is not a boolean, using %v", key, v, def)
		return def
	}
	return b
}

func envList(key, def string) []string {
	var out []string
	for _, p := range strings.Split(env(key, def), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parsePrefixes(key string, items []string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range items {
		if !strings.Contains(s, "/") {
			if a, err := netip.ParseAddr(s); err == nil {
				out = append(out, netip.PrefixFrom(a, a.BitLen()))
				continue
			}
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			log.Fatalf("config: %s: invalid network %q: %v", key, s, err)
		}
		out = append(out, p.Masked())
	}
	return out
}

const privateNets = "127.0.0.0/8,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,169.254.0.0/16,::1/128,fc00::/7,fe80::/10"

func loadConfig() *Config {
	c := &Config{
		Listen:      env("AZULEJO_LISTEN", ":8080"),
		DataDir:     env("AZULEJO_DATA", "/data"),
		BaseURL:     strings.TrimRight(env("AZULEJO_BASE_URL", ""), "/"),
		Title:       env("AZULEJO_TITLE", "Azulejo"),
		CookieName:  "azulejo_session",
		AdminUser:   env("AZULEJO_ADMIN_USER", "admin"),
		AdminPass:   env("AZULEJO_ADMIN_PASSWORD", ""),
		AllowSignup: false,
	}
	c.BackupDir = env("AZULEJO_BACKUP_DIR", filepath.Join(c.DataDir, "backups"))
	days, err := strconv.Atoi(env("AZULEJO_SESSION_DAYS", "30"))
	if err != nil || days < 1 {
		days = 30
	}
	c.SessionTTL = time.Duration(days) * 24 * time.Hour

	// Requests whose TCP peer is in this list may set X-Forwarded-For.
	// Default: private networks, which covers Nginx Proxy Manager on the
	// same host or LAN. Set it to the proxy IP to be strict.
	c.TrustedProxies = parsePrefixes("AZULEJO_TRUSTED_PROXIES", envList("AZULEJO_TRUSTED_PROXIES", privateNets))
	c.InternalNetworks = parsePrefixes("AZULEJO_INTERNAL_NETWORKS", envList("AZULEJO_INTERNAL_NETWORKS", privateNets))
	for _, h := range envList("AZULEJO_INTERNAL_HOSTS", "") {
		c.InternalHosts = append(c.InternalHosts, strings.ToLower(h))
	}
	for _, h := range envList("AZULEJO_EXTERNAL_HOSTS", "") {
		c.ExternalHosts = append(c.ExternalHosts, strings.ToLower(h))
	}

	o := &c.OIDC
	o.Name = env("OIDC_NAME", "EGroupware")
	o.Issuer = strings.TrimRight(env("OIDC_ISSUER", ""), "/")
	o.AuthURL = env("OIDC_AUTH_URL", "")
	o.TokenURL = env("OIDC_TOKEN_URL", "")
	o.UserInfoURL = env("OIDC_USERINFO_URL", "")
	if egw := strings.TrimRight(env("OIDC_EGROUPWARE_URL", ""), "/"); egw != "" {
		// EGroupware does not publish a discovery document, so fill in its
		// fixed endpoints. OIDC_EGROUPWARE_URL is e.g. https://egw.example.org/egroupware
		base := egw + "/openid/endpoint.php"
		if o.AuthURL == "" {
			o.AuthURL = base + "/authorize"
		}
		if o.TokenURL == "" {
			o.TokenURL = base + "/access_token"
		}
		if o.UserInfoURL == "" {
			o.UserInfoURL = base + "/userinfo"
		}
	}
	o.ClientID = env("OIDC_CLIENT_ID", "")
	o.ClientSecret = env("OIDC_CLIENT_SECRET", "")
	o.RedirectURL = env("OIDC_REDIRECT_URL", "")
	if o.RedirectURL == "" && c.BaseURL != "" {
		o.RedirectURL = c.BaseURL + "/auth/oidc/callback"
	}
	o.Scopes = envList("OIDC_SCOPES", "openid,profile,email")
	o.UsernameClaim = env("OIDC_USERNAME_CLAIM", "preferred_username")
	o.GroupsClaim = env("OIDC_GROUPS_CLAIM", "groups")
	o.AdminGroup = env("OIDC_ADMIN_GROUP", "")
	o.AutoCreate = envBool("OIDC_AUTO_CREATE", true)
	o.LinkEmail = envBool("OIDC_LINK_EMAIL", true)
	o.LinkUsername = envBool("OIDC_LINK_USERNAME", true)
	o.Gravatar = envBool("OIDC_GRAVATAR", false)
	hasEndpoints := o.Issuer != "" || (o.AuthURL != "" && o.TokenURL != "" && o.UserInfoURL != "")
	o.Enabled = o.ClientID != "" && hasEndpoints
	if o.ClientID != "" && !hasEndpoints {
		log.Printf("config: OIDC_CLIENT_ID set but no issuer or endpoints, SSO disabled")
	}
	if o.Enabled && o.RedirectURL == "" {
		log.Printf("config: SSO needs AZULEJO_BASE_URL or OIDC_REDIRECT_URL, SSO disabled")
		o.Enabled = false
	}
	return c
}
