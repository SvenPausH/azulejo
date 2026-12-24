package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// Admins get an email when a backup or its transfer fails, a reminder once a
// day while the problem lasts, and one more when everything works again.

const mailTimeout = 30 * time.Second

type MailConfig struct {
	Enabled  bool   `json:"enabled"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Security string `json:"security"` // starttls | tls | none
	User     string `json:"user"`
	Password string `json:"password,omitempty"`
	From     string `json:"from"`
	To       string `json:"to"` // one or more addresses, separated by commas
}

// mailTLS is replaced in tests.
var mailTLS = &tls.Config{}

// loginAuth is the LOGIN method, for servers that do not offer PLAIN.
type loginAuth struct{ user, password string }

func (l loginAuth) Start(s *smtp.ServerInfo) (string, []byte, error) {
	if !s.TLS {
		return "", nil, errors.New("unencrypted connection")
	}
	return "LOGIN", nil, nil
}

func (l loginAuth) Next(prompt []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	if strings.HasPrefix(strings.ToLower(string(prompt)), "user") {
		return []byte(l.user), nil
	}
	return []byte(l.password), nil
}

func (m MailConfig) addresses() (*mail.Address, []*mail.Address, error) {
	from, err := mail.ParseAddress(m.From)
	if err != nil {
		return nil, nil, errors.New("Bitte eine gültige Absenderadresse angeben.")
	}
	to, err := mail.ParseAddressList(m.To)
	if err != nil {
		return nil, nil, errors.New("Bitte gültige Empfängeradressen angeben, mehrere mit Komma getrennt.")
	}
	return from, to, nil
}

func (m MailConfig) send(subject, body string) error {
	from, to, err := m.addresses()
	if err != nil {
		return err
	}
	tlsConf := mailTLS.Clone()
	tlsConf.ServerName = m.Host
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(m.Host, strconv.Itoa(m.Port)), sshTimeout)
	if err != nil {
		return fmt.Errorf("Mailserver nicht erreichbar: %w", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(mailTimeout))
	if m.Security == "tls" {
		conn = tls.Client(conn, tlsConf)
	}
	c, err := smtp.NewClient(conn, m.Host)
	if err != nil {
		return fmt.Errorf("Verbindung zum Mailserver: %w", err)
	}
	defer c.Close()
	domain := from.Address[strings.LastIndex(from.Address, "@")+1:]
	if err := c.Hello(domain); err != nil {
		return fmt.Errorf("Verbindung zum Mailserver: %w", err)
	}
	if m.Security == "starttls" {
		// Never falls back to an unencrypted connection.
		if err := c.StartTLS(tlsConf); err != nil {
			return fmt.Errorf("Verschlüsselung (STARTTLS) mit dem Mailserver: %w", err)
		}
	}
	if m.User != "" {
		var auth smtp.Auth = smtp.PlainAuth("", m.User, m.Password, m.Host)
		if _, methods := c.Extension("AUTH"); !strings.Contains(methods, "PLAIN") && strings.Contains(methods, "LOGIN") {
			auth = loginAuth{m.User, m.Password}
		}
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("Anmeldung am Mailserver: %w", err)
		}
	}
	refused := func(err error) error { return fmt.Errorf("Der Mailserver nimmt die Nachricht nicht an: %w", err) }
	if err := c.Mail(from.Address); err != nil {
		return refused(err)
	}
	var names []string
	for _, a := range to {
		if err := c.Rcpt(a.Address); err != nil {
			return refused(err)
		}
		names = append(names, a.String())
	}
	w, err := c.Data()
	if err != nil {
		return refused(err)
	}
	var msg bytes.Buffer
	for _, h := range [][2]string{
		{"From", from.String()},
		{"To", strings.Join(names, ", ")},
		{"Subject", mime.QEncoding.Encode("utf-8", subject)},
		{"Date", time.Now().Format(time.RFC1123Z)},
		{"Message-ID", "<" + randomToken(16) + "@" + domain + ">"},
		{"Auto-Submitted", "auto-generated"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=utf-8"},
		{"Content-Transfer-Encoding", "quoted-printable"},
	} {
		fmt.Fprintf(&msg, "%s: %s\r\n", h[0], h[1])
	}
	msg.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&msg)
	qp.Write([]byte(strings.ReplaceAll(body, "\n", "\r\n")))
	qp.Close()
	if _, err := w.Write(msg.Bytes()); err != nil {
		return refused(err)
	}
	if err := w.Close(); err != nil {
		return refused(err)
	}
	c.Quit() // the message is accepted, errors do not matter any more
	return nil
}

// notify sends the email that is due, if any. The scheduler calls it every
// minute. MailedAt is set while the admins know about a problem.
func (b *backupService) notify(now time.Time) {
	s := b.settings()
	if !s.Mail.Enabled || now.Sub(b.lastMailTry) < time.Hour {
		return
	}
	st := s.State
	var problems []string
	if st.Error != "" {
		problems = append(problems, "Die Sicherung ist fehlgeschlagen:\n"+st.Error)
	}
	if s.Server.Enabled && st.UploadError != "" {
		problems = append(problems, "Die Übertragung auf den Sicherungsserver "+s.Server.Host+" ist fehlgeschlagen:\n"+st.UploadError)
	}
	title := b.app.cfg.Title
	var subject, body string
	mailedAt := now
	switch {
	case len(problems) > 0 && now.Sub(st.MailedAt) >= 24*time.Hour:
		subject = title + ": Sicherung fehlgeschlagen"
		body = strings.Join(problems, "\n\n") + "\n\nLetzte gute Sicherung: " + mailTime(st.LastOK)
		if s.Server.Enabled {
			body += "\nLetzte Übertragung auf den Server: " + mailTime(st.UploadOK)
		}
		body += "\n\nAzulejo versucht es stündlich erneut. Solange das Problem besteht, kommt einmal am Tag eine Erinnerung."
	case len(problems) == 0 && !st.MailedAt.IsZero():
		subject = title + ": Sicherung wieder in Ordnung"
		body = "Das gemeldete Problem ist behoben.\n\nLetzte gute Sicherung: " + mailTime(st.LastOK)
		mailedAt = time.Time{}
	default:
		return
	}
	if b.app.cfg.BaseURL != "" {
		body += "\n\n" + b.app.cfg.BaseURL + " (Verwaltung, Sicherung)"
	}
	err := s.Mail.send(subject, body+"\n")
	if err != nil {
		log.Printf("backup: email: %v", err)
		b.lastMailTry = now
	} else {
		log.Printf("backup: email sent: %s", subject)
	}
	b.update(func(s *backupStore) {
		s.State.MailError = ""
		if err != nil {
			s.State.MailError = err.Error()
			return
		}
		s.State.MailedAt = mailedAt
	})
}

func mailTime(t time.Time) string {
	if t.IsZero() {
		return "noch keine"
	}
	return t.Local().Format("02.01.2006, 15:04 Uhr")
}

func (b *backupService) handleMail(w http.ResponseWriter, r *http.Request) {
	var in MailConfig
	if !readJSON(w, r, &in) {
		return
	}
	for _, v := range []*string{&in.Host, &in.User, &in.From, &in.To} {
		*v = strings.TrimSpace(*v)
	}
	old := b.settings().Mail
	sameLogin := in.Host == old.Host && in.Port == old.Port && in.User == old.User
	var err error
	switch {
	case in.Port < 1 || in.Port > 65535:
		err = errors.New("Ungültiger Port.")
	case in.Security != "starttls" && in.Security != "tls" && in.Security != "none":
		err = errors.New("Ungültige Verschlüsselung.")
	case in.Security == "none" && in.User != "":
		err = errors.New("Eine Anmeldung ist nur mit verschlüsselter Verbindung möglich, sonst wäre das Passwort lesbar.")
	case !in.Enabled:
	case in.Host == "" || strings.ContainsAny(in.Host, " /@"):
		err = errors.New("Bitte den Mailserver angeben.")
	case in.User != "" && in.Password == "" && !(sameLogin && old.Password != ""):
		// A saved password is never sent to another server.
		err = errors.New("Bitte das Passwort für den Mailserver angeben.")
	default:
		_, _, err = in.addresses()
	}
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := b.update(func(s *backupStore) {
		if in.Password == "" && sameLogin {
			in.Password = s.Mail.Password
		}
		if in.User == "" {
			in.Password = ""
		}
		s.Mail = in
		s.State.MailError = ""
	}); err != nil {
		backupErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (b *backupService) handleMailTest(w http.ResponseWriter, r *http.Request) {
	title := b.app.cfg.Title
	err := b.settings().Mail.send(title+": Test", "Diese Test-Nachricht zeigt, dass der Versand funktioniert.\n\n"+
		"Du bekommst eine E-Mail, wenn eine Sicherung oder ihre Übertragung fehlschlägt.\n")
	if err != nil {
		log.Printf("backup: test email: %v", err)
		backupErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
