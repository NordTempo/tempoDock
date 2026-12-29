package core

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cpbackup"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// waitControlPlaneBackup waits until the latest control plane backup
// finished and returns it.
func (h *harness) waitControlPlaneBackup() apitypes.ControlPlaneBackupRun {
	h.t.Helper()
	deadline := time.Now().Add(waitLimit)
	for {
		set, err := h.c.GetBackupSettings(h.ctx, testSystem, false)
		if err != nil {
			h.t.Fatal(err)
		}
		if l := set.ControlPlane.Latest; l != nil && l.Status != apitypes.BackupRunning {
			return *l
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("control plane backup still running: %+v", set.ControlPlane)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// writeKey puts a secrets key in the harness's data dir, as `dock serve`
// has one.
func (h *harness) writeKey() {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.opts.Config.DataDir, cpbackup.SecretKeyFile), bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// The control plane backs itself up into the repository: the archive
// streams into a restic job's stdin on its own server, the run is
// recorded, a failure raises an alert and the next success resolves it.
func TestControlPlaneBackup(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.writeKey()
	dev := h.user("dev@x", apitypes.ScopeDeploy)
	if _, err := h.c.RunControlPlaneBackup(h.ctx, dev); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("deploy user backed up the control plane: %v", err)
	}

	var archive bytes.Buffer
	var spec node.JobSpec
	h.rt.OnJob(func(s node.JobSpec) (node.JobResult, error) {
		if s.Stdin == nil {
			return node.JobResult{}, nil // the restic install job
		}
		spec = s
		if _, err := io.Copy(&archive, s.Stdin); err != nil {
			return node.JobResult{ExitCode: 130}, err
		}
		return node.JobResult{Output: resticOutput("cccc1111dddd", int64(archive.Len()), "cccc1111dddd")}, nil
	})
	run, err := h.c.RunControlPlaneBackup(h.ctx, testSystem)
	if err != nil || run.Status != apitypes.BackupRunning || run.Trigger != "manual" {
		t.Fatalf("run = %+v, %v", run, err)
	}
	done := h.waitControlPlaneBackup()
	if done.Status != apitypes.BackupSucceeded || done.Snapshot != "cccc1111dddd" || done.SizeBytes != int64(archive.Len()) || done.Repository != "local" {
		t.Fatalf("done = %+v", done)
	}
	if spec.Image != h.opts.Config.Backup.ResticImage || spec.Env["DOCK_TAG"] != restic.ControlPlaneTag ||
		!strings.Contains(spec.Script, "--stdin-filename "+restic.ControlPlaneFile) || !strings.HasPrefix(spec.Network, "dock_jobs_") {
		t.Errorf("job = %+v", spec)
	}
	names := map[string]bool{}
	tr := tar.NewReader(&archive)
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		names[hdr.Name] = true
	}
	for _, want := range []string{cpbackup.ManifestName, "data/" + cpbackup.DBFile, "data/" + cpbackup.SecretKeyFile} {
		if !names[want] {
			t.Errorf("the archive has no %s: %v", want, names)
		}
	}

	// A failed job is a failed run and an alert.
	h.rt.OnJob(func(s node.JobSpec) (node.JobResult, error) {
		if s.Stdin != nil {
			_, _ = io.Copy(io.Discard, s.Stdin)
		}
		return node.JobResult{ExitCode: 1, Output: "Fatal: unable to open repository\n"}, nil
	})
	if _, err := h.c.RunControlPlaneBackup(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	if done := h.waitControlPlaneBackup(); done.Status != apitypes.BackupFailed || !strings.Contains(done.Error, "unable to open repository") {
		t.Fatalf("failed run = %+v", done)
	}
	if !h.alertOpen(controlPlaneAlertKey) {
		t.Fatal("no alert for the failed control plane backup")
	}
	h.rt.OnJob(func(s node.JobSpec) (node.JobResult, error) {
		if s.Stdin != nil {
			_, _ = io.Copy(io.Discard, s.Stdin)
		}
		return node.JobResult{Output: resticOutput("eeee2222", 10)}, nil
	})
	if _, err := h.c.RunControlPlaneBackup(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	if done := h.waitControlPlaneBackup(); done.Status != apitypes.BackupSucceeded || h.alertOpen(controlPlaneAlertKey) {
		t.Fatalf("after a success: %+v, alert open %v", done, h.alertOpen(controlPlaneAlertKey))
	}
}

func (h *harness) alertOpen(key string) bool {
	_, ok := h.c.alerting.Open(key)
	return ok
}

// An archive that can't be written stops the job before restic sees the
// end of its input: the run fails with why, never with a snapshot.
func TestControlPlaneBackupArchiveFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t) // no secrets key in the data dir
	if _, err := h.c.RunControlPlaneBackup(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	done := h.waitControlPlaneBackup()
	if done.Status != apitypes.BackupFailed || !strings.Contains(done.Error, "write the control plane archive") || done.Snapshot != "" {
		t.Fatalf("done = %+v", done)
	}
}

// The control plane's backup is due daily at the install's hour, counted
// from the local server's creation, and runs on the scheduler.
func TestScheduledControlPlaneBackup(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.writeKey()
	h.rt.OnJob(func(s node.JobSpec) (node.JobResult, error) {
		if s.Stdin != nil {
			_, _ = io.Copy(io.Discard, s.Stdin)
		}
		return node.JobResult{Output: resticOutput("ffff3333", 10)}, nil
	})
	at, err := h.c.controlPlaneBackupDue(h.ctx)
	if err != nil || !at.After(time.Now()) || time.Until(at) > 25*time.Hour {
		t.Fatalf("new install: due %v, %v", at, err)
	}
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE servers SET created_at = ? WHERE local = 1", time.Now().UTC().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.restart()
	done := h.waitControlPlaneBackup()
	if done.Status != apitypes.BackupSucceeded || done.Trigger != "schedule" || done.CreatedBy != "system" {
		t.Fatalf("scheduled run = %+v", done)
	}
	if at, err := h.c.controlPlaneBackupDue(h.ctx); err != nil || !at.After(time.Now()) {
		t.Fatalf("after the scheduled run: due %v, %v", at, err)
	}
	// A manual run doesn't move the schedule.
	row, _ := h.store.GetControlPlaneBackup(h.ctx)
	if _, err := h.c.RunControlPlaneBackup(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	h.waitControlPlaneBackup()
	if again, _ := h.store.GetControlPlaneBackup(h.ctx); !again.ScheduledAt.Equal(*row.ScheduledAt) {
		t.Errorf("scheduled_at moved from %v to %v", row.ScheduledAt, again.ScheduledAt)
	}
}

// A control plane restored with --old-server-becomes-node: the old server
// keeps its environments, waits to join as a node under its name, and
// this server registers as the local one. The run that took the backup
// is dropped.
func TestAfterRestoreOldServerBecomesNode(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.nodes = newFakeNodes()
	h.restart()
	web := h.service("web", apitypes.CreateServiceRequest{})
	old, err := h.store.GetServer(h.ctx, h.c.localID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.StartControlPlaneBackup(h.ctx, store.StartControlPlaneBackupParams{
		Trigger: "schedule", Repository: "", CreatedBy: "system", StartedAt: now(), ScheduledAt: new(now()),
	}); err != nil {
		t.Fatal(err)
	}
	h.c.Close()

	name, err := AfterRestore(h.ctx, h.store, Restored{From: "a test backup", OldServerBecomesNode: true})
	if err != nil || name != old.Name {
		t.Fatalf("AfterRestore = %q, %v; want %q", name, err, old.Name)
	}
	if _, err := h.store.GetControlPlaneBackup(h.ctx); !store.IsNotFound(err) {
		t.Errorf("the running control plane backup is still there: %v", err)
	}
	h.c = h.start()
	if h.c.localID == old.ID || h.c.localName() != old.Name+"-2" {
		t.Fatalf("new local server = %d %s (old %d %s)", h.c.localID, h.c.localName(), old.ID, old.Name)
	}
	ss, err := h.c.serviceFor(h.ctx, testSystem, web, apitypes.ScopeRead, "testing")
	if err != nil || ss.env.ServerID != old.ID {
		t.Fatalf("environment moved: on server %d, %v", ss.env.ServerID, err)
	}
	srv, err := h.c.GetServer(h.ctx, testSystem, old.Name)
	if err != nil || srv.Server.Status != apitypes.ServerRevoked {
		t.Fatalf("old server = %+v, %v", srv.Server, err)
	}
	// It joins again under its name.
	if _, err := h.c.AddServer(h.ctx, testSystem, apitypes.AddServerRequest{Name: old.Name}); err != nil {
		t.Fatalf("add the old server back: %v", err)
	}
}

// Restored on one of its own nodes: the node becomes the local server with
// its environments and settings, and the old one waits to join again.
func TestAfterRestoreOnANode(t *testing.T) {
	t.Parallel()
	p := newPool(t, poolServer{"cp", true, true, 8}, poolServer{"vps", true, false, 4})
	old, err := p.store.GetServer(p.ctx, p.c.localID)
	if err != nil {
		t.Fatal(err)
	}
	vps := p.ids["vps"]
	const key = "sha256:4e0de"
	if _, err := p.store.DB.Exec("UPDATE servers SET key_fingerprint = ?, base_domain = 'apps.example.com', ingress = 'cloudflare_tunnel', public_ips = '[\"203.0.113.9\"]', tunnel_hostname = 'x.cfargotunnel.com', plain_http = 1 WHERE id = ?", key, vps); err != nil {
		t.Fatal(err)
	}
	p.c.Close()

	if _, err := AfterRestore(p.ctx, p.store, Restored{From: "a test backup", NodeKey: "sha256:other"}); err == nil {
		t.Fatal("a node the backup doesn't know was accepted")
	}
	if srv, err := p.store.GetLocalServer(p.ctx); err != nil || srv.ID != old.ID {
		t.Fatalf("a refused restore changed the local server: %+v, %v", srv, err)
	}
	name, err := AfterRestore(p.ctx, p.store, Restored{From: "a test backup", NodeKey: key})
	if err != nil || name != old.Name {
		t.Fatalf("AfterRestore = %q, %v; want %q", name, err, old.Name)
	}
	p.c = p.start()
	if p.c.localID != vps || p.c.localName() != "vps" {
		t.Fatalf("local server = %d %s, want vps", p.c.localID, p.c.localName())
	}
	srv, err := p.store.GetServer(p.ctx, vps)
	if err != nil || srv.KeyFingerprint != nil || srv.BaseDomain != "apps.example.com" {
		t.Errorf("the node's row = %+v, %v", srv, err)
	}
	if ing := p.c.ingressOf(srv); ing.mode != apitypes.IngressDirect || ing.tunnel == "x.cfargotunnel.com" {
		t.Errorf("ingress = %+v, want the config file's", ing)
	}
	if got, err := p.c.GetServer(p.ctx, testSystem, old.Name); err != nil || got.Server.Status != apitypes.ServerRevoked || got.Server.Local {
		t.Errorf("old server = %+v, %v", got.Server, err)
	}
	if err := p.c.RemoveServer(p.ctx, testSystem, old.Name); err != nil {
		t.Errorf("remove the old, empty server: %v", err)
	}
}

// Restored in the old server's place, the local server stays as it was.
func TestAfterRestoreReplaces(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	old, err := h.store.GetServer(h.ctx, h.c.localID)
	if err != nil {
		t.Fatal(err)
	}
	h.c.Close()
	if name, err := AfterRestore(h.ctx, h.store, Restored{From: "a test backup"}); err != nil || name != "" {
		t.Fatalf("AfterRestore = %q, %v", name, err)
	}
	h.c = h.start()
	if h.c.localID != old.ID {
		t.Fatalf("local server %d, want %d", h.c.localID, old.ID)
	}
}

// The analytics store (its database and replays) is in the control
// plane's backup, and a control plane restored from it fills its new,
// empty store from it once the store runs.
func TestControlPlaneBackupHasTheAnalyticsStore(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.writeKey()
	h.rt.AppendSpool(pageview(1), pageview(2))
	if err := h.c.EnableAnalytics(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the events in the store", func() bool { return storeEvents(h) == 2 })
	var archive bytes.Buffer
	h.rt.OnJob(func(s node.JobSpec) (node.JobResult, error) {
		if s.Stdin == nil {
			return node.JobResult{}, nil
		}
		if _, err := io.Copy(&archive, s.Stdin); err != nil {
			return node.JobResult{ExitCode: 130}, err
		}
		return node.JobResult{Output: resticOutput("cccc1111dddd", int64(archive.Len()), "cccc1111dddd")}, nil
	})
	if _, err := h.c.RunControlPlaneBackup(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	if done := h.waitControlPlaneBackup(); done.Status != apitypes.BackupSucceeded {
		t.Fatalf("done = %+v", done)
	}
	files := map[string][]byte{}
	tr := tar.NewReader(&archive)
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		if strings.HasPrefix(hdr.Name, "data/analytics/restore.") {
			files[hdr.Name], _ = io.ReadAll(tr)
		}
	}
	if len(files["data/"+cpbackup.AnalyticsFile]) == 0 || !strings.Contains(string(files["data/"+cpbackup.AnalyticsInfoFile]), `"events":2`) {
		t.Fatalf("the archive's analytics: %q", files["data/"+cpbackup.AnalyticsInfoFile])
	}

	// A new control plane with the archive's files in its data dir.
	h2 := newHarness(t)
	for name, b := range files {
		dst := filepath.Join(h2.opts.Config.DataDir, strings.TrimPrefix(name, "data/"))
		_ = os.MkdirAll(filepath.Dir(dst), 0o700)
		if err := os.WriteFile(dst, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := h2.c.EnableAnalytics(h2.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the new store filled from the backup", func() bool { return storeEvents(h2) == 2 })
	// The snapshot goes once the store reports it took it, which can be
	// after its events are readable.
	eventually(t, "the backup's snapshot removed", func() bool {
		_, err := os.Stat(filepath.Join(h2.opts.Config.DataDir, cpbackup.AnalyticsFile))
		return os.IsNotExist(err)
	})
}

// storeBackup is an analytics store's snapshot with events, as a control
// plane's backup holds it.
func storeBackup(t *testing.T, events ...[]byte) []byte {
	t.Helper()
	h := newHarness(t)
	h.rt.AppendSpool(events...)
	if err := h.c.EnableAnalytics(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the events in the store", func() bool { return storeEvents(h) == len(events) })
	r, _, _, err := h.c.analyticsSnapshot(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// placeStoreBackup writes the files a restored control plane finds in its
// data dir: data, said to be bytes long with events in it.
func (h *harness) placeStoreBackup(data []byte, bytes int, events int64) (path string) {
	h.t.Helper()
	path = filepath.Join(h.opts.Config.DataDir, cpbackup.AnalyticsFile)
	info := fmt.Sprintf(`{"bytes":%d,"events":%d}`, bytes, events)
	for name, b := range map[string][]byte{path: data, filepath.Join(h.opts.Config.DataDir, cpbackup.AnalyticsInfoFile): []byte(info)} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, b, 0o600)); err != nil {
			h.t.Fatal(err)
		}
	}
	return path
}

// A store that didn't take the backup's analytics keeps waiting for them:
// nothing else goes in, a restart doesn't drop them, and a later try fills
// the store.
func TestStoreBackupSurvivesAFailedRestore(t *testing.T) {
	t.Parallel()
	data := storeBackup(t, pageview(1), pageview(2))
	h := newHarness(t)
	path := h.placeStoreBackup(data[:len(data)/2], len(data), 2)
	info := h.c.storeBackupInfoPath()
	if err := os.Remove(info); err != nil {
		t.Fatal(err)
	}
	// The spool still has the two events that are in the backup.
	h.rt.AppendSpool(pageview(1), pageview(2), pageview(3))
	if err := h.c.EnableAnalytics(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the status to say what is missing", func() bool {
		st, err := h.c.AnalyticsStatus(h.ctx, testSystem)
		return err == nil && !st.Starting && strings.Contains(st.Error, info+" is missing")
	})
	h.placeStoreBackup(data[:len(data)/2], len(data), 2)
	h.c.ensureAnalyticsStore(h.c.localID)
	failed := func(what string) {
		t.Helper()
		eventually(t, what, func() bool {
			st, err := h.c.AnalyticsStatus(h.ctx, testSystem)
			return err == nil && !st.Starting && strings.Contains(st.Error, path)
		})
	}
	failed("the restore to fail")
	h.c.ensureAnalyticsStore(h.c.localID)
	failed("the restore to fail again")
	if n := storeEvents(h); n != 0 {
		t.Fatalf("%d events went into the store before the backup's", n)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the backup's analytics: %v", err)
	}

	h.placeStoreBackup(data, len(data), 2)
	h.c.analytics.mu.Lock()
	h.c.analytics.endedAt = now().Add(-time.Hour)
	h.c.analytics.mu.Unlock()
	h.c.retryStores()
	eventually(t, "the backup's events and the new one", func() bool { return storeEvents(h) == 3 })
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the backup's analytics are still there: %v", err)
	}
}

// A store that already holds other events can't take the backup's, however
// many it has: they stay on disk, the status says so, and new events go on.
func TestStoreBackupStaysWhenTheStoreHasEvents(t *testing.T) {
	t.Parallel()
	data := storeBackup(t, pageview(1), pageview(2))
	for name, own := range map[string][][]byte{
		"fewer": {pageview(3)},
		"more":  {pageview(3), pageview(4), pageview(5)},
	} {
		steps := []bool{false, true}
		if name == "more" {
			steps = []bool{true}
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.rt.AppendSpool(own...)
			if err := h.c.EnableAnalytics(h.ctx, testSystem); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the store's own events", func() bool { return storeEvents(h) == len(own) })
			waitStoreStarted(t, h.c, h.c.localName())
			path := h.placeStoreBackup(data, len(data), 2)
			h.c.ensureAnalyticsStore(h.c.localID)
			eventually(t, "the status to name the file", func() bool {
				st, err := h.c.AnalyticsStatus(h.ctx, testSystem)
				return err == nil && !st.Starting && strings.Contains(st.Error, path)
			})
			if _, err := os.Stat(path); err != nil {
				t.Errorf("the backup's analytics: %v", err)
			}
			h.rt.AppendSpool(pageview(6))
			eventually(t, "the next event", func() bool { return storeEvents(h) == len(own)+1 })

			// Only removing the store's data takes them along, also when
			// analytics is off already.
			for _, remove := range steps {
				if _, err := h.c.SetAnalytics(h.ctx, testSystem, apitypes.AnalyticsSwitch{RemoveData: remove}); err != nil {
					t.Fatal(err)
				}
				for _, file := range []string{path, h.c.storeBackupInfoPath()} {
					if _, err := os.Stat(file); os.IsNotExist(err) != remove {
						t.Errorf("off, removing the data %t: %s: %v", remove, file, err)
					}
				}
			}
		})
	}
}

// Removing a backup's analytics that can't be read goes on without them.
func TestStoreBackupRemovedByHand(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := h.placeStoreBackup([]byte("damaged"), 100, 2)
	h.rt.AppendSpool(pageview(1))
	if err := h.c.EnableAnalytics(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the status to say how to go on", func() bool {
		st, err := h.c.AnalyticsStatus(h.ctx, testSystem)
		return err == nil && !st.Starting && strings.Contains(st.Error, "remove "+path)
	})
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	h.c.analytics.mu.Lock()
	h.c.analytics.endedAt = now().Add(-time.Hour)
	h.c.analytics.mu.Unlock()
	h.c.retryStores()
	eventually(t, "the new event", func() bool { return storeEvents(h) == 1 })
	if st, err := h.c.AnalyticsStatus(h.ctx, testSystem); err != nil || st.Error != "" {
		t.Errorf("status %q, %v", st.Error, err)
	}
}
