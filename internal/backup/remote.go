package backup

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// SFTP and WebDAV repositories (ADR 2026-12-15-sftp-webdav-backups):
// restic's rclone backend runs `rclone serve restic --stdio` from
// RcloneDir, configured by RCLONE_CONFIG_* variables only.

// RcloneDir is where jobs find the rclone binary (read-only), copied from
// the rclone image by RcloneInstallScript.
const RcloneDir = "/dock-rclone"

// RcloneInstallScript copies the rclone binary of the rclone image into
// the volume mounted at RcloneDir (read-write for this job only).
const RcloneInstallScript = `set -eu
cp /usr/local/bin/rclone ` + RcloneDir + `/rclone.tmp
mv ` + RcloneDir + `/rclone.tmp ` + RcloneDir + `/rclone
`

// PurgeScript deletes a remote repository's folder and everything in it,
// once its snapshots were copied elsewhere, unless another repository
// sits in a folder inside it. It runs in the restic image with rclone
// mounted, in the repository's Env.
const PurgeScript = `set -eu
src="${RESTIC_REPOSITORY#rclone:}"
if ` + RcloneDir + `/rclone lsf -R --files-only --include config "$src" | grep -qv '^config$'; then
  echo "dock: $DOCK_STORAGE holds another backup repository in a folder inside it, so it was left as is" >&2
  exit 1
fi
` + RcloneDir + `/rclone purge "$src"
`

const (
	rcloneConfig     = "RCLONE_CONFIG"
	rcloneRemote     = "dock"
	rcloneFromRemote = "dockfrom"
)

// RemoteSecrets are the job environment's keys whose values a job log
// masks: each rclone remote's password and private key.
var RemoteSecrets = []string{
	"RCLONE_CONFIG_DOCK_PASS", "RCLONE_CONFIG_DOCK_KEY_PEM",
	"RCLONE_CONFIG_DOCKFROM_PASS", "RCLONE_CONFIG_DOCKFROM_KEY_PEM",
}

// UsesRclone reports whether a job with environment env reaches a remote
// repository, so needs rclone mounted at RcloneDir.
func UsesRclone(env map[string]string) bool {
	_, ok := env[rcloneConfig]
	return ok
}

// Remote is an SFTP server's or WebDAV folder's repository.
type Remote struct {
	Kind apitypes.StorageKind
	// Address is host:port (sftp) or the folder's URL (webdav).
	Address  string
	User     string
	Password string
	// PrivateKey signs in to an SFTP server in place of Password.
	PrivateKey string
	// HostKey is the SFTP server's pinned key ("ssh-ed25519 AAAA...").
	HostKey string
	// Path is the repository's folder, relative to the SFTP login
	// directory or the WebDAV URL.
	Path string
}

// Repo is the repository in r with the restic password password.
func (r Remote) Repo(password string) Repo {
	return Repo{URL: r.URL(), Remote: &r, Password: password}
}

// URL names r's repository: sftp://user@host:port/<path> or
// webdav:<url>/<path>.
func (r Remote) URL() string {
	p := strings.Trim(r.Path, "/")
	if r.Kind == apitypes.StorageSFTP {
		return "sftp://" + r.User + "@" + r.Address + "/" + p
	}
	return "webdav:" + strings.TrimRight(r.Address, "/") + "/" + p
}

// ParseRemoteURL reads a repository name as Remote.URL writes it
// (sftp://user@host[:port]/<path> or webdav:<url>/<path>) into the
// remote's kind, address, user and path; port 22 is the default.
func ParseRemoteURL(s string) (Remote, error) {
	if rest, ok := strings.CutPrefix(s, "webdav:"); ok {
		u, err := url.Parse(rest)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return Remote{}, errors.New("a WebDAV repository is webdav:https://<host>/<folder>")
		}
		dir, path := "", strings.Trim(u.Path, "/")
		if i := strings.LastIndex(path, "/"); i >= 0 {
			dir, path = path[:i], path[i+1:]
		}
		u.Path = "/" + dir
		return Remote{Kind: apitypes.StorageWebDAV, Address: u.String(), Path: path}, nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "sftp" || u.Hostname() == "" || u.User == nil || u.User.Username() == "" || u.RawQuery != "" || u.Fragment != "" {
		return Remote{}, errors.New("an SFTP repository is sftp://<user>@<host>[:<port>]/<folder>")
	}
	if _, pw := u.User.Password(); pw {
		return Remote{}, errors.New("leave the password out of the SFTP repository's name")
	}
	port := u.Port()
	if port == "" {
		port = "22"
	}
	return Remote{
		Kind: apitypes.StorageSFTP, Address: net.JoinHostPort(u.Hostname(), port),
		User: u.User.Username(), Path: strings.Trim(u.Path, "/"),
	}, nil
}

// env configures rclone remote name for r.
func (r Remote) env(name string) map[string]string {
	pre := "RCLONE_CONFIG_" + strings.ToUpper(name) + "_"
	env := map[string]string{pre + "USER": r.User}
	if r.Password != "" {
		env[pre+"PASS"] = obscure(r.Password)
	}
	if r.Kind == apitypes.StorageWebDAV {
		env[pre+"TYPE"] = "webdav"
		env[pre+"URL"] = r.Address
		env[pre+"VENDOR"] = "other"
		return env
	}
	host, port, err := net.SplitHostPort(r.Address)
	if err != nil {
		host, port = r.Address, "22"
	}
	env[pre+"TYPE"] = "sftp"
	env[pre+"HOST"] = host
	env[pre+"PORT"] = port
	env[pre+"HOST_KEYS"] = r.HostKey
	env[pre+"SHELL_TYPE"] = "none"
	env[pre+"MD5SUM_COMMAND"] = "none"
	env[pre+"SHA1SUM_COMMAND"] = "none"
	if r.PrivateKey != "" {
		key := strings.ReplaceAll(strings.TrimSpace(strings.ReplaceAll(r.PrivateKey, "\r\n", "\n")), "\n", `\n`)
		env[pre+"KEY_PEM"] = key
	}
	return env
}

// rcloneKey is rclone's fixed key for "obscured" config values: they hide
// a password from a glance, not from anyone who reads the environment.
var rcloneKey = []byte{
	0x9c, 0x93, 0x5b, 0x48, 0x73, 0x0a, 0x55, 0x4d,
	0x6b, 0xfd, 0x7c, 0x63, 0xc8, 0x86, 0xa9, 0x2b,
	0xd3, 0x90, 0x19, 0x8e, 0xb8, 0x12, 0x8a, 0xfb,
	0xf4, 0xde, 0x16, 0x2b, 0x8b, 0x95, 0xf6, 0x38,
}

// obscure encodes a password as rclone reads it from its config.
func obscure(s string) string {
	out := make([]byte, aes.BlockSize+len(s))
	iv := out[:aes.BlockSize]
	_, _ = rand.Read(iv)
	xorCTR(out[aes.BlockSize:], []byte(s), iv)
	return base64.RawURLEncoding.EncodeToString(out)
}

var rcloneBlock, _ = aes.NewCipher(rcloneKey)

func xorCTR(dst, src, iv []byte) { cipher.NewCTR(rcloneBlock, iv).XORKeyStream(dst, src) }
