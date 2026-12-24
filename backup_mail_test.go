package main

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
	"time"
)

// startSMTP is a small mail server. With a certificate it offers STARTTLS and
// then the given login method for anna / geheim.
func startSMTP(t *testing.T, cert *tls.Certificate, method string) (MailConfig, <-chan string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got := make(chan string, 10)
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	serve := func(conn net.Conn) {
		defer func() { conn.Close() }()
		r := bufio.NewReader(conn)
		say := func(s string) { io.WriteString(conn, s+"\r\n") }
		read := func() string { s, _ := r.ReadString('\n'); return strings.TrimSpace(s) }
		login := func(ok bool) {
			if ok {
				say("235 ok")
			} else {
				say("535 wrong password")
			}
		}
		secure := false
		say("220 test")
		for {
			line := read()
			switch cmd, _, _ := strings.Cut(line, " "); strings.ToUpper(cmd) {
			case "":
				return
			case "EHLO":
				say("250-test")
				if cert != nil && !secure {
					say("250-STARTTLS")
				}
				if secure {
					say("250-AUTH " + method)
				}
				say("250 8BITMIME")
			case "STARTTLS":
				if cert == nil {
					say("502 not supported")
					continue
				}
				say("220 go")
				conn = tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{*cert}})
				r, secure = bufio.NewReader(conn), true
			case "AUTH":
				if method == "LOGIN" {
					say("334 " + b64("Username:"))
					user := read()
					say("334 " + b64("Password:"))
					login(user == b64("anna") && read() == b64("geheim"))
				} else {
					login(line == "AUTH PLAIN "+b64("\x00anna\x00geheim"))
				}
			case "DATA":
				say("354 go")
				var msg strings.Builder
				for {
					s, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if s == ".\r\n" {
						break
					}
					msg.WriteString(s)
				}
				got <- msg.String()
				say("250 ok")
			default:
				say("250 ok")
			}
		}
	}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	return MailConfig{Enabled: true, Host: "127.0.0.1", Port: port, Security: "none",
		From: "Azulejo <azulejo@example.org>", To: "a@example.org, b@example.org"}, got
}

// readMail returns subject and text of the next message, "" if there is none.
func readMail(t *testing.T, got <-chan string) (string, string) {
	t.Helper()
	select {
	case raw := <-got:
		m, err := mail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		subject, _ := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
		body, _ := io.ReadAll(quotedprintable.NewReader(m.Body))
		return subject, string(body)
	default:
		return "", ""
	}
}

func TestMailNotify(t *testing.T) {
	a := newBackupApp(t)
	c := newClient(t, a)
	cfg, got := startSMTP(t, nil, "")
	c.call("PUT", "/api/admin/backups/mail", cfg, 200)
	c.call("POST", "/api/admin/backups/mail/test", nil, 200)
	if s, _ := readMail(t, got); s != "Azulejo: Test" {
		t.Errorf("test mail: %q", s)
	}

	now := time.Now()
	step := func(name string, after time.Duration, problem, wantSubject string) {
		t.Helper()
		a.backup.update(func(s *backupStore) { s.State.Error = problem })
		a.backup.notify(now.Add(after))
		subject, body := readMail(t, got)
		if subject != wantSubject {
			t.Errorf("%s: got %q, want %q", name, subject, wantSubject)
		}
		if problem != "" && subject != "" && !strings.Contains(body, problem) {
			t.Errorf("%s: reason is missing in %q", name, body)
		}
	}
	const bad, good = "Azulejo: Sicherung fehlgeschlagen", "Azulejo: Sicherung wieder in Ordnung"
	step("all fine", 0, "", "")
	step("first failure", 0, "Kein Platz für ä", bad)
	step("no repetition", 2*time.Hour, "Kein Platz", "")
	step("reminder", 25*time.Hour, "Kein Platz", bad)
	step("recovered", 26*time.Hour, "", good)
	step("only once", 27*time.Hour, "", "")

	// An unreachable mail server is shown in the administration and retried.
	broken := cfg
	broken.Port = 1
	a.backup.update(func(s *backupStore) { s.Mail = broken })
	step("server down", 30*time.Hour, "Kein Platz", "")
	a.backup.update(func(s *backupStore) { s.State.Error = "" })
	if !a.backup.failed() {
		t.Error("failed email is not reported")
	}
	a.backup.update(func(s *backupStore) { s.Mail = cfg })
	step("not right away", 30*time.Hour+time.Minute, "Kein Platz", "")
	step("retry", 31*time.Hour, "Kein Platz", bad)
}

func TestMailLogin(t *testing.T) {
	web := httptest.NewUnstartedServer(nil)
	web.StartTLS()
	defer web.Close()
	cert := web.TLS.Certificates[0]
	old := mailTLS
	defer func() { mailTLS = old }()

	cfg, got := startSMTP(t, &cert, "PLAIN")
	cfg.Security, cfg.User, cfg.Password = "starttls", "anna", "geheim"
	if err := cfg.send("x", "y"); err == nil {
		t.Error("unknown certificate accepted")
	}
	pool := x509.NewCertPool()
	pool.AddCert(web.Certificate())
	mailTLS = &tls.Config{RootCAs: pool}
	for _, method := range []string{"PLAIN", "LOGIN"} {
		if method == "LOGIN" {
			var c MailConfig
			c, got = startSMTP(t, &cert, method)
			cfg.Port = c.Port
		}
		if err := cfg.send("Grüße", "y"); err != nil {
			t.Errorf("%s: %v", method, err)
		} else if s, _ := readMail(t, got); s != "Grüße" {
			t.Errorf("%s: subject %q", method, s)
		}
		wrong := cfg
		wrong.Password = "falsch"
		if err := wrong.send("x", "y"); err == nil || !strings.Contains(err.Error(), "Anmeldung") {
			t.Errorf("%s with wrong password: %v", method, err)
		}
	}
	// A server without STARTTLS never gets the password.
	plain, _ := startSMTP(t, nil, "")
	cfg.Port = plain.Port
	if err := cfg.send("x", "y"); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Errorf("without STARTTLS: %v", err)
	}
}

func TestMailSettings(t *testing.T) {
	a := newBackupApp(t)
	c := newClient(t, a)
	good := MailConfig{Enabled: true, Host: "mail", Port: 587, Security: "starttls", User: "u", Password: "mailpass", From: "a@example.org", To: "b@example.org"}
	change := func(f func(*MailConfig)) MailConfig { m := good; f(&m); return m }
	c.call("PUT", "/api/admin/backups/mail", good, 200)
	keep := change(func(m *MailConfig) { m.Password = "" })
	c.call("PUT", "/api/admin/backups/mail", keep, 200)
	if p := a.backup.settings().Mail.Password; p != "mailpass" {
		t.Errorf("password lost: %q", p)
	}
	if r := c.call("GET", "/api/admin/backups", nil, 200); r["mail"].(map[string]any)["password"] != nil {
		t.Error("API returns the mail password")
	}
	for name, m := range map[string]MailConfig{
		"password for another server": change(func(m *MailConfig) { m.Password, m.Host = "", "evil" }),
		"login without encryption":    change(func(m *MailConfig) { m.Security = "none" }),
		"no recipient":                change(func(m *MailConfig) { m.To = "" }),
		"header injection":            change(func(m *MailConfig) { m.To = "b@example.org\r\nBcc: c@example.org" }),
	} {
		t.Log(name)
		c.call("PUT", "/api/admin/backups/mail", m, 400)
	}
}
