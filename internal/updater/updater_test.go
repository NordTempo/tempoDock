package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/update"
)

// fakeSystem plays systemd and install.sh on a temporary directory: its
// Install installs the release's binary like install.sh, and Healthy
// passes when the installed binary is the version asked for.
type fakeSystem struct {
	o       *Options
	calls   []string
	install error
	// unhealthy fails the health check of this version.
	unhealthy string
	// caddy is the DOCK_CADDY install.sh got.
	caddy string
	// start is what starting dock fails with.
	start error
	// stopUpdater stops the updater during the step stopAt: "stop" or
	// "install".
	stopUpdater context.CancelFunc
	stopAt      string
}

func (f *fakeSystem) call(c string) { f.calls = append(f.calls, c) }

// did records a call, which like systemctl does nothing once ctx ended.
func (f *fakeSystem) did(ctx context.Context, c string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.call(c)
	return nil
}

func (f *fakeSystem) Stop(ctx context.Context, unit string) error {
	if f.stopUpdater != nil && f.stopAt == "stop" {
		f.stopUpdater()
	}
	return f.did(ctx, "stop "+unit)
}
func (f *fakeSystem) Start(ctx context.Context, unit string) error {
	return errors.Join(f.start, f.did(ctx, "start "+unit))
}
func (f *fakeSystem) DaemonReload(ctx context.Context) error { return f.did(ctx, "daemon-reload") }

// BinaryVersion reads the fake binary: "dock <version>".
func (f *fakeSystem) BinaryVersion(_ context.Context, bin string) (string, error) {
	b, err := os.ReadFile(bin)
	return strings.TrimPrefix(string(b), "dock "), err
}

func (f *fakeSystem) Install(ctx context.Context, script, bin, caddy string, log io.Writer) error {
	f.call("install")
	f.caddy = caddy
	if _, err := os.Stat(script); err != nil {
		return err
	}
	b, err := os.ReadFile(bin)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(log, "==> dock binary")
	if err := os.WriteFile(f.o.BinPath, b, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(f.o.UnitDir, "dock.service"), []byte("new unit"), 0o644); err != nil {
		return err
	}
	if f.stopUpdater != nil && f.stopAt == "install" {
		f.stopUpdater()
	}
	return errors.Join(f.install, ctx.Err())
}

func (f *fakeSystem) Healthy(_ context.Context, v string, _ time.Time) error {
	f.call("healthy " + v)
	got, _ := f.BinaryVersion(context.Background(), f.o.BinPath)
	if got != v || v == f.unhealthy {
		return errors.New("no answer")
	}
	return nil
}

func (f *fakeSystem) Backup(_ context.Context, path string) error {
	f.call("backup")
	return os.WriteFile(path, []byte("backup"), 0o600)
}

func (f *fakeSystem) RestoreDB(ctx context.Context, path string) error {
	return f.did(ctx, "restore-db "+filepath.Base(path))
}

func (f *fakeSystem) Notify(ctx context.Context) { _ = f.did(ctx, "notify") }

// setup installs dock v1.0.0 in a temporary root and stages v1.1.0 with a
// request for it. It returns the options and the fake system.
func setup(t *testing.T) (Options, *fakeSystem) {
	t.Helper()
	root := t.TempDir()
	o := Options{
		DataDir: filepath.Join(root, "data"), StateDir: filepath.Join(root, "state"),
		BinPath: filepath.Join(root, "dock"), UnitDir: filepath.Join(root, "units"), CaddyJSON: filepath.Join(root, "caddy.json"),
		Arch: "amd64", Current: "v1.0.0", Log: io.Discard, MaxRequestAge: 10 * time.Minute,
	}
	for _, d := range []string{o.StateDir, o.UnitDir, update.ReleaseDir(o.DataDir, "v1.1.0")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(t, o.BinPath, "dock v1.0.0")
	write(t, filepath.Join(o.UnitDir, "dock.service"), "old unit")
	write(t, filepath.Join(o.UnitDir, "docker.service"), "Docker's")
	if err := os.Mkdir(filepath.Join(o.UnitDir, "docker.service.wants"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, o.CaddyJSON, "{}")
	stageRelease(t, update.ReleaseDir(o.DataDir, "v1.1.0"), "v1.1.0", "dock v1.1.0")
	request(t, o.DataDir, "v1.1.0", time.Now())
	f := &fakeSystem{}
	o.System = f
	f.o = &o
	return o, f
}

func write(t *testing.T, path, s string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func request(t *testing.T, dataDir, v string, at time.Time) {
	t.Helper()
	if err := update.WriteJSON(update.Dir(dataDir), update.RequestFile, update.Request{Version: v, RequestedBy: "saile", RequestedAt: at}, nil); err != nil {
		t.Fatal(err)
	}
}

// stageRelease writes a release's binary, install tarball, the extra
// files (name, content pairs), SHA256SUMS and its signature by a key
// trusted for the test.
func stageRelease(t *testing.T, dir, v, binary string, extra ...string) {
	t.Helper()
	var tgz bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	for _, h := range []*tar.Header{{Name: "deploy/", Typeflag: tar.TypeDir, Mode: 0o755}, {Name: "deploy/install.sh", Typeflag: tar.TypeReg, Mode: 0o755, Size: 2}} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = tw.Write([]byte("#\n"))
	_ = tw.Close()
	_ = gz.Close()
	files := map[string][]byte{update.BinaryAsset("amd64"): []byte(binary), update.InstallAsset(v): tgz.Bytes()}
	for i := 0; i+1 < len(extra); i += 2 {
		files[extra[i]] = []byte(extra[i+1])
	}
	var sums strings.Builder
	for name, b := range files {
		write(t, filepath.Join(dir, name), string(b))
		h := sha256.Sum256(b)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(h[:]), name)
	}
	write(t, filepath.Join(dir, update.SumsAsset), sums.String())
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	update.TrustForTest(t, pub)
	write(t, filepath.Join(dir, update.SigAsset), update.Sign(key, []byte(sums.String())))
}

// resum rewrites the staged SHA256SUMS to match its files, as someone
// with the dock user's access could; its signature then no longer fits.
func resum(t *testing.T, dir, v string) {
	t.Helper()
	var sums strings.Builder
	for _, name := range []string{update.BinaryAsset("amd64"), update.InstallAsset(v)} {
		got, err := update.HashFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sums, "%s  %s\n", got, name)
	}
	write(t, filepath.Join(dir, update.SumsAsset), sums.String())
}

func result(t *testing.T, o Options) update.Result {
	t.Helper()
	var r update.Result
	if err := update.ReadJSON(update.Dir(o.DataDir), update.ResultFile, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRunUpdatesControlPlane(t *testing.T) {
	o, f := setup(t)
	res, ok, err := Run(context.Background(), o)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if res.Status != update.Succeeded || res.From != "v1.0.0" || res.Version != "v1.1.0" || res.RequestedBy != "saile" {
		t.Fatalf("result %+v", res)
	}
	// The backup comes first, while the daemon runs and holds changes.
	want := "backup,stop dock.service,install,healthy v1.1.0,notify"
	if got := strings.Join(f.calls, ","); got != want {
		t.Errorf("calls %s, want %s", got, want)
	}
	if b, _ := os.ReadFile(o.BinPath); string(b) != "dock v1.1.0" {
		t.Errorf("installed %q", b)
	}
	if !strings.HasPrefix(filepath.Base(res.Backup), "backup-v1.0.0-") {
		t.Errorf("backup %q", res.Backup)
	}
	if r := result(t, o); r.Status != update.Succeeded || !strings.Contains(r.Log, "==> dock binary") {
		t.Errorf("result file %+v", r)
	}
	dir := update.Dir(o.DataDir)
	if update.Exists(dir, update.RequestFile) || update.Exists(dir, update.ApplyingFile) {
		t.Error("the request is still there")
	}
	// Nothing more to do: the path unit may start it again.
	if _, ok, err := Run(context.Background(), o); ok || err != nil {
		t.Errorf("second run: %v, %v", ok, err)
	}
}

// A release's Dock Caddy goes to install.sh once it matches the sums; a
// release without one, or one whose control plane didn't send it, gets
// none.
func TestRunPassesDockCaddy(t *testing.T) {
	caddy := update.CaddyAsset("amd64")
	for name, c := range map[string]struct {
		extra  []string
		remove bool
		want   string
	}{
		"staged":         {extra: []string{caddy, "caddy"}, want: caddy},
		"not in release": {},
		"not sent":       {extra: []string{caddy, "caddy"}, remove: true},
	} {
		t.Run(name, func(t *testing.T) {
			o, f := setup(t)
			dir := update.ReleaseDir(o.DataDir, "v1.1.0")
			stageRelease(t, dir, "v1.1.0", "dock v1.1.0", c.extra...)
			if c.remove {
				_ = os.Remove(filepath.Join(dir, caddy))
			}
			if res, _, err := Run(context.Background(), o); err != nil || res.Status != update.Succeeded {
				t.Fatalf("%+v, %v", res, err)
			}
			if c.want == "" && f.caddy != "" || c.want != "" && filepath.Base(f.caddy) != c.want {
				t.Errorf("DOCK_CADDY = %q, want %q", f.caddy, c.want)
			}
		})
	}
	// One that doesn't match the sums stops the update.
	o, _ := setup(t)
	dir := update.ReleaseDir(o.DataDir, "v1.1.0")
	stageRelease(t, dir, "v1.1.0", "dock v1.1.0", caddy, "caddy")
	write(t, filepath.Join(dir, caddy), "tampered")
	if res, _, _ := Run(context.Background(), o); res.Status != update.Failed || !strings.Contains(res.Error, caddy) {
		t.Errorf("tampered caddy: %+v", res)
	}
}

func TestRunRollsBack(t *testing.T) {
	for name, fail := range map[string]func(*fakeSystem){
		"install.sh fails": func(f *fakeSystem) { f.install = errors.New("exit status 1") },
		"unhealthy":        func(f *fakeSystem) { f.unhealthy = "v1.1.0" },
	} {
		t.Run(name, func(t *testing.T) {
			o, f := setup(t)
			fail(f)
			res, _, err := Run(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != update.RolledBack || res.Error == "" {
				t.Fatalf("result %+v", res)
			}
			if f.install != nil && !strings.HasSuffix(res.Error, "==> dock binary") {
				t.Errorf("error %q; want install.sh's last line", res.Error)
			}
			if b, _ := os.ReadFile(o.BinPath); string(b) != "dock v1.0.0" {
				t.Errorf("binary after rollback %q", b)
			}
			if b, _ := os.ReadFile(filepath.Join(o.UnitDir, "dock.service")); string(b) != "old unit" {
				t.Errorf("unit after rollback %q", b)
			}
			calls := strings.Join(f.calls, ",")
			if !strings.Contains(calls, "daemon-reload,restore-db backup-v1.0.0-") || !strings.HasSuffix(calls, "start dock.service,healthy v1.0.0,notify") {
				t.Errorf("calls %s", calls)
			}
		})
	}
}

// An updater that is stopped (its unit's limit, a reboot) leaves dock as it
// was: running, on the old version, with its database.
func TestRunStoppedPutsDockBack(t *testing.T) {
	for at, want := range map[string]struct {
		status update.Status
		calls  string
	}{
		"stop":    {update.Failed, "backup,start dock.service,notify"},
		"install": {update.RolledBack, "daemon-reload,restore-db backup,start dock.service,healthy v1.0.0,notify"},
	} {
		t.Run(at, func(t *testing.T) {
			o, f := setup(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.stopUpdater, f.stopAt = cancel, at
			res, _, err := Run(ctx, o)
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != want.status {
				t.Errorf("result %+v, want %s", res, want.status)
			}
			if b, _ := os.ReadFile(o.BinPath); string(b) != "dock v1.0.0" {
				t.Errorf("binary %q", b)
			}
			calls := strings.ReplaceAll(strings.Join(f.calls, ","), filepath.Base(res.Backup), "backup")
			if !strings.HasSuffix(calls, want.calls) {
				t.Errorf("calls %s, want them to end %s", calls, want.calls)
			}
		})
	}
}

// A rollback that can't start dock, as during a reboot, put everything back
// and doesn't ask for a restore by hand.
func TestRunRollsBackWithoutAStart(t *testing.T) {
	o, f := setup(t)
	f.install, f.start = errors.New("no space"), errors.New("transaction is destructive")
	res, _, err := Run(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != update.Failed || !strings.Contains(res.Error, "dock v1.0.0 is back with its data, but it couldn't be started: transaction is destructive") || strings.Contains(res.Error, "by hand") {
		t.Errorf("result %+v", res)
	}
}

// At its limit install.sh ends with what it started: a download that hangs
// neither holds up the rollback nor runs on beside it.
func TestInstallEndsWithItsChildren(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "install.sh")
	write(t, script, "sleep 60 &\necho $! > "+dir+"/child\nwait\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var log bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- Host{}.Install(ctx, script, "", "", &log) }()
	var child int
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(dir, "child"))
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			child = n
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("install.sh didn't start its child")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a stopped install.sh succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("install.sh's child holds it up")
	}
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(child, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(child, syscall.SIGKILL)
			t.Fatal("install.sh's child runs on")
		}
	}
}

func TestRunRefusesBeforeChangingAnything(t *testing.T) {
	for name, spoil := range map[string]func(Options){
		"tampered binary": func(o Options) {
			write(t, filepath.Join(update.ReleaseDir(o.DataDir, "v1.1.0"), update.BinaryAsset("amd64")), "dock v6.6.6")
		},
		// The SHA256SUMS check alone would pass this one.
		"tampered install tarball and SHA256SUMS": func(o Options) {
			dir := update.ReleaseDir(o.DataDir, "v1.1.0")
			write(t, filepath.Join(dir, update.InstallAsset("v1.1.0")), "a root shell")
			resum(t, dir, "v1.1.0")
		},
		"unsigned": func(o Options) {
			_ = os.Remove(filepath.Join(update.ReleaseDir(o.DataDir, "v1.1.0"), update.SigAsset))
		},
		"stale request": func(o Options) { request(t, o.DataDir, "v1.1.0", time.Now().Add(-time.Hour)) },
		"downgrade":     func(o Options) { request(t, o.DataDir, "v0.9.0", time.Now()) },
		"symlinked binary": func(o Options) {
			bin := filepath.Join(update.ReleaseDir(o.DataDir, "v1.1.0"), update.BinaryAsset("amd64"))
			_ = os.Remove(bin)
			if err := os.Symlink(o.BinPath, bin); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			o, f := setup(t)
			spoil(o)
			res, _, err := Run(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != update.Failed {
				t.Fatalf("result %+v", res)
			}
			if signing := strings.Contains(name, "SHA256SUMS") || name == "unsigned"; signing && !strings.Contains(res.Error, update.SigAsset) && !strings.Contains(res.Error, "signed") {
				t.Errorf("error %q; want the signature refused", res.Error)
			}
			if got := strings.Join(f.calls, ","); got != "notify" {
				t.Errorf("calls %s; want nothing touched", got)
			}
			if b, _ := os.ReadFile(o.BinPath); string(b) != "dock v1.0.0" {
				t.Errorf("binary %q", b)
			}
		})
	}
}

func TestRunNodeSkipsBackup(t *testing.T) {
	o, f := setup(t)
	o.Node = true
	res, _, err := Run(context.Background(), o)
	if err != nil || res.Status != update.Succeeded {
		t.Fatal(res, err)
	}
	if got := strings.Join(f.calls, ","); got != "install,healthy v1.1.0" {
		t.Errorf("calls %s; a node has no database and nobody to notify", got)
	}
	if _, err := os.Stat(update.ReleaseDir(o.DataDir, "v1.1.0")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the node kept its staged release: %v", err)
	}
}
