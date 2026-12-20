package main

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

func inPrefixes(a netip.Addr, list []netip.Prefix) bool {
	a = a.Unmap()
	for _, p := range list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func parseIP(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	s = strings.Trim(s, "[]")
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

// fromTrustedProxy reports whether the TCP peer is a proxy we trust.
func (a *App) fromTrustedProxy(r *http.Request) bool {
	peer, ok := parseIP(r.RemoteAddr)
	return ok && inPrefixes(peer, a.cfg.TrustedProxies)
}

// clientIP returns the real client address. X-Forwarded-For is walked from
// right to left and trusted only while the hops are trusted proxies, so a
// client cannot spoof an internal address by sending the header itself.
func (a *App) clientIP(r *http.Request) netip.Addr {
	peer, ok := parseIP(r.RemoteAddr)
	if !ok {
		return netip.Addr{}
	}
	if !inPrefixes(peer, a.cfg.TrustedProxies) {
		return peer
	}
	var hops []string
	for _, h := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(h, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		ip, ok := parseIP(hops[i])
		if !ok {
			break
		}
		peer = ip
		if !inPrefixes(ip, a.cfg.TrustedProxies) {
			return ip
		}
	}
	if len(hops) == 0 {
		if ip, ok := parseIP(r.Header.Get("X-Real-IP")); ok {
			return ip
		}
	}
	return peer
}

// requestHost returns the host the browser used (without port).
func (a *App) requestHost(r *http.Request) string {
	host := r.Host
	if a.fromTrustedProxy(r) {
		if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
			host = strings.TrimSpace(strings.Split(fh, ",")[0])
		}
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(host)
}

func (a *App) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return a.fromTrustedProxy(r) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func hostMatches(host string, patterns []string) bool {
	for _, p := range patterns {
		if p == host || (strings.HasPrefix(p, "*.") && strings.HasSuffix(host, p[1:])) {
			return true
		}
	}
	return false
}

type NetInfo struct {
	Internal bool   `json:"internal"`
	ClientIP string `json:"client_ip"`
	Host     string `json:"host"`
	Reason   string `json:"reason"`
}

// detectNetwork decides whether the request comes from the home network.
// Explicit host lists win, then the client IP is checked.
func (a *App) detectNetwork(r *http.Request) NetInfo {
	ip := a.clientIP(r)
	host := a.requestHost(r)
	n := NetInfo{Host: host}
	if ip.IsValid() {
		n.ClientIP = ip.String()
	}
	switch {
	case hostMatches(host, a.cfg.ExternalHosts):
		n.Internal, n.Reason = false, "host"
	case hostMatches(host, a.cfg.InternalHosts):
		n.Internal, n.Reason = true, "host"
	case ip.IsValid() && inPrefixes(ip, a.cfg.InternalNetworks):
		n.Internal, n.Reason = true, "ip"
	default:
		n.Internal, n.Reason = false, "ip"
	}
	return n
}
