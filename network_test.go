package main

import (
	"net/http/httptest"
	"testing"
)

func testApp() *App {
	return &App{cfg: &Config{
		TrustedProxies:   parsePrefixes("t", []string{"172.17.0.0/16"}),
		InternalNetworks: parsePrefixes("i", []string{"192.168.178.0/24", "127.0.0.1"}),
	}}
}

func TestDetectNetwork(t *testing.T) {
	a := testApp()
	cases := []struct {
		name, remote, xff string
		internal          bool
		ip                string
	}{
		{"direct LAN", "192.168.178.20:5555", "", true, "192.168.178.20"},
		{"direct WAN", "8.8.8.8:5555", "", false, "8.8.8.8"},
		{"spoofed XFF from untrusted peer", "8.8.8.8:5555", "192.168.178.20", false, "8.8.8.8"},
		{"proxy forwards WAN client", "172.17.0.1:80", "8.8.8.8", false, "8.8.8.8"},
		{"proxy forwards LAN client", "172.17.0.1:80", "192.168.178.20", true, "192.168.178.20"},
		{"client spoofs left-most XFF via proxy", "172.17.0.1:80", "192.168.178.20, 8.8.8.8", false, "8.8.8.8"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		n := a.detectNetwork(r)
		if n.Internal != c.internal || n.ClientIP != c.ip {
			t.Errorf("%s: got internal=%v ip=%s, want %v %s", c.name, n.Internal, n.ClientIP, c.internal, c.ip)
		}
	}
}

func TestHostOverride(t *testing.T) {
	a := testApp()
	a.cfg.ExternalHosts = []string{"portal.example.org"}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "192.168.178.20:1"
	r.Host = "portal.example.org"
	if a.detectNetwork(r).Internal {
		t.Error("external host should win")
	}
}

func TestCleanURL(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.5:8080":      "http://192.168.1.5:8080",
		"https://a.example.org": "https://a.example.org",
		"":                      "",
	} {
		got, err := cleanURL(in)
		if err != nil || got != want {
			t.Errorf("cleanURL(%q) = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"javascript:alert(1)", "ftp://x", "data:text/html,hi"} {
		if _, err := cleanURL(bad); err == nil {
			t.Errorf("cleanURL(%q) should fail", bad)
		}
	}
}
