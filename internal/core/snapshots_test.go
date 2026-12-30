package core

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// snapshotJobs answers snapshot jobs as the real script would: a size for
// a copy, nothing for a restore or delete. fail, when set, answers a
// job instead (nil: as usual).
func (h *harness) snapshotJobs(fail func(node.JobSpec) *node.JobResult) {
	h.rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if fail != nil {
			if res := fail(spec); res != nil {
				return *res, nil
			}
		}
		if spec.Script == snapshotScript {
			return node.JobResult{Output: "dock-snapshot: size 2048\n"}, nil
		}
		return node.JobResult{}, nil
	})
}

// snapshot takes a snapshot of ref and waits for it to finish.
func (h *harness) snapshot(ref ServiceRef) apitypes.Snapshot {
	h.t.Helper()
	var s apitypes.Snapshot
	h.untilFree(func() (err error) {
		s, err = h.c.CreateSnapshot(h.ctx, testSystem, ref, apitypes.CreateSnapshotRequest{Note: "test"})
		return err
	})
	return h.waitSnapshot(ref, s.ID)
}

// restoreSnapshot starts restoring snapshot id of ref.
func (h *harness) restoreSnapshot(ref ServiceRef, id int64, req apitypes.RestoreSnapshotRequest) apitypes.SnapshotRestoreResult {
	h.t.Helper()
	var res apitypes.SnapshotRestoreResult
	h.untilFree(func() (err error) {
		res, err = h.c.RestoreSnapshot(h.ctx, testSystem, ref, id, req)
		return err
	})
	return res
}

// untilFree runs fn until the service it acts on is free: the backup
// scheduler runs a new stateful service's overdue backup at once, which
// holds the service for a moment.
func (h *harness) untilFree(fn func() error) {
	h.t.Helper()
	eventually(h.t, "the service to be free", func() bool {
		err := fn()
		if err != nil && CodeOf(err) != apitypes.CodeConflict {
			h.t.Fatal(err)
		}
		return err == nil
	})
}

// waitSnapshot waits until snapshot id of ref finished.
func (h *harness) waitSnapshot(ref ServiceRef, id int64) apitypes.Snapshot {
	h.t.Helper()
	var got apitypes.Snapshot
	eventually(h.t, "snapshot "+strconv.FormatInt(id, 10), func() bool {
		list, err := h.c.ServiceSnapshots(h.ctx, testSystem, ref)
		if err != nil {
			h.t.Fatal(err)
		}
		for _, s := range list.Snapshots {
			if s.ID == id && s.Status != apitypes.SnapshotRunning {
				got = s
				return true
			}
		}
		return false
	})
	return got
}

// waitRestore waits until restore id of ref finished.
func (h *harness) waitRestore(ref ServiceRef, id int64) apitypes.SnapshotRestore {
	h.t.Helper()
	var got apitypes.SnapshotRestore
	eventually(h.t, "restore "+strconv.FormatInt(id, 10), func() bool {
		list, err := h.c.ServiceSnapshots(h.ctx, testSystem, ref)
		if err != nil {
			h.t.Fatal(err)
		}
		for _, r := range list.Restores {
			if r.ID == id && r.Status != apitypes.BackupRunning {
				got = r
				return true
			}
		}
		return false
	})
	return got
}

// volumeService creates a service with one volume, deployed.
func (h *harness) volumeService(name string) ServiceRef {
	h.t.Helper()
	ref := h.service(name, apitypes.CreateServiceRequest{Port: 8080})
	if _, err := h.c.AddVolume(h.ctx, testSystem, ref, apitypes.AddVolumeRequest{Name: "files", MountPath: "/files"}); err != nil {
		h.t.Fatal(err)
	}
	h.deploy(ref, "app:1")
	return ref
}

func TestSnapshotPausesTheServiceForTheCopy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	ctr := h.ctr(db, 1)
	var during node.ContainerState
	var spec node.JobSpec
	h.rt.OnJob(func(s node.JobSpec) (node.JobResult, error) {
		if s.Script != snapshotScript {
			return node.JobResult{}, nil
		}
		spec = s
		if len(s.Pause) == 1 {
			ct, err := h.rt.Inspect(h.ctx, s.Pause[0])
			if err != nil {
				return node.JobResult{}, err
			}
			during = ct.State
		}
		return node.JobResult{Output: "dock-snapshot: size 2048\n"}, nil
	})

	s := h.snapshot(db)
	if s.Status != apitypes.SnapshotReady || s.SizeBytes != 2<<20 || s.Trigger != apitypes.SnapshotManual || s.Note != "test" ||
		!slices.Equal(s.Volumes, []string{"data"}) || s.Server == "" {
		t.Fatalf("snapshot = %+v", s)
	}
	if during != node.StatePaused {
		t.Errorf("container was %q during the copy, want paused", during)
	}
	if got := h.rt.Running(); !slices.Contains(got, ctr) {
		t.Errorf("running after = %v, want %s again", got, ctr)
	}
	ss, _ := h.c.serviceFor(h.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	switch {
	case spec.Image != h.c.cfg.Backup.ResticImage:
		t.Errorf("image = %q", spec.Image)
	case spec.Env["SNAPSHOT"] != strconv.FormatInt(s.ID, 10) || spec.Env["VOLUMES"] != "data":
		t.Errorf("env = %v", spec.Env)
	case !slices.Contains(spec.Mounts, node.Mount{Volume: ss.public().DockerName("data"), Path: "/volumes/data", ReadOnly: true}) ||
		!slices.Contains(spec.Mounts, node.Mount{Volume: h.c.snapshotVolume(), Path: snapshotsPath}):
		t.Errorf("mounts = %+v", spec.Mounts)
	}
	// The snapshot reads as ready just before its audit event is written.
	eventually(t, "the snapshot.created audit event", func() bool {
		evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "snapshot.created"})
		return err == nil && len(evs) == 1
	})

	// Read scope lists, but doesn't take one.
	reader := h.token(testSystem, apitypes.CreateTokenRequest{Name: "r", Scope: apitypes.ScopeRead})
	if _, err := h.c.ServiceSnapshots(h.ctx, reader, db); err != nil {
		t.Errorf("read: %v", err)
	}
	if _, err := h.c.CreateSnapshot(h.ctx, reader, db, apitypes.CreateSnapshotRequest{}); CodeOf(err) != apitypes.CodeForbidden {
		t.Errorf("create with read scope: %v", err)
	}
	// Nothing to snapshot without a volume.
	web := h.service("web", apitypes.CreateServiceRequest{})
	if _, err := h.c.CreateSnapshot(h.ctx, testSystem, web, apitypes.CreateSnapshotRequest{}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("no volume: %v", err)
	}
}

func TestSnapshotRefusedWithoutRoom(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	app := h.volumeService("app")
	h.snapshotJobs(func(s node.JobSpec) *node.JobResult {
		if s.Script == snapshotScript {
			return &node.JobResult{ExitCode: 3, Output: "dock-snapshot: no-room 4096 2048 10240\n"}
		}
		return nil
	})
	s := h.snapshot(app)
	if s.Status != apitypes.SnapshotFailed || !strings.Contains(s.Error, "not enough disk") || !strings.Contains(s.Error, "4.0 MB") {
		t.Fatalf("snapshot = %+v", s)
	}
	// A failed snapshot keeps its job's output for View log.
	if log, err := h.c.SnapshotLog(h.ctx, testSystem, app, s.ID); err != nil || !strings.Contains(log.Output, "no-room 4096") {
		t.Fatalf("log = %+v, %v", log, err)
	}
}

func TestSnapshotRetentionKeepsTheNewest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// Set before the daemon reads it (the scheduler prunes by age).
	h.opts.Config.Backup.SnapshotKeep, h.opts.Config.Backup.SnapshotDays = 2, 1
	h.restart()
	app := h.volumeService("app")
	var mu sync.Mutex
	var deletedJobs []string
	deleted := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(deletedJobs)
	}
	h.snapshotJobs(func(s node.JobSpec) *node.JobResult {
		if s.Script == snapshotDeleteScript {
			mu.Lock()
			deletedJobs = append(deletedJobs, s.Env["SNAPSHOTS"])
			mu.Unlock()
		}
		return nil
	})
	a, b, c := h.snapshot(app), h.snapshot(app), h.snapshot(app)
	// Retention runs right after the newest is ready.
	var ids []int64
	eventually(t, "retention", func() bool {
		list, err := h.c.ServiceSnapshots(h.ctx, testSystem, app)
		if err != nil {
			t.Fatal(err)
		}
		ids = ids[:0]
		for _, s := range list.Snapshots {
			ids = append(ids, s.ID)
		}
		return slices.Equal(ids, []int64{c.ID, b.ID})
	})
	if !slices.Equal(deleted(), []string{strconv.FormatInt(a.ID, 10)}) {
		t.Fatalf("kept %v, deleted %v", ids, deleted())
	}

	// Age: a snapshot past the limit goes on the scheduler's next pass.
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE volume_snapshots SET started_at = ? WHERE id = ?", time.Now().Add(-48*time.Hour), b.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the expired snapshot to go", func() bool {
		h.c.pruneExpiredSnapshots(h.ctx)
		_, err := h.store.GetSnapshot(h.ctx, b.ID)
		return store.IsNotFound(err)
	})

	// Deleting one by hand removes its files first.
	h.untilFree(func() error { return h.c.DeleteSnapshot(h.ctx, testSystem, app, c.ID) })
	if d := deleted(); d[len(d)-1] != strconv.FormatInt(c.ID, 10) {
		t.Errorf("deleted = %v", d)
	}
	if err := h.c.DeleteSnapshot(h.ctx, testSystem, app, c.ID); CodeOf(err) != apitypes.CodeNotFound {
		t.Errorf("delete again: %v", err)
	}
}

func TestSnapshotRestoreIntoNewService(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snapshotJobs(nil)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	pw := h.revealed(db)["POSTGRES_PASSWORD"]
	src := h.serviceID(db)
	if err := h.store.AddSensitiveColumn(h.ctx, store.AddSensitiveColumnParams{ServiceID: src, SchemaName: "public", TableName: "users", ColumnName: "email"}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.AddSensitiveKey(h.ctx, store.AddSensitiveKeyParams{ServiceID: src, Pattern: "session:*"}); err != nil {
		t.Fatal(err)
	}
	s := h.snapshot(db)

	res := h.restoreSnapshot(db, s.ID, apitypes.RestoreSnapshotRequest{})
	name := "db-restored"
	if res.Service == nil || res.Service.Name != name || res.Restore.InPlace {
		t.Fatalf("result = %+v", res)
	}
	r := h.waitRestore(db, res.Restore.ID)
	if r.Status != apitypes.BackupSucceeded || r.To != name || r.Snapshot != s.ID {
		t.Fatalf("restore = %+v", r)
	}
	to := ServiceRef{db.Project, db.Environment, name}
	vars := h.revealed(to)
	if vars["POSTGRES_PASSWORD"] != pw || !strings.Contains(vars["DATABASE_URL"], "@"+name+":5432") {
		t.Errorf("new service's variables = %v; the data files need the snapshot's password", vars)
	}
	// The copy holds the same data: masking holds on it too.
	cols, _ := h.store.ListSensitiveColumns(h.ctx, h.serviceID(to))
	keys, _ := h.store.ListSensitiveKeys(h.ctx, h.serviceID(to))
	if len(cols) != 1 || cols[0].ColumnName != "email" || !slices.Equal(keys, []string{"session:*"}) {
		t.Errorf("the copy's sensitive columns %+v and keys %v, want the source's", cols, keys)
	}
	// The volume was filled before the new service's first container.
	ops := h.rt.Ops()
	fill := slices.IndexFunc(ops, func(op string) bool { return strings.Contains(op, "_restore_snapshot") })
	if start := indexOf(ops, "start "+h.ctr(to, 1)); fill < 0 || start < fill {
		t.Errorf("fill at %d, start at %d: %v", fill, start, ops)
	}
	if h.status(db, 1) != apitypes.ReleaseActive {
		t.Error("the source service was touched")
	}
}

// A value built from the service's name, like libSQL's URL, names the
// copy rather than the source.
func TestSnapshotRestoreRenamesNamedValues(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snapshotJobs(nil)
	db := h.templateDB("db", apitypes.TemplateLibSQL)
	token := h.revealed(db)["LIBSQL_AUTH_TOKEN"]
	res := h.restoreSnapshot(db, h.snapshot(db).ID, apitypes.RestoreSnapshotRequest{})
	if r := h.waitRestore(db, res.Restore.ID); r.Status != apitypes.BackupSucceeded {
		t.Fatalf("restore = %+v", r)
	}
	vars := h.revealed(ServiceRef{db.Project, db.Environment, "db-restored"})
	if vars["LIBSQL_URL"] != "http://db-restored:8080" || vars["LIBSQL_AUTH_TOKEN"] != token {
		t.Errorf("the copy's variables = %v", vars)
	}
}

// proposeChange stores a pending changeset for ref's data.
func proposeChange(t *testing.T, c *Core, ref ServiceRef) store.Changeset {
	t.Helper()
	ss, err := c.loadService(t.Context(), 1, ref)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := c.store.CreateChangeset(t.Context(), store.CreateChangesetParams{
		ServiceID: ss.svc.ID, Author: "dev", AuthorKind: "user", Changes: "[]", CreatedAt: now(), ExpiresAt: now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func readProposal(t *testing.T, c *Core, cs store.Changeset) store.Changeset {
	t.Helper()
	cs, err := c.store.GetChangeset(t.Context(), store.GetChangesetParams{ID: cs.ID, ServiceID: cs.ServiceID})
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestSnapshotRestoreInPlace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snapshotJobs(nil)
	app := h.volumeService("app")
	s := h.snapshot(app)

	// A service that isn't a template database restores in place only.
	if _, err := h.c.RestoreSnapshot(h.ctx, testSystem, app, s.ID, apitypes.RestoreSnapshotRequest{}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("restore into new: %v", err)
	}

	// While the copy runs, deploys wait, and changes proposed against the
	// data it replaces can't be approved anymore.
	proposed, elsewhere := proposeChange(t, h.c, app), proposeChange(t, h.c, h.volumeService("other"))
	id := proposed.ServiceID
	if _, err := h.c.store.UpsertDataAccess(h.ctx, store.UpsertDataAccessParams{
		ServiceID: id, Engine: "postgres", ReaderSecret: []byte("r"), WriterSecret: []byte("w"), SetUpAt: now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.c.store.SetDataGrantsSyncedHash(h.ctx, store.SetDataGrantsSyncedHashParams{ServiceID: id, GrantsSyncedHash: "before"}); err != nil {
		t.Fatal(err)
	}
	copying, release := make(chan struct{}), make(chan struct{})
	h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
		if spec.Script == snapshotRestoreScript {
			close(copying)
			<-release
		}
		return nil
	})
	res := h.restoreSnapshot(app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
	<-copying
	if _, err := h.c.Restart(h.ctx, testSystem, app); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("deploy during an in-place restore: %v", err)
	}
	if cs := readProposal(t, h.c, proposed); cs.Status != "expired" || cs.DecidedAt == nil || !strings.Contains(cs.Reason, "propose the change again") {
		t.Errorf("a change proposed before the restore = %+v", cs)
	}
	if cs := readProposal(t, h.c, elsewhere); cs.Status != "pending" {
		t.Errorf("another service's proposed change = %+v", cs)
	}
	// The snapshot can hold the panel's roles as they were: they are synced
	// again before anyone reads through them.
	if acc, err := h.c.store.GetDataAccess(h.ctx, id); err != nil || acc.GrantsSyncedHash != "" {
		t.Errorf("the panel's roles count as synced with the data before the restore: %+v, %v", acc, err)
	}
	close(release)
	r := h.waitRestore(app, res.Restore.ID)
	if r.Status != apitypes.BackupSucceeded || !r.InPlace || r.Safety == 0 {
		t.Fatalf("restore = %+v", r)
	}
	safety := h.waitSnapshot(app, r.Safety)
	if safety.Status != apitypes.SnapshotReady || safety.Trigger != apitypes.SnapshotBeforeRestore || safety.PausedMS != 0 {
		t.Errorf("safety snapshot = %+v", safety)
	}
	// Stopped, then the safety copy, then the restore, then started again.
	ops := h.rt.Ops()
	ctr := h.ctr(app, 1)
	stop := indexOf(ops, "stop "+ctr)
	restore := slices.IndexFunc(ops, func(op string) bool { return strings.Contains(op, "_restore_snapshot") })
	start := slices.IndexFunc(ops[max(restore, 0):], func(op string) bool { return op == "start "+ctr })
	if stop < 0 || restore < stop || start < 0 {
		t.Errorf("ops = %v", ops)
	}
	if !slices.Contains(h.rt.Running(), ctr) {
		t.Errorf("running = %v", h.rt.Running())
	}
}

func TestSnapshotRestoreInPlacePutsTheDataBackOnFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snapshotJobs(nil)
	app := h.volumeService("app")
	s := h.snapshot(app)
	var restored []string
	h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
		if spec.Script != snapshotRestoreScript {
			return nil
		}
		restored = append(restored, spec.Env["SNAPSHOT"])
		if len(restored) == 1 {
			return &node.JobResult{ExitCode: 1, Output: "cp: write error: No space left on device"}
		}
		return nil
	})
	res := h.restoreSnapshot(app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
	r := h.waitRestore(app, res.Restore.ID)
	if r.Status != apitypes.BackupFailed || !strings.Contains(r.Error, "put back") {
		t.Fatalf("restore = %+v", r)
	}
	if !slices.Equal(restored, []string{strconv.FormatInt(s.ID, 10), strconv.FormatInt(r.Safety, 10)}) {
		t.Errorf("restored %v, want the snapshot then the safety copy", restored)
	}
	if !slices.Contains(h.rt.Running(), h.ctr(app, 1)) {
		t.Error("the service wasn't started again")
	}
}

// Dock killed during an in-place restore: the next one starts the service
// again as it was. After a kill during the copy it puts the data back from
// the safety snapshot first, and nothing starts the service before that.
func TestSnapshotRestoreInterruptedByCrash(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		script string
		puts   bool // the data back
		says   string
	}{
		"during the safety snapshot": {script: snapshotScript, says: "before the restore replaced anything"},
		"during the copy":            {script: snapshotRestoreScript, puts: true, says: "is put back"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.snapshotJobs(nil)
			app := h.volumeService("app")
			s := h.snapshot(app)
			ss, err := h.c.loadService(h.ctx, 1, app)
			if err != nil {
				t.Fatal(err)
			}
			cutOff, stuck := make(chan struct{}), make(chan struct{})
			h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
				if spec.Script == tc.script {
					close(cutOff)
					<-stuck // the daemon dies first
				}
				return nil
			})
			res := h.restoreSnapshot(app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
			<-cutOff
			putting, put := make(chan string, 1), make(chan struct{})
			h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
				if spec.Script == snapshotRestoreScript {
					putting <- spec.Env["SNAPSHOT"]
					<-put
				}
				return nil
			})
			h.crash()
			// Before the dead daemon's Close (cleanups run last first), which
			// waits for its job.
			t.Cleanup(func() { close(stuck) })
			if r := h.waitRestore(app, res.Restore.ID); r.Status != apitypes.BackupFailed || !strings.Contains(r.Error, tc.says) {
				t.Errorf("restore = %+v, want it to say %q", r, tc.says)
			}
			if tc.puts {
				if got, want := <-putting, strconv.FormatInt(res.Restore.Safety, 10); got != want {
					t.Errorf("put back snapshot %s, want %s, the data it replaced", got, want)
				}
				if _, err := h.c.Restart(h.ctx, testSystem, app); CodeOf(err) != apitypes.CodeConflict {
					t.Errorf("a restart on half-replaced data: %v", err)
				}
				if ctrs := h.ctrsOf(ss); len(ctrs) != 0 {
					t.Fatalf("app runs on half-replaced data: %+v", ctrs)
				}
			}
			close(put)
			h.until("app to run again", func() bool { return len(h.ctrsOf(ss)) == 1 })
			// Another restart finds nothing left to put back.
			h.untilFree(func() error {
				if h.c.claims.Busy(ss.svc.ID) {
					return conflict("busy")
				}
				return nil
			})
			h.crash()
			if left, err := h.c.store.ListVolumeReplacements(h.ctx); err != nil || len(left) != 0 || len(putting) != 0 {
				t.Errorf("left after it settled: %+v %v, and %d more copies", left, err, len(putting))
			}
		})
	}
}

// A restore whose server drops off half-way puts the data back once the
// server is there again, and starts the service unless it was archived.
func TestSnapshotRestoreWaitsForItsServer(t *testing.T) {
	t.Parallel()
	for _, archived := range []bool{false, true} {
		t.Run(fmt.Sprintf("archived=%v", archived), func(t *testing.T) {
			t.Parallel()
			p := newPool(t, poolServer{name: "local", nonProd: true, memGiB: 8}, poolServer{name: "homelab", prod: true, memGiB: 8})
			rt := p.rts[p.ids["homelab"]]
			var copied []string
			rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
				switch spec.Script {
				case snapshotScript:
					return node.JobResult{Output: "dock-snapshot: size 2048\n"}, nil
				case snapshotRestoreScript:
					copied = append(copied, spec.Env["SNAPSHOT"])
					if len(copied) == 1 {
						p.setOffline("homelab", true)
						return node.JobResult{}, remote.ErrOffline
					}
				}
				return node.JobResult{}, nil
			})
			app := p.volumeService("app")
			s := p.snapshot(app)
			res := p.restoreSnapshot(app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
			p.until("the server to drop off", func() bool { return p.nodes.State(p.ids["homelab"]).Status == remote.StatusOffline })
			ctr := p.ctr(app, 1)
			ss, err := p.c.loadService(p.ctx, 1, app)
			if err != nil {
				t.Fatal(err)
			}
			if archived {
				if _, err := p.c.ArchiveService(p.ctx, testSystem, app); err != nil {
					t.Fatal(err)
				}
			}
			p.setOffline("homelab", false)
			p.until("the restore to end", func() bool {
				rs, err := p.c.store.ListServiceSnapshotRestores(p.ctx, store.ListServiceSnapshotRestoresParams{ServiceID: ss.svc.ID, Limit: 1})
				return err == nil && len(rs) == 1 && rs[0].Status == string(apitypes.BackupFailed) && strings.Contains(rs[0].Error, "was put back")
			})
			if want := []string{strconv.FormatInt(s.ID, 10), strconv.FormatInt(res.Restore.Safety, 10)}; !slices.Equal(copied, want) {
				t.Errorf("copied %v, want %v", copied, want)
			}
			if runs := slices.Contains(rt.Running(), ctr); runs == archived {
				t.Errorf("app runs: %v", runs)
			}
		})
	}
}

// After a restore that half replaced the data and couldn't put it back, one
// that fails early or is cut off leaves the service stopped.
func TestSnapshotRestoreNeverStartsHalfReplacedData(t *testing.T) {
	t.Parallel()
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprintf("crash=%v", crash), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.snapshotJobs(nil)
			app := h.volumeService("app")
			s := h.snapshot(app)
			ss, err := h.c.loadService(h.ctx, 1, app)
			if err != nil {
				t.Fatal(err)
			}
			h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
				if spec.Script == snapshotRestoreScript {
					return &node.JobResult{ExitCode: 1, Output: "cp: No space left on device"}
				}
				return nil
			})
			res := h.restoreSnapshot(app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
			if r := h.waitRestore(app, res.Restore.ID); !strings.Contains(r.Error, "stays stopped") {
				t.Fatalf("restore = %+v", r)
			}
			first := res.Restore.Safety
			cutOff, stuck := make(chan struct{}), make(chan struct{})
			h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
				if spec.Script == snapshotScript && crash {
					close(cutOff)
					<-stuck // the daemon dies first
				}
				if spec.Script == snapshotScript {
					return &node.JobResult{ExitCode: 1, Output: "not enough disk"}
				}
				return nil
			})
			h.untilFree(func() (err error) {
				res, err = h.c.RestoreSnapshot(h.ctx, testSystem, app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
				return err
			})
			if crash {
				<-cutOff
				h.snapshotJobs(nil)
				h.crash()
				t.Cleanup(func() { close(stuck) })
			}
			h.waitRestore(app, res.Restore.ID)
			if ctrs := h.ctrsOf(ss); len(ctrs) != 0 {
				t.Fatalf("app runs on half-replaced data: %+v", ctrs)
			}
			h.snapshotJobs(nil)
			h.untilFree(func() (err error) {
				res, err = h.c.RestoreSnapshot(h.ctx, testSystem, app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
				return err
			})
			if r := h.waitRestore(app, res.Restore.ID); r.Status != apitypes.BackupSucceeded || len(h.ctrsOf(ss)) != 1 {
				t.Errorf("restore = %+v, containers %+v", r, h.ctrsOf(ss))
			}
			// The first restore's safety snapshot loses its mark too, so it is
			// never put over what the service writes from now on.
			jobs := h.rt.Jobs()
			i := slices.IndexFunc(jobs, func(j node.JobSpec) bool { return j.Script == snapshotReplacedScript })
			if i < 0 || !slices.Contains(strings.Fields(jobs[i].Env["SNAPSHOTS"]), strconv.FormatInt(first, 10)) {
				t.Errorf("snapshot %d still says its data is being replaced", first)
			}
		})
	}
}

// The snapshot a failed restore says to restore outlives retention, by
// count and by age, however often it is tried, until a restore in place
// succeeds, and then for as many days as a new one. It is the one of the
// data as it was: what later tries take holds half-replaced data, unless
// the service ran since.
func TestRetentionLeavesTheSnapshotToRestore(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"copy failed", "cut off", "stopped"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.opts.Config.Backup.SnapshotKeep, h.opts.Config.Backup.SnapshotDays = 2, 1
			h.restart()
			h.snapshotJobs(nil)
			app := h.volumeService("app")
			ss, err := h.c.loadService(h.ctx, 1, app)
			if err != nil {
				t.Fatal(err)
			}
			restore := func(id int64) apitypes.SnapshotRestore {
				t.Helper()
				return h.waitRestore(app, h.restoreSnapshot(app, id, apitypes.RestoreSnapshotRequest{InPlace: true}).Restore.ID)
			}
			age := func(id int64) {
				t.Helper()
				h.exec("UPDATE volume_snapshots SET started_at = ? WHERE id = ?", time.Now().Add(-48*time.Hour), id)
				h.untilFree(func() error {
					if h.c.claims.Busy(ss.svc.ID) {
						return conflict("busy")
					}
					return nil
				})
				h.c.pruneExpiredSnapshots(h.ctx)
			}
			left := func() (ids []int64) {
				t.Helper()
				list, err := h.c.ServiceSnapshots(h.ctx, testSystem, app)
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range list.Snapshots {
					ids = append(ids, s.ID)
				}
				return ids
			}

			freed := func(ids ...int64) {
				t.Helper()
				for _, id := range ids {
					age(id)
				}
				if l := left(); slices.ContainsFunc(ids, func(id int64) bool { return !slices.Contains(l, id) }) {
					t.Fatalf("snapshots %v left right after the restore, want %v there", l, ids)
				}
				h.exec("UPDATE volume_snapshots SET released_at = ? WHERE released_at IS NOT NULL", time.Now().Add(-48*time.Hour))
				eventually(t, fmt.Sprintf("snapshots %v to go days after the restore", ids), func() bool {
					h.c.pruneExpiredSnapshots(h.ctx)
					l := left()
					return !slices.ContainsFunc(ids, func(id int64) bool { return slices.Contains(l, id) })
				})
			}

			s := h.snapshot(app)
			cutOff, stuck := make(chan struct{}), make(chan struct{})
			failing := func(spec node.JobSpec) *node.JobResult {
				if spec.Script == snapshotRestoreScript {
					return &node.JobResult{ExitCode: 1, Output: "cp: I/O error"}
				}
				return nil
			}
			var whole int64
			if name == "cut off" {
				h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
					if spec.Script == snapshotRestoreScript {
						close(cutOff)
						<-stuck // the daemon dies first
					}
					return nil
				})
				whole = h.restoreSnapshot(app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true}).Restore.Safety
				<-cutOff
				h.snapshotJobs(failing)
				h.crash()
				t.Cleanup(func() { close(stuck) })
				h.until("the put-back to fail", func() bool {
					evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "snapshot.restore_failed"})
					return err == nil && slices.ContainsFunc(evs, func(e apitypes.AuditEvent) bool {
						return strings.Contains(e.Summary, fmt.Sprintf("restore snapshot %d in place; it is kept until", whole))
					})
				})
			} else {
				h.snapshotJobs(failing)
				whole = restore(s.ID).Safety
			}

			namesWhole := func(r apitypes.SnapshotRestore) {
				t.Helper()
				if r.Safety != whole || !strings.Contains(r.Error, fmt.Sprintf("restore snapshot %d in place again; it is kept until", whole)) {
					t.Fatalf("a try that failed names snapshot %d and says %q, want snapshot %d", r.Safety, r.Error, whole)
				}
			}
			if name == "stopped" {
				if _, err := h.c.StopService(h.ctx, testSystem, app); err != nil {
					t.Fatal(err)
				}
			}
			age(whole)
			for range 4 {
				namesWhole(restore(whole))
			}
			h.until("the other snapshots to be pruned", func() bool { return len(left()) == 3 })
			age(whole)
			if ids := left(); !slices.Contains(ids, whole) {
				t.Fatalf("snapshots %v left, without %d", ids, whole)
			}

			// A start that fails writes nothing, and data that goes back is
			// what the first failure left.
			h.rt.FailStart(errors.New("no space left on device"))
			start := h.c.Restart
			if name == "stopped" {
				start = h.c.StartService
			}
			rel, err := start(h.ctx, testSystem, app)
			if err != nil {
				t.Fatal(err)
			}
			h.waitStatus(app, rel.Number, apitypes.ReleaseFailed)
			var copies atomic.Int64
			h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
				if spec.Script == snapshotRestoreScript && copies.Add(1) > 1 {
					return nil
				}
				return failing(spec)
			})
			namesWhole(restore(whole))
			if name != "stopped" {
				// The copy works, and only the start fails.
				h.snapshotJobs(nil)
				if r := restore(whole); r.Status != apitypes.BackupFailed || r.Safety != whole {
					t.Fatalf("a restore that couldn't start the service = %+v, want it to name snapshot %d", r, whole)
				}
			}
			h.snapshotJobs(failing)
			h.rt.FailStart(nil)

			// A start or a command writes the volumes, so the next failure's
			// snapshot counts too, with or without a container by then.
			if name == "stopped" {
				_, err = h.runCmd(testSystem, app, apitypes.RunCommandRequest{Command: "bin/repair", Volumes: apitypes.VolumesWrite, NoSnapshot: true})
			} else {
				rel, err = h.c.Restart(h.ctx, testSystem, app)
				h.waitStatus(app, rel.Number, apitypes.ReleaseActive)
			}
			if err != nil {
				t.Fatal(err)
			}
			h.until("the service to be free", func() bool { return !h.c.claims.Busy(ss.svc.ID) })
			if err := h.c.removeReleaseContainers(h.ctx, ss, 0, keepData); err != nil {
				t.Fatal(err)
			}
			r := restore(whole)
			if !strings.Contains(r.Error, fmt.Sprintf("restore snapshot %d in place again; snapshots %d, %d are kept", r.Safety, whole, r.Safety)) {
				t.Fatalf("a restore over data in use says %q, want it to name snapshot %d", r.Error, r.Safety)
			}
			age(r.Safety)
			if ids := left(); !slices.Contains(ids, whole) || !slices.Contains(ids, r.Safety) {
				t.Fatalf("snapshots %v left, want %d and %d there", ids, whole, r.Safety)
			}

			// A restore of some of its volumes leaves the others as they were.
			h.snapshotJobs(nil)
			h.exec("UPDATE volume_snapshots SET volumes = volumes || ' more' WHERE id = ?", whole)
			if s = h.snapshot(app); restore(s.ID).Status != apitypes.BackupSucceeded {
				t.Fatal("the restore of one volume failed")
			}
			freed(r.Safety)
			if ids := left(); !slices.Contains(ids, whole) {
				t.Fatalf("snapshots %v left, without %d", ids, whole)
			}
			h.exec("UPDATE volume_snapshots SET volumes = ? WHERE id = ?", strings.Join(s.Volumes, " "), whole)
			last := restore(s.ID)
			if last.Status != apitypes.BackupSucceeded {
				t.Fatalf("restore = %+v", last)
			}
			freed(whole, last.Safety)
		})
	}
}

// Dock's database can be older than the volumes, such as after an update
// that was rolled back. A restore it still has as running had ended when
// the service has a container, is being deployed, or when the snapshot on
// the server says so, and its data stays.
func TestCutRestoreOfAnOlderDatabaseKeepsTheData(t *testing.T) {
	t.Parallel()
	for _, since := range []string{"running", "stopped", "deploying"} {
		t.Run(since, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.snapshotJobs(nil)
			app := h.volumeService("app")
			s := h.snapshot(app)
			ss, err := h.c.loadService(h.ctx, 1, app)
			if err != nil {
				t.Fatal(err)
			}
			switch since {
			case "stopped":
				if err := h.c.retire(h.ctx, ss, h.releaseID(app, 1)); err != nil {
					t.Fatal(err)
				}
			case "deploying":
				release := h.rt.HoldHealthChecks()
				t.Cleanup(release)
				if _, err := h.c.Restart(h.ctx, testSystem, app); err != nil {
					t.Fatal(err)
				}
				h.until("the deploy to be under way", func() bool { return slices.Contains(h.rt.Running(), h.ctr(app, 2)) })
			}
			var copied atomic.Bool
			h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
				if spec.Script != snapshotRestoreScript {
					return nil
				}
				if since == "stopped" && spec.Env["REPLACING"] != "" {
					return &node.JobResult{Output: replacedLine}
				}
				copied.Store(true)
				return nil
			})
			if err := h.c.store.StartVolumeReplacement(h.ctx, store.StartVolumeReplacementParams{ServiceID: ss.svc.ID, SafetyID: s.ID, Ran: true}); err != nil {
				t.Fatal(err)
			}
			h.crash()
			h.until("app to run", func() bool { return !h.c.claims.Busy(ss.svc.ID) && len(h.ctrsOf(ss)) == 1 })
			if copied.Load() {
				t.Error("newer data was replaced")
			}
			if evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "snapshot.restored"}); err != nil || len(evs) != 0 {
				t.Errorf("said to be put back: %+v %v", evs, err)
			}
		})
	}
}

// Nothing is replaced while Dock couldn't save that the safety snapshot is
// there: after a crash it would take half-replaced data for whole.
func TestSnapshotRestoreNeedsItsSafetySnapshotSaved(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snapshotJobs(nil)
	app := h.volumeService("app")
	s := h.snapshot(app)
	if _, err := h.store.DB.ExecContext(h.ctx, "CREATE TRIGGER full BEFORE UPDATE ON volume_snapshots WHEN NEW.status = 'ready' BEGIN SELECT RAISE(FAIL, 'disk full'); END"); err != nil {
		t.Fatal(err)
	}
	res := h.restoreSnapshot(app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
	if r := h.waitRestore(app, res.Restore.ID); r.Status != apitypes.BackupFailed || !strings.Contains(r.Error, "nothing was restored") {
		t.Errorf("restore = %+v", r)
	}
	if slices.ContainsFunc(h.rt.Jobs(), func(j node.JobSpec) bool { return j.Script == snapshotRestoreScript }) {
		t.Error("the data was replaced")
	}
}

// Dock doesn't start while it can't lock a service whose data may be half
// replaced: unlocked, the service could be started on it.
func TestCutRestoreThatCannotBeLockedStopsTheStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snapshotJobs(nil)
	app := h.volumeService("app")
	s := h.snapshot(app)
	if err := h.c.store.StartVolumeReplacement(h.ctx, store.StartVolumeReplacementParams{ServiceID: h.serviceID(app), SafetyID: s.ID, Ran: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.ExecContext(h.ctx, "ALTER TABLE environment_moves RENAME TO unreadable"); err != nil {
		t.Fatal(err)
	}
	if err := h.c.findCutRestores(h.ctx); err == nil {
		t.Error("started with the service unlocked")
	}
}

// A service whose start was still due when a restore began starts again
// when that restore fails before it replaced anything.
func TestSnapshotRestoreKeepsAStartThatWasDue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snapshotJobs(nil)
	app := h.volumeService("app")
	s := h.snapshot(app)
	ss, err := h.c.loadService(h.ctx, 1, app)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.c.retire(h.ctx, ss, h.releaseID(app, 1)); err != nil {
		t.Fatal(err)
	}
	h.c.ensureLater(h.ctx, ss.svc.ID)
	h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
		if spec.Script == snapshotScript {
			return &node.JobResult{ExitCode: 1, Output: "not enough disk"}
		}
		return nil
	})
	res := h.restoreSnapshot(app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
	if r := h.waitRestore(app, res.Restore.ID); r.Status != apitypes.BackupFailed || len(h.ctrsOf(ss)) != 1 {
		t.Errorf("restore = %+v, containers %+v", r, h.ctrsOf(ss))
	}
}

// SnapshotBefore waits for a backup, snapshot or restore holding the
// service instead of failing the action it guards.
func TestSnapshotBeforeWaitsForTheService(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snapshotJobs(nil)
	app := h.volumeService("app")
	ss, _ := h.c.serviceFor(h.ctx, testSystem, app, apitypes.ScopeRead, "testing")
	h.untilFree(func() error {
		if !h.c.claims.Claim(ss.svc.ID) {
			return conflict("busy")
		}
		return nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := h.c.SnapshotBefore(h.ctx, testSystem, ss, apitypes.SnapshotBeforeRun, "")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("returned while the service was held: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	h.c.claims.Release(ss.svc.ID)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A snapshot or in-place restore reads as finished only once it holds the
// service no more, so whoever waits for it (the CLI, MCP) may restore or
// delete the moment it does. Each step acts as soon as it reads the
// outcome, without a pause in between.
func TestSnapshotFinishedFreesTheService(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snapshotJobs(nil)
	app := h.volumeService("app")
	finished := func(done func(apitypes.ServiceSnapshots) bool) {
		t.Helper()
		for deadline := time.Now().Add(waitLimit); ; {
			list, err := h.c.ServiceSnapshots(h.ctx, testSystem, app)
			if err != nil {
				t.Fatal(err)
			}
			if done(list) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("still running: %+v", list)
			}
		}
	}
	for range 5 {
		var s apitypes.Snapshot
		h.untilFree(func() (err error) { // the overdue first backup may hold it
			s, err = h.c.CreateSnapshot(h.ctx, testSystem, app, apitypes.CreateSnapshotRequest{})
			return err
		})
		finished(func(l apitypes.ServiceSnapshots) bool {
			return slices.ContainsFunc(l.Snapshots, func(x apitypes.Snapshot) bool { return x.ID == s.ID && x.Status == apitypes.SnapshotReady })
		})
		res, err := h.c.RestoreSnapshot(h.ctx, testSystem, app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
		if err != nil {
			t.Fatalf("restore once the snapshot reads ready: %v", err)
		}
		finished(func(l apitypes.ServiceSnapshots) bool {
			return slices.ContainsFunc(l.Restores, func(r apitypes.SnapshotRestore) bool {
				return r.ID == res.Restore.ID && r.Status == apitypes.BackupSucceeded
			})
		})
		if err := h.c.DeleteSnapshot(h.ctx, testSystem, app, s.ID); err != nil {
			t.Fatalf("delete once the restore reads done: %v", err)
		}
	}
}

// An in-place restore starts the service again without a leftover
// container of a deploy a restart cut short next to it: on a remote
// server that container waits for the reconnect procedure, which may
// come later. Found by TestPropertyMovesAndDrains.
func TestSnapshotRestoreInPlaceRemovesLeftovers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snapshotJobs(nil)
	app := h.volumeService("app")
	s := h.snapshot(app)
	h.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("not ready") })
	h.deploy(app, "app:broken")
	h.rt.FailHealthCheck(nil)
	ss, err := h.c.serviceFor(h.ctx, testSystem, app, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := h.store.GetReleaseByNumber(h.ctx, store.GetReleaseByNumberParams{ServiceID: ss.svc.ID, Number: 2})
	if err != nil {
		t.Fatal(err)
	}
	h.rt.AddContainer(node.Container{ID: "left", Name: h.ctr(app, 2), Labels: h.c.labels(ss, r2.ID), State: node.StateRunning})

	res := h.restoreSnapshot(app, s.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
	if r := h.waitRestore(app, res.Restore.ID); r.Status != apitypes.BackupSucceeded {
		t.Fatalf("restore = %+v", r)
	}
	if got := h.rt.Running(); !slices.Equal(got, []string{h.ctr(app, 1)}) {
		t.Errorf("running = %v", got)
	}
	// Gone before anything copies the volumes, not only once it's done.
	ops := h.rt.Ops()
	removed := -1 // the last removal by that name: the failed deploy's comes first
	for i, op := range ops {
		if op == "remove "+h.ctr(app, 2) {
			removed = i
		}
	}
	copied := slices.IndexFunc(ops, func(op string) bool { return strings.Contains(op, "_restore_") })
	if removed < 0 || copied < 0 || removed > copied {
		t.Errorf("the leftover went at %d, the restore copied at %d: %q", removed, copied, ops)
	}
}
