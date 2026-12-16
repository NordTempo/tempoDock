package backup

import (
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func reveal(t *testing.T, s string) string {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) < 16 {
		t.Fatalf("not obscured: %q", s)
	}
	out := make([]byte, len(b)-16)
	xorCTR(out, b[16:], b[:16])
	return string(out)
}

func TestObscureMatchesRclone(t *testing.T) {
	// `rclone obscure p` printed this.
	if got := reveal(t, "WHFKIzVBxR0glkOSh9X_uxM"); got != "p" {
		t.Fatalf("rclone's obscured p reveals as %q", got)
	}
	if got := reveal(t, obscure("pä$s w\"ord")); got != "pä$s w\"ord" {
		t.Fatalf("round trip: %q", got)
	}
}

func TestRemoteEnv(t *testing.T) {
	sftp := Remote{
		Kind: apitypes.StorageSFTP, Address: "box.example.com:23", User: "u1",
		PrivateKey: "-----BEGIN KEY-----\r\nAAA\r\nBBB\r\n-----END KEY-----\n", HostKey: "ssh-ed25519 AAAA", Path: "dock-backups",
	}
	env := sftp.Repo("pw").Env()
	for k, want := range map[string]string{
		"RESTIC_REPOSITORY":                 "rclone:dock:dock-backups",
		"DOCK_STORAGE":                      "sftp://u1@box.example.com:23/dock-backups",
		"DOCK_RESTIC_OPTS":                  "-o rclone.program=/dock-rclone/rclone",
		"RCLONE_CONFIG":                     "/dev/null",
		"RCLONE_CONFIG_DOCK_TYPE":           "sftp",
		"RCLONE_CONFIG_DOCK_HOST":           "box.example.com",
		"RCLONE_CONFIG_DOCK_PORT":           "23",
		"RCLONE_CONFIG_DOCK_HOST_KEYS":      "ssh-ed25519 AAAA",
		"RCLONE_CONFIG_DOCK_SHELL_TYPE":     "none",
		"RCLONE_CONFIG_DOCK_KEY_PEM":        `-----BEGIN KEY-----\nAAA\nBBB\n-----END KEY-----`,
		"RESTIC_PASSWORD":                   "pw",
		"RCLONE_CONFIG_DOCK_USER":           "u1",
		"RCLONE_CONFIG_DOCK_MD5SUM_COMMAND": "none",
	} {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}
	if _, ok := env["RCLONE_CONFIG_DOCK_PASS"]; ok {
		t.Error("a key login set a password")
	}
	pw := Remote{Kind: apitypes.StorageSFTP, Address: "h:22", User: "u", Password: "x", Path: "p"}.Repo("pw")
	for k := range CopyEnv(pw, sftp.Repo("pw")) {
		if (strings.HasSuffix(k, "_PASS") || strings.HasSuffix(k, "_KEY_PEM")) && !slices.Contains(RemoteSecrets, k) {
			t.Errorf("%s isn't masked in job logs", k)
		}
	}
	if !UsesRclone(env) || UsesRclone(Repo{URL: "s3:https://x/b"}.Env()) {
		t.Error("UsesRclone")
	}
}

// A copy from a bucket to a WebDAV folder carries both: the bucket's keys
// and addressing, and the target's rclone remote.
func TestCopyEnvBucketToWebDAV(t *testing.T) {
	from := Repo{URL: "s3:https://s3.example.com/b/dock", AccessKeyID: "AK", SecretAccessKey: "SK", PathStyle: true, Password: "pw"}
	to := Remote{Kind: apitypes.StorageWebDAV, Address: "https://dav.example.com/files/", User: "dock", Password: "secret", Path: "dock-backups"}.Repo("pw")
	env := CopyEnv(from, to)
	for k, want := range map[string]string{
		"RESTIC_REPOSITORY":       "rclone:dock:dock-backups",
		"RESTIC_FROM_REPOSITORY":  "s3:https://s3.example.com/b/dock",
		"AWS_ACCESS_KEY_ID":       "AK",
		"DOCK_RESTIC_OPTS":        "-o rclone.program=/dock-rclone/rclone -o s3.bucket-lookup=path",
		"RCLONE_CONFIG_DOCK_TYPE": "webdav",
		"RCLONE_CONFIG_DOCK_URL":  "https://dav.example.com/files/",
		"DOCK_STORAGE":            "webdav:https://dav.example.com/files/dock-backups",
	} {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}
	if got := reveal(t, env["RCLONE_CONFIG_DOCK_PASS"]); got != "secret" {
		t.Errorf("password %q", got)
	}

	// Remote to remote: the source is rclone's second remote.
	env = CopyEnv(Remote{Kind: apitypes.StorageSFTP, Address: "h:22", User: "u", Password: "x", Path: "old"}.Repo("pw"), to)
	if env["RESTIC_FROM_REPOSITORY"] != "rclone:dockfrom:old" || env["RCLONE_CONFIG_DOCKFROM_TYPE"] != "sftp" || env["DOCK_RESTIC_OPTS"] != "-o rclone.program=/dock-rclone/rclone" {
		t.Errorf("remote to remote: %v", env)
	}
}

// The names `dock backup status` shows read back as the remote they name.
func TestParseRemoteURL(t *testing.T) {
	for _, r := range []Remote{
		{Kind: apitypes.StorageSFTP, Address: "box.example.com:23", User: "u1", Path: "dock/prod"},
		{Kind: apitypes.StorageSFTP, Address: "[2001:db8::1]:22", User: "u1", Path: "dock"},
		{Kind: apitypes.StorageWebDAV, Address: "https://dav.example.com/remote.php/files/dock", Path: "dock-backups"},
	} {
		got, err := ParseRemoteURL(r.URL())
		if err != nil || got.URL() != r.URL() || got.Kind != r.Kind || got.User != r.User || got.Path != r.Path {
			t.Errorf("%s: %+v, %v", r.URL(), got, err)
		}
	}
	if r, err := ParseRemoteURL("sftp://u@box.example.com/dock"); err != nil || r.Address != "box.example.com:22" {
		t.Errorf("default port: %+v, %v", r, err)
	}
	for _, bad := range []string{"sftp://box.example.com/dock", "sftp://u:pw@box.example.com/dock", "webdav:ftp://x/y", "webdav:https://u@x/y", "s3:https://x/b"} {
		if _, err := ParseRemoteURL(bad); err == nil {
			t.Errorf("%s parsed", bad)
		}
	}
}
