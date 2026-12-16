// Package storagecheck checks that an SFTP server or a WebDAV folder
// takes Dock's credentials before a storage connection is saved (ADR
// 2026-12-15-sftp-webdav-backups). The data itself never passes through
// it: backup jobs reach the storage with restic and rclone.
package storagecheck

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
)

// SFTP is how to reach and sign in to an SFTP server.
type SFTP struct {
	// Address is host:port.
	Address string
	User    string
	// Password or PrivateKey (unencrypted OpenSSH or PEM) signs in.
	Password, PrivateKey string
	// HostKey pins the server's key ("ssh-ed25519 AAAA..."); empty takes
	// whatever key it shows.
	HostKey string
}

// RefusedError is a check's error when the server refused the user,
// password or key, so the place is right and the sign-in is not.
type RefusedError struct{ Msg string }

func (e *RefusedError) Error() string { return e.Msg }

// HostKeyChangedError is CheckSFTP's error when the server showed another
// key than the pinned one.
type HostKeyChangedError struct {
	// Shown is the key the server showed.
	Shown string
}

func (e *HostKeyChangedError) Error() string {
	k, _ := ParseHostKey(e.Shown)
	return "the server's host key changed: it now shows " + Fingerprint(k)
}

// CheckSFTP signs in to s and starts an SFTP session, so a wrong host,
// port, user, password, key or pinned host key fails here and not in the
// first backup. It returns the key the server showed. ctx bounds it.
func CheckSFTP(ctx context.Context, s SFTP) (hostKey string, err error) {
	cfg := &ssh.ClientConfig{User: s.User}
	if s.PrivateKey != "" {
		signer, err := ssh.ParsePrivateKey([]byte(s.PrivateKey))
		if errors.As(err, new(*ssh.PassphraseMissingError)) {
			return "", &RefusedError{"the private key has a passphrase; Dock needs one without (make a key for Dock alone)"}
		}
		if err != nil {
			return "", fmt.Errorf("read the private key: %w", err)
		}
		cfg.Auth = append(cfg.Auth, ssh.PublicKeys(signer))
	}
	if s.Password != "" {
		cfg.Auth = append(cfg.Auth, ssh.Password(s.Password), ssh.KeyboardInteractive(
			func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = s.Password
				}
				return answers, nil
			}))
	}
	var pinned ssh.PublicKey
	if s.HostKey != "" {
		if pinned, err = ParseHostKey(s.HostKey); err != nil {
			return "", err
		}
		cfg.HostKeyAlgorithms = hostKeyAlgorithms(pinned.Type())
	}
	var shown ssh.PublicKey
	cfg.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
		shown = key
		if pinned != nil && !bytes.Equal(key.Marshal(), pinned.Marshal()) {
			return &HostKeyChangedError{Shown: MarshalHostKey(key)}
		}
		return nil
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.Address)
	if err != nil {
		return "", fmt.Errorf("can't connect to %s: %w", s.Address, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer func() { _ = conn.Close() }()

	c, chans, reqs, err := ssh.NewClientConn(conn, s.Address, cfg)
	if err != nil {
		if e, ok := errors.AsType[*HostKeyChangedError](err); ok {
			return e.Shown, e
		}
		if ctx.Err() != nil {
			return "", fmt.Errorf("%s didn't answer in time", s.Address)
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return "", &RefusedError{fmt.Sprintf("%s refused user %s with that password or key", s.Address, s.User)}
		}
		return "", fmt.Errorf("SSH to %s: %w", s.Address, err)
	}
	client := ssh.NewClient(c, chans, reqs)
	defer func() { _ = client.Close() }()
	hostKey = MarshalHostKey(shown)
	if err := sftpRealpath(client); err != nil {
		return hostKey, fmt.Errorf("%s signed %s in but has no SFTP: %w", s.Address, s.User, err)
	}
	return hostKey, nil
}

// sftpRealpath starts the sftp subsystem and asks for the login
// directory: the smallest exchange that shows SFTP works for the user.
func sftpRealpath(c *ssh.Client) error {
	sess, err := c.NewSession()
	if err != nil {
		return err
	}
	defer func() { _ = sess.Close() }()
	in, err := sess.StdinPipe()
	if err != nil {
		return err
	}
	out, err := sess.StdoutPipe()
	if err != nil {
		return err
	}
	if err := sess.RequestSubsystem("sftp"); err != nil {
		return err
	}
	const (
		fxpInit, fxpVersion, fxpRealpath, fxpStatus, fxpName = 1, 2, 16, 101, 104
	)
	if err := writePacket(in, fxpInit, binary.BigEndian.AppendUint32(nil, 3)); err != nil {
		return err
	}
	if t, _, err := readPacket(out); err != nil || t != fxpVersion {
		return cmpErr(err, fmt.Errorf("the server answered %d to the SFTP greeting", t))
	}
	body := binary.BigEndian.AppendUint32(nil, 1)
	body = binary.BigEndian.AppendUint32(body, 1)
	body = append(body, '.')
	if err := writePacket(in, fxpRealpath, body); err != nil {
		return err
	}
	switch t, _, err := readPacket(out); {
	case err != nil:
		return err
	case t == fxpStatus:
		return errors.New("it refused to name the login directory")
	case t != fxpName:
		return fmt.Errorf("the server answered %d to realpath", t)
	}
	return nil
}

func cmpErr(err, otherwise error) error {
	if err != nil {
		return err
	}
	return otherwise
}

func writePacket(w io.Writer, typ byte, body []byte) error {
	p := binary.BigEndian.AppendUint32(nil, uint32(len(body)+1))
	p = append(p, typ)
	_, err := w.Write(append(p, body...))
	return err
}

func readPacket(r io.Reader) (byte, []byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(head[:4])
	if n < 1 || n > 256<<10 {
		return 0, nil, fmt.Errorf("an SFTP packet of %d bytes", n)
	}
	body := make([]byte, n-1)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, err
	}
	return head[4], body, nil
}

var errKeyShown = errors.New("host key shown")

// ErrNotHostKey is PinHostKey's error for a value that is neither a host
// key nor a SHA256 fingerprint.
var ErrNotHostKey = errors.New(`the host key is the server's key ("ssh-ed25519 AAAA...") or its SHA256 fingerprint ("SHA256:..."), as the provider publishes it`)

// HostKeyProbe answers an SSH server's host key of type keyType without
// signing in: ServerHostKey, or a stand-in in tests.
type HostKeyProbe func(ctx context.Context, address, keyType string) (string, error)

// sshKeyTypes are the host key types a fingerprint can be of, by the
// name providers put before it ("ED25519 SHA256:...").
var sshKeyTypes = []struct{ name, keyType string }{
	{"ED25519", ssh.KeyAlgoED25519}, {"ECDSA", ssh.KeyAlgoECDSA256}, {"ECDSA", ssh.KeyAlgoECDSA384},
	{"ECDSA", ssh.KeyAlgoECDSA521}, {"RSA", ssh.KeyAlgoRSA},
}

// PinHostKey answers the key to pin for the SSH server at address from
// given, a key or a fingerprint, after asking the server (without signing
// in) for its key of that type: the key's, the one named before the
// fingerprint ("ED25519 SHA256:..." or "ssh-ed25519 SHA256:..."), else
// each type in turn, since a server shows the type it prefers unless
// asked. A server whose key differs is a *HostKeyChangedError naming the
// key it showed.
func PinHostKey(ctx context.Context, address, given string, probe HostKeyProbe) (string, error) {
	given = strings.TrimSpace(given)
	if k, err := ParseHostKey(given); err == nil {
		want := MarshalHostKey(k)
		shown, err := probe(ctx, address, k.Type())
		if err != nil {
			return "", err
		}
		if shown != want {
			return "", &HostKeyChangedError{Shown: shown}
		}
		return want, nil
	}
	name, _, found := strings.Cut(given, "SHA256:")
	if !found {
		return "", ErrNotHostKey
	}
	name = strings.TrimSpace(name)
	named := func(t struct{ name, keyType string }) bool {
		return strings.EqualFold(name, t.name) || strings.EqualFold(name, t.keyType)
	}
	if !slices.ContainsFunc(sshKeyTypes, named) {
		name = ""
	}
	var shown string
	var lastErr error
	for _, t := range sshKeyTypes {
		if name != "" && !named(t) {
			continue
		}
		key, err := probe(ctx, address, t.keyType)
		if err != nil {
			lastErr = err
			continue
		}
		if ShortFingerprint(FingerprintOf(key)) == ShortFingerprint(given) {
			return key, nil
		}
		if shown == "" {
			shown = key
		}
	}
	if shown != "" {
		return "", &HostKeyChangedError{Shown: shown}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%s has no %s host key", address, name)
	}
	return "", lastErr
}

// ShortFingerprint is the "SHA256:..." of a fingerprint, without the
// algorithm's name or base64 padding: the form to compare, and to give
// back as a host key.
func ShortFingerprint(fp string) string {
	_, after, _ := strings.Cut(fp, "SHA256:")
	after, _, _ = strings.Cut(after, " ")
	return "SHA256:" + strings.TrimRight(after, "=")
}

// FingerprintOf is Fingerprint of a key in ParseHostKey's form; a value
// that isn't one comes back as is.
func FingerprintOf(key string) string {
	k, err := ParseHostKey(key)
	if err != nil {
		return key
	}
	return Fingerprint(k)
}

// ServerHostKey asks the SSH server at address (host:port) for its host
// key of type keyType ("ssh-ed25519", "ssh-rsa", ...; empty takes the one
// it prefers) without signing in, so no password or key reaches a server
// before its key is checked. ctx bounds it.
func ServerHostKey(ctx context.Context, address, keyType string) (string, error) {
	var shown ssh.PublicKey
	cfg := &ssh.ClientConfig{User: "dock", HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
		shown = key
		return errKeyShown
	}}
	if keyType != "" {
		cfg.HostKeyAlgorithms = hostKeyAlgorithms(keyType)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return "", fmt.Errorf("can't connect to %s: %w", address, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer func() { _ = conn.Close() }()
	if _, _, _, err := ssh.NewClientConn(conn, address, cfg); shown == nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("%s didn't answer in time", address)
		}
		return "", fmt.Errorf("SSH to %s: %w", address, err)
	}
	return MarshalHostKey(shown), nil
}

func hostKeyAlgorithms(keyType string) []string {
	if keyType == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	}
	return []string{keyType}
}

// ParseHostKey reads a host key as known_hosts has it after the host
// ("ssh-ed25519 AAAA..."), or a whole authorized_keys line.
func ParseHostKey(s string) (ssh.PublicKey, error) {
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(s)))
	if err != nil {
		return nil, fmt.Errorf("the host key isn't a public key like \"ssh-ed25519 AAAA...\": %w", err)
	}
	return k, nil
}

// MarshalHostKey writes k as ParseHostKey reads it, one line without the
// newline: the form rclone's host_keys option takes.
func MarshalHostKey(k ssh.PublicKey) string {
	if k == nil {
		return ""
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// Fingerprint is k's algorithm and SHA256 fingerprint, as providers
// publish them: "ED25519 SHA256:...".
func Fingerprint(k ssh.PublicKey) string {
	if k == nil {
		return ""
	}
	name := strings.ToUpper(strings.TrimPrefix(k.Type(), "ssh-"))
	if strings.HasPrefix(k.Type(), "ecdsa-") {
		name = "ECDSA"
	}
	return name + " " + ssh.FingerprintSHA256(k)
}
