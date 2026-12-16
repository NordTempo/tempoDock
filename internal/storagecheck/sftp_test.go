package storagecheck

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
)

// ServerHostKey answers the key of the type asked for, or the one the
// server prefers, and never offers a password or key.
func TestServerHostKey(t *testing.T) {
	_, edKey, _ := ed25519.GenerateKey(rand.Reader)
	ecKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var signers []ssh.Signer
	for _, k := range []any{edKey, ecKey} {
		s, err := ssh.NewSignerFromKey(k)
		if err != nil {
			t.Fatal(err)
		}
		signers = append(signers, s)
	}
	var signIns atomic.Int32
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
			signIns.Add(1)
			return nil, nil
		},
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			signIns.Add(1)
			return nil, nil
		},
	}
	for _, s := range signers {
		cfg.AddHostKey(s)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _, _, _ = ssh.NewServerConn(c, cfg)
			}()
		}
	}()

	for keyType, want := range map[string]ssh.PublicKey{"ssh-ed25519": signers[0].PublicKey(), "ecdsa-sha2-nistp256": signers[1].PublicKey()} {
		got, err := ServerHostKey(t.Context(), ln.Addr().String(), keyType)
		if err != nil || got != MarshalHostKey(want) {
			t.Errorf("%s: %q, %v", keyType, got, err)
		}
	}
	if got, err := ServerHostKey(t.Context(), ln.Addr().String(), ""); err != nil || got == "" {
		t.Errorf("the preferred key: %q, %v", got, err)
	}
	if _, err := ServerHostKey(t.Context(), ln.Addr().String(), "ssh-rsa"); err == nil {
		t.Error("a key type the server lacks was answered")
	}
	if n := signIns.Load(); n != 0 {
		t.Errorf("%d sign-in attempts", n)
	}
}

// PinHostKey takes a key or a fingerprint of any of the server's key
// types, and refuses a server whose key of that type differs.
func TestPinHostKey(t *testing.T) {
	_, edKey, _ := ed25519.GenerateKey(rand.Reader)
	ecKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	keys := map[string]string{}
	for _, k := range []any{edKey, ecKey} {
		s, err := ssh.NewSignerFromKey(k)
		if err != nil {
			t.Fatal(err)
		}
		keys[s.PublicKey().Type()] = MarshalHostKey(s.PublicKey())
	}
	// The server prefers ECDSA, as OpenSSH's defaults do.
	probe := func(_ context.Context, _, keyType string) (string, error) {
		if keyType == "" {
			keyType = ssh.KeyAlgoECDSA256
		}
		if k, ok := keys[keyType]; ok {
			return k, nil
		}
		return "", errors.New("no common algorithm")
	}
	ed := keys[ssh.KeyAlgoED25519]
	edFP := FingerprintOf(ed)
	short := ShortFingerprint(edFP)
	for _, given := range []string{ed, ed + " comment@host", edFP, short, short + "=", "ssh-ed25519 " + short, "256 " + short + " root@box (ED25519)"} {
		if got, err := PinHostKey(t.Context(), "box:22", given, probe); err != nil || got != ed {
			t.Errorf("%q: %q, %v", given, got, err)
		}
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	otherSigner, _ := ssh.NewSignerFromKey(other)
	for _, given := range []string{MarshalHostKey(otherSigner.PublicKey()), "ED25519 SHA256:somethingelse"} {
		if _, err := PinHostKey(t.Context(), "box:22", given, probe); !errors.As(err, new(*HostKeyChangedError)) {
			t.Errorf("%q: %v", given, err)
		}
	}
	if _, err := PinHostKey(t.Context(), "box:22", "not a key", probe); !errors.Is(err, ErrNotHostKey) {
		t.Errorf("not a key: %v", err)
	}
}
