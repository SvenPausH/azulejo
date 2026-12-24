package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// The backup server is reached with SFTP. That is what current versions of scp
// use too, and unlike the old scp protocol it can list and delete files.

const (
	sshTimeout = 10 * time.Second // connecting
	sshIdle    = 60 * time.Second // no data in either direction
)

type ServerConfig struct {
	Enabled  bool   `json:"enabled"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Path     string `json:"path"`
	Auth     string `json:"auth"` // key | password
	Password string `json:"password,omitempty"`
	HostKey  string `json:"host_key,omitempty"` // authorized_keys format, confirmed by an admin
	Keep     Keep   `json:"keep"`
}

// hostKeyError says that the server's key is not the confirmed one.
type hostKeyError struct {
	key     ssh.PublicKey
	changed bool
}

func (e *hostKeyError) Error() string {
	if e.changed {
		return "Der Schlüssel des Servers hat sich geändert. Bitte unter „Sicherungsserver“ prüfen und bestätigen."
	}
	return "Der Schlüssel des Servers ist noch nicht bestätigt. Bitte unter „Sicherungsserver“ die Verbindung testen."
}

func newSSHKey() (string, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, "azulejo")
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(block)), nil
}

// publicKeyLine is the line for authorized_keys on the server.
func publicKeyLine(private string) string {
	s, err := ssh.ParsePrivateKey([]byte(private))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey()))) + " azulejo"
}

// idleConn ends a connection on which nothing happens any more.
type idleConn struct{ net.Conn }

func (c idleConn) Read(p []byte) (int, error) {
	c.SetReadDeadline(time.Now().Add(sshIdle))
	return c.Conn.Read(p)
}

func (c idleConn) Write(p []byte) (int, error) {
	c.SetWriteDeadline(time.Now().Add(sshIdle))
	return c.Conn.Write(p)
}

type remote struct {
	ssh *ssh.Client
	*sftp.Client
	dir string
}

func (r *remote) Close() {
	r.Client.Close()
	r.ssh.Close()
}

// hostKeyAlgorithms makes the server present the kind of key we know.
func hostKeyAlgorithms(k ssh.PublicKey) []string {
	if k.Type() == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return []string{k.Type()}
}

// dialRemote connects to the backup server. anyKeyType also lets the server
// show another kind of key than the confirmed one; it is still not accepted.
func dialRemote(sc ServerConfig, privateKey string, anyKeyType bool) (*remote, error) {
	cc := &ssh.ClientConfig{User: sc.User}
	if sc.Auth == "password" {
		cc.Auth = []ssh.AuthMethod{
			ssh.Password(sc.Password),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = sc.Password
				}
				return answers, nil
			}),
		}
	} else {
		signer, err := ssh.ParsePrivateKey([]byte(privateKey))
		if err != nil {
			return nil, fmt.Errorf("SSH-Schlüssel von Azulejo: %w", err)
		}
		cc.Auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
	}
	var known ssh.PublicKey
	if sc.HostKey != "" {
		var err error
		if known, _, _, _, err = ssh.ParseAuthorizedKey([]byte(sc.HostKey)); err != nil {
			return nil, fmt.Errorf("gespeicherter Schlüssel des Servers: %w", err)
		}
		if !anyKeyType {
			cc.HostKeyAlgorithms = hostKeyAlgorithms(known)
		}
	}
	// Checked before any password is sent.
	var hostErr *hostKeyError
	cc.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if known != nil && bytes.Equal(known.Marshal(), key.Marshal()) {
			return nil
		}
		hostErr = &hostKeyError{key: key, changed: known != nil}
		return hostErr
	}

	addr := net.JoinHostPort(sc.Host, strconv.Itoa(sc.Port))
	conn, err := net.DialTimeout("tcp", addr, sshTimeout)
	if err != nil {
		return nil, fmt.Errorf("Server nicht erreichbar: %w", err)
	}
	// Ends a handshake that hangs; stopped as soon as the login is done.
	watchdog := time.AfterFunc(2*sshTimeout, func() { conn.Close() })
	defer watchdog.Stop()
	sconn, chans, reqs, err := ssh.NewClientConn(idleConn{conn}, addr, cc)
	if err != nil {
		conn.Close()
		if hostErr != nil {
			return nil, hostErr
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, errors.New("Anmeldung am Server abgelehnt. Bitte Benutzer und Schlüssel oder Passwort prüfen.")
		}
		return nil, fmt.Errorf("SSH-Verbindung: %w", err)
	}
	client := ssh.NewClient(sconn, chans, reqs)
	sc2, err := sftp.NewClient(client)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("SFTP ist auf dem Server nicht verfügbar: %w", err)
	}
	// SFTP paths are relative to the home directory of the user.
	dir := strings.TrimPrefix(strings.TrimPrefix(sc.Path, "~"), "/")
	if strings.HasPrefix(sc.Path, "/") {
		dir = sc.Path
	}
	if dir == "" {
		dir = "."
	}
	return &remote{ssh: client, Client: sc2, dir: path.Clean(dir)}, nil
}

func (r *remote) list() ([]BackupFile, error) {
	files := []BackupFile{}
	entries, err := r.ReadDir(r.dir)
	if errors.Is(err, os.ErrNotExist) {
		return files, nil
	}
	if err != nil {
		return nil, fmt.Errorf("Verzeichnis auf dem Server: %w", err)
	}
	for _, e := range entries {
		if f, ok := parseBackupName(e.Name()); ok && e.Mode().IsRegular() {
			f.Size = e.Size()
			files = append(files, f)
		}
	}
	sortNewestFirst(files)
	return files, nil
}

// put uploads under a temporary name, so an interrupted transfer never looks
// like a backup.
func (r *remote) put(name string, in io.Reader, size int64) error {
	if err := r.MkdirAll(r.dir); err != nil {
		return fmt.Errorf("Verzeichnis auf dem Server anlegen: %w", err)
	}
	final := path.Join(r.dir, name)
	part := final + ".part"
	f, err := r.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return fmt.Errorf("Schreiben auf dem Server: %w", err)
	}
	f.Chmod(0o600) // best effort, not every server allows it
	_, err = io.Copy(f, in)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		var info os.FileInfo
		if info, err = r.Stat(part); err == nil && info.Size() != size {
			err = fmt.Errorf("%d von %d Bytes angekommen", info.Size(), size)
		}
	}
	if err == nil {
		if err = r.PosixRename(part, final); err != nil {
			r.Remove(final) // servers without the extension cannot replace a file
			err = r.Rename(part, final)
		}
	}
	if err != nil {
		r.Remove(part)
		return fmt.Errorf("Übertragung zum Server: %w", err)
	}
	return nil
}

func (r *remote) get(name, dst string) error {
	f, err := r.Open(path.Join(r.dir, name))
	if err != nil {
		return fmt.Errorf("Lesen vom Server: %w", err)
	}
	defer f.Close()
	if err := writeFile(dst, f); err != nil {
		return fmt.Errorf("Übertragung vom Server: %w", err)
	}
	return nil
}

// tryWrite checks that the directory can be written to.
func (r *remote) tryWrite() error {
	name := ".azulejo-test-" + randomToken(6)
	if err := r.put(name, strings.NewReader("test"), 4); err != nil {
		return err
	}
	return r.Remove(path.Join(r.dir, name))
}

func (r *remote) file(name string) string { return path.Join(r.dir, name) }

func fingerprint(k ssh.PublicKey) string { return ssh.FingerprintSHA256(k) }

func authorizedKey(k ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}
