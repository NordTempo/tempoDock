package core

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"strconv"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/pitr"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/walarchive"
)

// testS3Secret is the fake bucket's secret key, distinct enough to find
// wherever it leaks.
const testS3Secret = "pitr-s3-secret-0123456789"

// offBoxBackups points the backups at a storage connection (a fake
// bucket), as `dock backup move` leaves them.
func (h *harness) offBoxBackups() {
	h.t.Helper()
	h.offBoxBackupsAt(fakeS3(h.t))
}

// offBoxBackupsAt is offBoxBackups with the bucket "images" at endpoint.
func (h *harness) offBoxBackupsAt(endpoint string) {
	h.t.Helper()
	if _, err := h.c.AddStorage(h.ctx, testSystem, apitypes.CreateStorageRequest{Name: "bucket", Endpoint: endpoint, Bucket: "images", AccessKeyID: "pitr-access-key", SecretAccessKey: testS3Secret}); err != nil {
		h.t.Fatal(err)
	}
	conn, err := h.c.store.GetStorageConnection(h.ctx, "bucket")
	if err != nil {
		h.t.Fatal(err)
	}
	set, err := h.c.backupSettings(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.c.repoOf(h.ctx, set); err != nil { // the password
		h.t.Fatal(err)
	}
	if set, err = h.c.store.GetBackupSettings(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	set.StorageID, set.StoragePath = &conn.ID, "dock-backups"
	if _, err := h.c.store.UpsertBackupSettings(h.ctx, upsertParams(set)); err != nil {
		h.t.Fatal(err)
	}
}

// baseJobs answers base backup jobs like the dock binary and restic would,
// counting them; other jobs succeed quietly.
func (h *harness) baseJobs() *int {
	n := new(int)
	var kept []string
	h.rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if !strings.Contains(spec.Name, "_base") {
			return node.JobResult{}, nil
		}
		*n++
		base := walarchive.Base{Start: "000000010000000000000003", SegmentBytes: walarchive.DefaultSegmentBytes, Consistent: time.Now()}
		kept = append(kept, "base0000snap"+strings.Repeat("0", *n)) // retention keeps the earlier ones
		return node.JobResult{Output: resticOutput(kept[len(kept)-1], 4096, kept...) + base.String() + "\n"}, nil
	})
	return n
}

func init() { pitr.OffRetryDelay = time.Millisecond }

func setPITR(on bool, days int) apitypes.SetPITRRequest {
	return apitypes.SetPITRRequest{Enabled: &on, Days: &days}
}

// TestPITROnOff: turning point-in-time restore on starts the archiver,
// restarts the database with the archive settings (in its container, not
// its start command) and takes the first base backup; off removes them.
func TestPITROnOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	bases := h.baseJobs()

	org := Actor{Kind: "token", OrgID: 1, Name: "admin", Scope: apitypes.ScopeAdmin}
	if _, err := h.c.SetPITR(h.ctx, org, db, setPITR(true, 7)); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("an org admin turned it on: %v", err)
	}
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err == nil || !strings.Contains(err.Error(), "storage connection") {
		t.Fatalf("on with local backups: %v", err)
	}
	h.offBoxBackups()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 99)); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("99 days: %v", err)
	}
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	if rel := h.wait(db, 2); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("restart release: %s (%s)", rel.Status, rel.Error)
	}
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	side, ok := h.rt.Sidecars()[pitr.ArchiverName(ss.public())]
	if !ok {
		t.Fatal("no archiver")
	}
	if !slices.Equal(side.Aliases, []string{pitr.ArchiverHost(ss.svc.ID)}) || !side.Mounts[0].ReadOnly ||
		!strings.Contains(side.Env["DOCK_WAL_PREFIX"], "dock-backups/dock-wal/s") || side.Image != dbtemplates.JobImage(ss.svc) || side.Health == nil {
		t.Fatalf("archiver = %+v", side)
	}
	spec, _ := h.rt.Spec(h.ctr(db, 2))
	if !strings.Contains(spec.Cmd, "'archive_command=/.dock-probe wal-push "+pitr.ArchiverHost(ss.svc.ID)+":8432 %p %f'") ||
		!strings.Contains(spec.Cmd, "'wal_recycle=off'") || spec.Health == nil {
		t.Fatalf("container command = %s", spec.Cmd)
	}
	if strings.Contains(ss.svc.StartCommand, "archive") {
		t.Fatalf("the start command changed: %s", ss.svc.StartCommand)
	}
	for _, k := range walarchive.Secrets {
		if _, ok := spec.Env[k]; ok {
			t.Fatalf("the database's container has %s", k)
		}
	}
	h.until("the first base backup", func() bool {
		b, err := h.c.ServiceBackups(h.ctx, testSystem, db)
		return err == nil && b.PITR != nil && b.PITR.BaseBackups == 1
	})
	if *bases != 1 {
		b, _ := h.c.ServiceBackups(h.ctx, testSystem, db)
		for _, r := range b.Runs {
			t.Logf("run %d %s %s %s %s %s", r.ID, r.Operation, r.Kind, r.Trigger, r.Status, r.CreatedBy)
		}
		t.Fatalf("%d base backups", *bases)
	}

	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(false, 7)); err != nil {
		t.Fatal(err)
	}
	if rel := h.wait(db, 3); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 3: %s", rel.Status)
	}
	// It outlives the old container, which archives its last segment as
	// it stops, and goes once the restart is live.
	h.until("the archiver is removed", func() bool {
		_, ok := h.rt.Sidecars()[pitr.ArchiverName(ss.public())]
		return !ok
	})
	if spec, _ := h.rt.Spec(h.ctr(db, 3)); strings.Contains(spec.Cmd, "archive") {
		t.Fatalf("archiving after off: %s", spec.Cmd)
	}
	// What follows an earlier release going active may get here only now:
	// it starts no archiver again.
	if _, on, err := h.c.pitr.KeepArchiver(h.ctx, ss.public()); on || err != nil {
		t.Fatalf("keeping the archiver after off: %v, %v", on, err)
	}
	if _, ok := h.rt.Sidecars()[pitr.ArchiverName(ss.public())]; ok {
		t.Fatal("a late start brought the archiver back")
	}
}

// TestPITRWindowAcrossOffAndOn: turned off, the window still ends where
// the archive does (read from the bucket, there is no archiver to ask);
// turned on again, the window is two ranges with the gap between them,
// a time in the gap is refused naming them, and a time before it still
// restores. The ended range is read from the bucket once; "latest" is
// where the newest archive ends.
func TestPITRWindowAcrossOffAndOn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.baseJobs()
	var keys atomic.Pointer[[]string] // the bucket's objects
	keys.Store(&[]string{})
	var mu sync.Mutex
	lists := map[string]int{} // the bucket's listings, by prefix
	listedBut := func(prefix string) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for p, k := range lists {
			if p != prefix {
				n += k
			}
		}
		return n
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lists[r.URL.Query().Get("prefix")]++
		mu.Unlock()
		_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`)
		for _, k := range *keys.Load() {
			if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
				_, _ = io.WriteString(w, `<Contents><Key>`+k+`</Key><Size>1</Size></Contents>`)
			}
		}
		_, _ = io.WriteString(w, `</ListBucketResult>`)
	}))
	t.Cleanup(srv.Close)
	h.offBoxBackupsAt(srv.URL)
	window := func() *apitypes.PITR {
		t.Helper()
		b, err := h.c.ServiceBackups(h.ctx, testSystem, db)
		if err != nil || b.PITR == nil {
			t.Fatalf("backups: %+v, %v", b.PITR, err)
		}
		return b.PITR
	}
	turn := func(on bool, release int64, bases int) {
		t.Helper()
		if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(on, 7)); err != nil {
			t.Fatal(err)
		}
		if rel := h.wait(db, release); rel.Status != apitypes.ReleaseActive {
			t.Fatalf("release %d: %s (%s)", release, rel.Status, rel.Error)
		}
		h.until("the base backup", func() bool { return window().BaseBackups == bases })
	}
	turn(true, 2, 1)
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	bases, err := h.c.store.ListPITRBases(h.ctx, ss.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := h.c.pitr.Config(h.ctx, ss.svc.ID, bases[0].WalGeneration)
	if err != nil {
		t.Fatal(err)
	}
	// One segment archived a moment after the base backup, then off.
	end := bases[0].ConsistentAt.Add(time.Millisecond).Truncate(time.Millisecond)
	gap := end.Add(time.Millisecond)
	keys.Store(&[]string{walarchive.Key(cfg.Prefix, bases[0].WalStart, end)})
	turn(false, 3, 1)
	if w := window(); w.Through == nil || !w.Through.Equal(end) || w.UsedBy == nil {
		t.Fatalf("the window while off: through %v, want %v; used by %v", w.Through, end, w.UsedBy)
	}
	for !time.Now().After(gap.Add(time.Millisecond)) { // the next base backup is after the gap's time
		time.Sleep(time.Millisecond)
	}
	turn(true, 4, 2)
	if bases, err = h.c.store.ListPITRBases(h.ctx, ss.svc.ID); err != nil || len(bases) != 2 {
		t.Fatalf("base backups: %d, %v", len(bases), err)
	}
	// The new generation's archiver says where it ends.
	end2 := bases[1].ConsistentAt.Add(time.Millisecond).Truncate(time.Millisecond)
	status := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(walarchive.Status{Healthy: true, Through: &end2})
	}))
	t.Cleanup(status.Close)
	h.rt.DialTo(strings.TrimPrefix(status.URL, "http://"))
	w := window()
	if len(w.Ranges) != 2 || !w.Ranges[0].From.Equal(*bases[0].ConsistentAt) || !w.Ranges[0].Through.Equal(end) ||
		!w.Ranges[1].From.Equal(*bases[1].ConsistentAt) || !w.Ranges[1].Through.Equal(end2) {
		t.Fatalf("ranges = %+v, want %v to %v and %v to %v", w.Ranges, bases[0].ConsistentAt, end, bases[1].ConsistentAt, end2)
	}
	if !w.From.Equal(w.Ranges[0].From) || !w.Through.Equal(end2) {
		t.Fatalf("outer bounds = %v to %v", w.From, w.Through)
	}
	// The ended generation was listed once; the page costs no listing now
	// (the WAL pruning after a base backup lists the whole service).
	pruning := walarchive.ServicePrefix("dock-backups", ss.svc.ID)
	before := listedBut(pruning)
	window()
	if n := listedBut(pruning) - before; n != 0 {
		t.Fatalf("%d bucket listings for a window that was read before", n)
	}
	_, err = h.c.pitr.PlanFor(h.ctx, ss.public(), gap)
	if err == nil || !strings.Contains(err.Error(), "wasn't archived from "+end.UTC().Format(time.RFC3339)) ||
		!strings.Contains(err.Error(), "it restores from "+bases[0].ConsistentAt.UTC().Format(time.RFC3339)+" to "+end.UTC().Format(time.RFC3339)+" and from ") {
		t.Fatalf("a time in the gap: %v", err)
	}
	if plan, err := h.c.pitr.PlanFor(h.ctx, ss.public(), end); err != nil || plan.Base.ID != bases[0].ID {
		t.Fatalf("a time before the gap: base %d, %v", plan.Base.ID, err)
	}

	// Latest: nothing archived past the newest base backup yet refuses;
	// then it is where that archive ends.
	if _, err := h.c.pitr.Latest(h.ctx, ss.public()); err == nil || !strings.Contains(err.Error(), "try again in a minute") {
		t.Fatalf("latest with nothing archived: %v", err)
	}
	cfg2, err := h.c.pitr.Config(h.ctx, ss.svc.ID, bases[1].WalGeneration)
	if err != nil {
		t.Fatal(err)
	}
	keys.Store(&[]string{walarchive.Key(cfg.Prefix, bases[0].WalStart, end), walarchive.Key(cfg2.Prefix, bases[1].WalStart, end2)})
	if at, err := h.c.pitr.Latest(h.ctx, ss.public()); err != nil || !at.Equal(end2) {
		t.Fatalf("latest = %v, %v; want %v", at, err, end2)
	}
	if _, err := h.c.RestoreLatest(h.ctx, testSystem, db, apitypes.RestoreBackupRequest{ToLatest: true, ToTime: &end}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("latest and a time: %v", err)
	}

	// The storage down: a refusal that says so, not an internal error.
	srv.Close()
	if _, err := h.c.pitr.PlanFor(h.ctx, ss.public(), end); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "can't be read (connection refused)") {
		t.Fatalf("with the storage down: %v", err)
	}
	if _, err := h.c.pitr.Latest(h.ctx, ss.public()); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "can't be read (connection refused)") {
		t.Fatalf("latest with the storage down: %v", err)
	}
}

// TestPITRArchiveWithTwoHistories: a WAL file archived twice with different
// contents opens an alert, since nothing restores from such an archive;
// a new archive resolves it, and so does turning point-in-time restore off.
func TestPITRArchiveWithTwoHistories(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.baseJobs()
	var keys atomic.Pointer[[]string]
	keys.Store(&[]string{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`)
		for _, k := range *keys.Load() {
			_, _ = io.WriteString(w, `<Contents><Key>`+k+`</Key><Size>1</Size></Contents>`)
		}
		_, _ = io.WriteString(w, `</ListBucketResult>`)
	}))
	t.Cleanup(srv.Close)
	h.offBoxBackupsAt(srv.URL)
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	h.wait(db, 2)
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	var bases []store.Backup
	h.until("the base backup", func() bool {
		bases, err = h.c.store.ListPITRBases(h.ctx, ss.svc.ID)
		return err == nil && len(bases) == 1 && bases[0].WalStart != ""
	})
	h.untilNoFirstBase(ss)
	cfg, err := h.c.pitr.Config(h.ctx, ss.svc.ID, bases[0].WalGeneration)
	if err != nil {
		t.Fatal(err)
	}
	archivedTwice := func(file string) {
		now := time.Now()
		keys.Store(&[]string{walarchive.Key(cfg.Prefix, file, now), walarchive.Key(cfg.Prefix, file, now.Add(time.Minute))})
		h.c.pitr.PruneWAL(h.ctx, ss.public())
	}
	key := pitr.TwiceKey(ss.public())

	archivedTwice("000000010000000000000004")
	if a := h.openAlert(key, true); !strings.Contains(a.Message, "000000010000000000000004") {
		t.Fatalf("the alert says %q", a.Message)
	}
	archivedTwice("000000010000000000000002") // before the base backup, so deleted
	h.openAlert(key, false)

	archivedTwice("000000010000000000000004")
	h.openAlert(key, true)
	if err := h.c.pitr.Renew(h.ctx, ss.public()); err != nil {
		t.Fatal(err)
	}
	h.openAlert(key, false)

	pr, err := h.c.store.GetPITR(h.ctx, ss.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err = h.c.pitr.Config(h.ctx, ss.svc.ID, pr.Generation); err != nil {
		t.Fatal(err)
	}
	archivedTwice("000000010000000000000004")
	h.openAlert(key, true)
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(false, 7)); err != nil {
		t.Fatal(err)
	}
	h.wait(db, 3)
	h.openAlert(key, false)
}

// TestPITROffRestartFails: a turn-off whose restart release fails never
// leaves a database archiving without its archiver. With the old
// container still running it stays on, archiver and all, and the audit
// log says so; with the old container stopped (its last segment handed
// over) the turn-off stands, and the old release comes back without
// archiving.
func TestPITROffRestartFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped bool
	}{{"the old container still runs", false}, {"the old container stopped", true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			db := h.templateDB("db", apitypes.TemplatePostgres)
			h.baseJobs()
			h.offBoxBackups()
			if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
				t.Fatal(err)
			}
			if rel := h.wait(db, 2); rel.Status != apitypes.ReleaseActive {
				t.Fatalf("release 2: %s (%s)", rel.Status, rel.Error)
			}
			ss, err := h.c.loadService(h.ctx, 1, db)
			if err != nil {
				t.Fatal(err)
			}
			if tc.stopped {
				h.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("not ready") })
			} else {
				h.rt.FailStop(errors.New("docker is busy"))
			}
			if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(false, 7)); err != nil {
				t.Fatal(err)
			}
			if rel := h.wait(db, 3); rel.Status != apitypes.ReleaseFailed {
				t.Fatalf("release 3: %s", rel.Status)
			}
			h.rt.FailHealthCheck(nil)
			h.rt.FailStop(nil)
			row, err := h.c.store.GetPITR(h.ctx, ss.svc.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, archiver := h.rt.Sidecars()[pitr.ArchiverName(ss.public())]
			spec, _ := h.rt.Spec(h.ctr(db, 2))
			archives := strings.Contains(spec.Cmd, "archive_mode=on")
			b, err := h.c.ServiceBackups(h.ctx, testSystem, db)
			if err != nil {
				t.Fatal(err)
			}
			// Whatever the outcome, the four agree: the row, what new
			// containers get, the archiver, and the running container.
			want := !tc.stopped
			if row.Enabled != want || h.c.pitr.On(ss.svc.ID) != want || archiver != want || archives != want || b.PITR.Enabled != want || h.c.pitr.Leaving(ss.svc.ID) {
				t.Fatalf("row on %v, containers archive %v, archiver %v, release 2 archives %v, page on %v, leaving %v; want all %v and not leaving",
					row.Enabled, h.c.pitr.On(ss.svc.ID), archiver, archives, b.PITR.Enabled, h.c.pitr.Leaving(ss.svc.ID), want)
			}
			evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "backup.pitr"})
			if err != nil {
				t.Fatal(err)
			}
			said := slices.ContainsFunc(evs, func(e apitypes.AuditEvent) bool { return strings.Contains(e.Summary, "stays on: release 3") })
			if said != want {
				t.Fatalf("audit says it stays on: %v, want %v", said, want)
			}
		})
	}
}

// TestPITROnWhileTheOffRestartRuns: a turn-on refused because the restart
// that turns point-in-time restore off still deploys changes nothing:
// the turn-off finishes, and nothing says the database archives.
func TestPITROnWhileTheOffRestartRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	bases := h.baseJobs()
	h.offBoxBackups()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	if rel := h.wait(db, 2); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 2: %s (%s)", rel.Status, rel.Error)
	}
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	h.until("the first base backup", func() bool {
		row, err := h.c.store.ListPITRBases(h.ctx, ss.svc.ID)
		return err == nil && len(row) == 1
	})

	release := h.rt.HoldHealthChecks()
	defer release()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(false, 7)); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(db, 3, apitypes.ReleaseHealthChecking)
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); CodeOf(err) != apitypes.CodeDeployInProgress {
		t.Fatalf("on while the off restart deploys: %v", err)
	}
	page := func() bool {
		t.Helper()
		b, err := h.c.ServiceBackups(h.ctx, testSystem, db)
		if err != nil {
			t.Fatal(err)
		}
		return b.PITR.Enabled
	}
	if page() || h.c.pitr.On(ss.svc.ID) || !h.c.pitr.Leaving(ss.svc.ID) {
		t.Fatalf("after the refused turn-on: page on %v, containers archive %v, leaving %v; want still turning off",
			page(), h.c.pitr.On(ss.svc.ID), h.c.pitr.Leaving(ss.svc.ID))
	}

	release()
	if rel := h.wait(db, 3); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 3: %s (%s)", rel.Status, rel.Error)
	}
	h.until("the archiver is removed", func() bool {
		_, ok := h.rt.Sidecars()[pitr.ArchiverName(ss.public())]
		return !ok
	})
	row, err := h.c.store.GetPITR(h.ctx, ss.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := h.rt.Spec(h.ctr(db, 3))
	if row.Enabled || page() || h.c.pitr.On(ss.svc.ID) || strings.Contains(spec.Cmd, "archive_mode=on") || *bases != 1 {
		t.Fatalf("after the turn-off: row on %v, page on %v, containers archive %v, release 3 archives %v, %d base backups; want all off and 1",
			row.Enabled, page(), h.c.pitr.On(ss.svc.ID), strings.Contains(spec.Cmd, "archive_mode=on"), *bases)
	}
}

// TestPITROnThatCantRestartChangesNothing: a turn-on whose restart is
// refused (the org is suspended) leaves the database as it was: no row,
// no archiver, and its containers start without archiving.
func TestPITROnThatCantRestartChangesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.offBoxBackups()
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SuspendOrg(h.ctx, h.operator("op@x"), "test", true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err == nil || !strings.Contains(err.Error(), "suspended") {
		t.Fatalf("on in a suspended org: %v", err)
	}
	_, rowErr := h.c.store.GetPITR(h.ctx, ss.svc.ID)
	_, archiver := h.rt.Sidecars()[pitr.ArchiverName(ss.public())]
	if !store.IsNotFound(rowErr) || archiver || h.c.pitr.On(ss.svc.ID) {
		t.Fatalf("after the refused turn-on: row %v, archiver %v, containers archive %v; want none", rowErr, archiver, h.c.pitr.On(ss.svc.ID))
	}
}

// TestPITROffRowWriteFails: a turn-off whose row can't be written off
// is tried again, and until it is, it is still finishing: the page says
// off, the row on and the archiver stays, which is what a daemon
// restart then needs. Turning it off again finishes it, and says so when
// it can't.
func TestPITROffRowWriteFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	gaveUp := make(chan struct{}, 1)
	h.opts.Logger = slog.New(slog.NewTextHandler(signalWriter{"attempt=6", gaveUp}, nil))
	h.restart()
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.baseJobs()
	h.offBoxBackups()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	if rel := h.wait(db, 2); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 2: %s (%s)", rel.Status, rel.Error)
	}
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.ExecContext(h.ctx, `CREATE TRIGGER no_off BEFORE UPDATE ON pitr WHEN NEW.enabled = 0
		BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(false, 7)); err != nil {
		t.Fatal(err)
	}
	if rel := h.wait(db, 3); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 3: %s (%s)", rel.Status, rel.Error)
	}
	select {
	case <-gaveUp:
	case <-time.After(waitLimit):
		t.Fatal("the turn-off never gave up")
	}
	state := func() (row, page, archiver bool) {
		t.Helper()
		r, err := h.c.store.GetPITR(h.ctx, ss.svc.ID)
		if err != nil {
			t.Fatal(err)
		}
		b, err := h.c.ServiceBackups(h.ctx, testSystem, db)
		if err != nil {
			t.Fatal(err)
		}
		_, archiver = h.rt.Sidecars()[pitr.ArchiverName(ss.public())]
		return r.Enabled, b.PITR.Enabled, archiver
	}
	if row, page, archiver := state(); !row || page || !archiver {
		t.Fatalf("with the write failing: row on %v, page on %v, archiver %v; want the row on, the page off, the archiver kept", row, page, archiver)
	}

	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(false, 7)); err == nil || !strings.Contains(err.Error(), "turn it off again") {
		t.Fatalf("off again with the write failing: %v", err)
	}
	if _, err := h.store.DB.ExecContext(h.ctx, `DROP TRIGGER no_off`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(false, 7)); err != nil {
		t.Fatal(err)
	}
	if row, page, archiver := state(); row || page || archiver {
		t.Fatalf("turned off again: row on %v, page on %v, archiver %v; want all off", row, page, archiver)
	}
}

// TestPITRMoveDuringATurnOn: a backups move that ends while the restart
// that turns point-in-time restore on still deploys, with the old
// container (no archive settings) still running, leaves the new
// archive's first base backup to that restart.
func TestPITRMoveDuringATurnOn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.offBoxBackups()
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	bases := h.watchBases(ss)
	bases.watch()
	stops := h.rt.HoldStops() // release 1 runs until the restart stops it
	defer stops()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	h.c.pitr.Moved(h.ctx)
	h.untilNoFirstBase(ss)
	stops()
	if rel := h.wait(db, 2); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 2: %s (%s)", rel.Status, rel.Error)
	}
	h.until("the restart's first base backup", func() bool { return bases.taken() == 1 })
	if seen := bases.nonArchiving(); len(seen) > 0 {
		t.Fatalf("base backups ran while %v didn't archive", seen)
	}
}

// TestPITRMoveDuringAFailingDeploy: a backups move that ends while a
// deploy of a database that archives is in flight takes the new
// archive's first base backup then, so the deploy failing leaves no gap.
func TestPITRMoveDuringAFailingDeploy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.offBoxBackups()
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	bases := h.watchBases(ss)
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	if rel := h.wait(db, 2); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 2: %s (%s)", rel.Status, rel.Error)
	}
	h.until("the first base backup", func() bool { return bases.taken() == 1 })

	bases.watch()
	health := h.rt.HoldHealthChecks()
	defer health()
	if _, err := h.c.Restart(h.ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(db, 3, apitypes.ReleaseHealthChecking)
	h.c.pitr.Moved(h.ctx)
	h.untilNoFirstBase(ss)
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if s.Name == h.ctr(db, 3) {
			return errors.New("connection refused")
		}
		return nil
	})
	health()
	if rel := h.wait(db, 3); rel.Status != apitypes.ReleaseFailed {
		t.Fatalf("release 3: %s (%s)", rel.Status, rel.Error)
	}
	h.until("the new archive's base backup", func() bool { return bases.taken() == 2 })
	if seen := bases.nonArchiving(); len(seen) > 0 {
		t.Fatalf("base backups ran while %v didn't archive", seen)
	}
}

// TestPITRMoveDuringAFailingTurnOn: a backups move that ends while the
// restart that turns point-in-time restore on deploys leaves the new
// archive's first base backup to it. When that restart then fails after
// the old container stopped, the old release comes back in a container
// that archives and takes it.
func TestPITRMoveDuringAFailingTurnOn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.offBoxBackups()
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	bases := h.watchBases(ss)
	bases.watch()
	health := h.rt.HoldHealthChecks()
	defer health()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(db, 2, apitypes.ReleaseHealthChecking)
	h.c.pitr.Moved(h.ctx)
	h.untilNoFirstBase(ss)
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if s.Name == h.ctr(db, 2) {
			return errors.New("connection refused")
		}
		return nil
	})
	health()
	if rel := h.wait(db, 2); rel.Status != apitypes.ReleaseFailed {
		t.Fatalf("release 2: %s (%s)", rel.Status, rel.Error)
	}
	h.until("the new archive's base backup", func() bool { return bases.taken() == 1 })
	spec, _ := h.rt.Spec(h.ctr(db, 1))
	if seen := bases.nonArchiving(); len(seen) > 0 || !pitr.Archives(spec, ss.svc.ID) {
		t.Fatalf("base backups ran while %v didn't archive; release 1 archives %v", seen, pitr.Archives(spec, ss.svc.ID))
	}
}

// TestPITROnThatFailsBeforeTheStopStaysOff: a turn-on whose restart
// fails before the old container stopped leaves point-in-time restore
// off, as it was: that container never archived. After a daemon restart,
// a backups move takes no base backup from it.
func TestPITROnThatFailsBeforeTheStopStaysOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.offBoxBackups()
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	bases := h.watchBases(ss)
	bases.watch()
	h.rt.FailStop(errors.New("daemon busy"))
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	if rel := h.wait(db, 2); rel.Status != apitypes.ReleaseFailed {
		t.Fatalf("release 2: %s (%s)", rel.Status, rel.Error)
	}
	h.rt.FailStop(nil)
	h.until("the archiver is removed", func() bool {
		_, ok := h.rt.Sidecars()[pitr.ArchiverName(ss.public())]
		return !ok
	})
	_, rowErr := h.c.store.GetPITR(h.ctx, ss.svc.ID)
	b, err := h.c.ServiceBackups(h.ctx, testSystem, db)
	if err != nil {
		t.Fatal(err)
	}
	if !store.IsNotFound(rowErr) || b.PITR.Enabled || h.c.pitr.On(ss.svc.ID) {
		t.Fatalf("after the failed turn-on: row %v, page on %v, containers archive %v; want none", rowErr, b.PITR.Enabled, h.c.pitr.On(ss.svc.ID))
	}
	if !slices.Contains(h.rt.Running(), h.ctr(db, 1)) {
		t.Fatal("release 1 stopped")
	}

	h.restart()
	h.c.pitr.Moved(h.ctx)
	h.untilNoFirstBase(ss)
	if n, seen := bases.taken(), bases.nonArchiving(); n > 0 || len(seen) > 0 {
		t.Fatalf("%d base backups, while %v didn't archive; want none", n, seen)
	}
}

// TestPITRTurnWhileTheEnvironmentMoves: turning point-in-time restore on
// while the database's environment moves to another server is refused
// before anything changes: the move starts the old release elsewhere
// while the restart that turns it on waits.
func TestPITRTurnWhileTheEnvironmentMoves(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.offBoxBackups()
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.CreateEnvironmentMove(h.ctx, store.CreateEnvironmentMoveParams{
		EnvironmentID: ss.env.ID, FromServerID: ss.env.ServerID, ToServerID: ss.env.ServerID, CreatedBy: "test", StartedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("on while the environment moves: %v", err)
	}
	_, rowErr := h.c.store.GetPITR(h.ctx, ss.svc.ID)
	_, archiver := h.rt.Sidecars()[pitr.ArchiverName(ss.public())]
	if !store.IsNotFound(rowErr) || archiver || h.c.pitr.On(ss.svc.ID) {
		t.Fatalf("after the refused turn-on: row %v, archiver %v, containers archive %v; want none", rowErr, archiver, h.c.pitr.On(ss.svc.ID))
	}
}

// baseWatch answers a database's base backup jobs like baseJobs, and,
// once watching, notes its containers running without archiving while
// one runs.
type baseWatch struct {
	h        *harness
	ss       svcScope
	mu       sync.Mutex
	watching bool
	seen     []string
	kept     []string
}

func (h *harness) watchBases(ss svcScope) *baseWatch {
	w := &baseWatch{h: h, ss: ss}
	h.rt.OnJob(w.job)
	return w
}

// job runs a base backup job; any other succeeds.
func (w *baseWatch) job(spec node.JobSpec) (node.JobResult, error) {
	h, ss := w.h, w.ss
	if spec.Script == snapshotScript {
		return node.JobResult{Output: "dock-snapshot: size 2048\n"}, nil
	}
	if !strings.Contains(spec.Name, "_base") {
		return node.JobResult{}, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, name := range h.rt.Running() {
		if s, _ := h.rt.Spec(name); w.watching && s.Labels.Service == strconv.FormatInt(ss.svc.ID, 10) && !pitr.Archives(s, ss.svc.ID) {
			w.seen = append(w.seen, name)
		}
	}
	w.kept = append(w.kept, "base0000snap"+strings.Repeat("0", len(w.kept)+1))
	base := walarchive.Base{Start: "000000010000000000000003", SegmentBytes: walarchive.DefaultSegmentBytes, Consistent: time.Now()}
	return node.JobResult{Output: resticOutput(w.kept[len(w.kept)-1], 4096, w.kept...) + base.String() + "\n"}, nil
}

func (w *baseWatch) watch() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.watching = true
}

func (w *baseWatch) nonArchiving() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.seen)
}

// taken is how many base backups of the database were recorded.
func (w *baseWatch) taken() int {
	w.h.t.Helper()
	b, err := w.h.c.store.ListPITRBases(w.h.ctx, w.ss.svc.ID)
	if err != nil {
		w.h.t.Fatal(err)
	}
	return len(b)
}

// untilNoFirstBase waits until no first base backup of the database is
// being taken.
func (h *harness) untilNoFirstBase(ss svcScope) {
	h.t.Helper()
	h.until("first base backups started by then are done", func() bool {
		if !h.c.pitr.HoldFirstBase(ss.svc.ID) {
			return false
		}
		h.c.pitr.ReleaseFirstBase(ss.svc.ID)
		return true
	})
}

// archivingDB is a Postgres database with point-in-time restore on and its
// first base backup taken.
func archivingDB(t *testing.T) (*harness, ServiceRef, svcScope, *baseWatch) {
	t.Helper()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.offBoxBackups()
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	bases := h.watchBases(ss)
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	if rel := h.wait(db, 2); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 2: %s (%s)", rel.Status, rel.Error)
	}
	h.until("the first base backup", func() bool { return bases.taken() == 1 })
	return h, db, ss, bases
}

// archive is a database's archive generation, and whether it has a base
// backup.
func (h *harness) archive(ss svcScope) (generation string, based bool) {
	h.t.Helper()
	row, err := h.store.GetPITR(h.ctx, ss.svc.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	rows, err := h.store.ListPITRBases(h.ctx, ss.svc.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return row.Generation, slices.ContainsFunc(rows, func(b store.Backup) bool { return b.WalGeneration == row.Generation && b.WalStart != "" })
}

// TestSnapshotRestoreStartsANewArchive: a snapshot restored in place takes
// the database back, so what it archives next goes into a new archive with
// its own base backup. One that fails or that a crash cuts short puts the
// data back, and the archive goes on without a gap.
func TestSnapshotRestoreStartsANewArchive(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"works", "fails", "crashes"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			h, db, ss, bases := archivingDB(t)
			before, _ := h.archive(ss)
			snap := h.snapshot(db)
			copying, stuck := make(chan struct{}), make(chan struct{})
			copies := 0
			h.rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
				if spec.Script == snapshotRestoreScript {
					copies++
					switch {
					case how == "crashes":
						close(copying)
						<-stuck
					case how == "fails" && copies == 1:
						// Someone looks at the backups meanwhile.
						h.c.pitr.SetEnded(ss.svc.ID, map[string]time.Time{before: time.Now()})
						return node.JobResult{ExitCode: 1, Output: "cp: No space left on device\n"}, nil
					}
				}
				return bases.job(spec)
			})
			res := h.restoreSnapshot(db, snap.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
			if how == "crashes" {
				<-copying
				h.rt.OnJob(bases.job)
				h.crash()
				t.Cleanup(func() { close(stuck) })
				h.waitRestore(db, res.Restore.ID)
				h.until("db to run again", func() bool { return len(h.ctrsOf(ss)) == 1 })
			} else if r := h.waitRestore(db, res.Restore.ID); (r.Status == apitypes.BackupSucceeded) != (how == "works") {
				t.Fatalf("restore: %+v", r)
			}
			if after, _ := h.archive(ss); (after != before) != (how == "works") {
				t.Fatalf("archive %s, was %s", after, before)
			}
			if _, ended := h.c.pitr.Ended(ss.svc.ID)[before]; how == "fails" && ended {
				t.Error("the archive that goes on is taken for a finished one")
			}
			h.until("the new archive's base backup", func() bool { _, based := h.archive(ss); return based })
		})
	}
}

// An archiver that can't move to the new archive doesn't go on writing the
// old one.
func TestSnapshotRestoreRemovesAStuckArchiver(t *testing.T) {
	t.Parallel()
	h, db, ss, bases := archivingDB(t)
	before, _ := h.archive(ss)
	snap := h.snapshot(db)
	h.rt.SetSidecarErr(errors.New("no room"))
	res := h.restoreSnapshot(db, snap.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
	if r := h.waitRestore(db, res.Restore.ID); r.Status != apitypes.BackupSucceeded {
		t.Fatalf("restore: %+v", r)
	}
	if _, ok := h.rt.Sidecars()[pitr.ArchiverName(ss.public())]; ok {
		t.Error("the old archiver still runs")
	}
	h.rt.SetSidecarErr(nil)
	h.c.pitr.Active(h.ctx, ss.public(), false, true)
	h.until("the new archive's base backup", func() bool { _, based := h.archive(ss); return based })
	if after, _ := h.archive(ss); after == before || bases.taken() != 2 {
		t.Errorf("archive %s after %s, %d base backups; want a new one and 2", after, before, bases.taken())
	}
}

// A base backup that ran while the data was replaced belongs to no
// archive; the new one gets its own.
func TestBaseBackupOfReplacedData(t *testing.T) {
	t.Parallel()
	h, _, ss, bases := archivingDB(t)
	replaced := false
	h.rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if strings.Contains(spec.Name, "_base") && !replaced {
			replaced = true
			if err := h.c.pitr.Renew(h.ctx, ss.public()); err != nil {
				t.Error(err)
			}
		}
		return bases.job(spec)
	})
	h.c.pitr.ScheduledBase(h.ctx, ss.public())
	if _, based := h.archive(ss); !based || bases.taken() != 2 {
		t.Errorf("the new archive has a base backup: %v, %d taken; want one, and 2", based, bases.taken())
	}
}

// Restoring a database that is stopped takes no base backup, which would
// fail, until it is started.
func TestSnapshotRestoreOfAStoppedDatabaseWaitsWithItsBase(t *testing.T) {
	t.Parallel()
	h, db, ss, bases := archivingDB(t)
	snap := h.snapshot(db)
	if _, err := h.c.StopService(h.ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	res := h.restoreSnapshot(db, snap.ID, apitypes.RestoreSnapshotRequest{InPlace: true})
	if r := h.waitRestore(db, res.Restore.ID); r.Status != apitypes.BackupSucceeded {
		t.Fatalf("restore: %+v", r)
	}
	h.c.pitr.Active(h.ctx, ss.public(), false, true)
	h.untilNoFirstBase(ss)
	b, err := h.c.ServiceBackups(h.ctx, testSystem, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range b.Runs {
		if r.Kind == apitypes.BackupPITR && r.Status != apitypes.BackupSucceeded {
			t.Errorf("a base backup of the stopped database: %+v", r)
		}
	}
	if _, err := h.c.StartService(h.ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	h.until("the new archive's base backup", func() bool { return bases.taken() == 2 })
}

// TestPITRWindowBeforeTheNewArchivesBase: after the archive started over
// (off and on here), until the base backup that opens the new one
// succeeded, the window is the old archive's range alone, whatever the
// archiver has archived since, and a later time is refused saying which
// backup it waits for and what restores meanwhile.
func TestPITRWindowBeforeTheNewArchivesBase(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	var failBase atomic.Bool
	var failed atomic.Int32
	h.rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		switch {
		case !strings.Contains(spec.Name, "_base"):
			return node.JobResult{}, nil
		case failBase.Load():
			failed.Add(1)
			return node.JobResult{}, errors.New("the storage doesn't answer")
		}
		base := walarchive.Base{Start: "000000010000000000000003", SegmentBytes: walarchive.DefaultSegmentBytes, Consistent: time.Now()}
		return node.JobResult{Output: resticOutput("base0000snap0", 4096, "base0000snap0") + base.String() + "\n"}, nil
	})
	var keys atomic.Pointer[[]string] // the bucket's objects
	keys.Store(&[]string{})
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`)
		for _, k := range *keys.Load() {
			if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
				_, _ = io.WriteString(w, `<Contents><Key>`+k+`</Key><Size>1</Size></Contents>`)
			}
		}
		_, _ = io.WriteString(w, `</ListBucketResult>`)
	}))
	t.Cleanup(bucket.Close)
	h.offBoxBackupsAt(bucket.URL)
	turn := func(on bool, release int64) {
		t.Helper()
		if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(on, 7)); err != nil {
			t.Fatal(err)
		}
		if rel := h.wait(db, release); rel.Status != apitypes.ReleaseActive {
			t.Fatalf("release %d: %s (%s)", release, rel.Status, rel.Error)
		}
	}
	window := func() *apitypes.PITR {
		t.Helper()
		b, err := h.c.ServiceBackups(h.ctx, testSystem, db)
		if err != nil || b.PITR == nil {
			t.Fatalf("backups: %+v, %v", b.PITR, err)
		}
		return b.PITR
	}
	turn(true, 2)
	h.until("the first base backup", func() bool { return window().BaseBackups == 1 })
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	bases, err := h.c.store.ListPITRBases(h.ctx, ss.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := h.c.pitr.Config(h.ctx, ss.svc.ID, bases[0].WalGeneration)
	if err != nil {
		t.Fatal(err)
	}
	end := bases[0].ConsistentAt.Add(time.Millisecond).Truncate(time.Millisecond)
	keys.Store(&[]string{walarchive.Key(cfg.Prefix, bases[0].WalStart, end)})

	// Off and on with the storage failing the new archive's base backup,
	// while its archiver archives on.
	failBase.Store(true)
	turn(false, 3)
	turn(true, 4)
	h.until("the new archive's base backup to fail", func() bool { return failed.Load() > 0 })
	archived := time.Now().Add(time.Second)
	archiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(walarchive.Status{Healthy: true, Through: &archived})
	}))
	defer archiver.Close()
	h.rt.DialTo(strings.TrimPrefix(archiver.URL, "http://"))
	if w := window(); len(w.Ranges) != 1 || !w.Ranges[0].Through.Equal(end) || w.Through == nil || !w.Through.Equal(end) {
		t.Fatalf("the window is %+v ending at %v, want one range to the old archive's end %v", w.Ranges, w.Through, end)
	}
	_, err = h.c.pitr.PlanFor(h.ctx, ss.public(), time.Now())
	if CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "the base backup that opens the new one hasn't succeeded yet") ||
		!strings.Contains(err.Error(), "until it has, it restores from "+bases[0].ConsistentAt.UTC().Format(time.RFC3339)+" to "+end.UTC().Format(time.RFC3339)) {
		t.Fatalf("a time in the new archive: %v", err)
	}

	// Back in the old archive, its end is the archiver's again.
	if err := h.c.pitr.ArchiveInto(h.ctx, ss.public(), bases[0].WalGeneration); err != nil {
		t.Fatal(err)
	}
	if w := window(); len(w.Ranges) != 1 || !w.Ranges[0].Through.Equal(archived) {
		t.Fatalf("the window is %+v, want one range to %v", w.Ranges, archived)
	}
}

// TestStalledArchiverAlerts: an archiver whose health check fails opens
// the database's alert with what it says (how much WAL waits and how
// long), and its recovery resolves it.
func TestStalledArchiverAlerts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.baseJobs()
	h.offBoxBackups()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	h.wait(db, 2)
	ss, _ := h.c.loadService(h.ctx, 1, db)

	oldest := time.Now().Add(-12 * time.Minute)
	st := walarchive.Status{Waiting: 70, WaitingBytes: 70 << 24, OldestWaiting: &oldest, DiskBytes: 20 << 30, DiskFree: 18 << 30, LastError: "s3: connection refused"}
	st.Healthy, st.Problem = false, "70 WAL files wait to be archived, the oldest for 12m0s; unarchived WAL takes 1.1 GB of the database's disk (18.0 GB free); the last upload failed: s3: connection refused"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(st) }))
	defer srv.Close()
	h.rt.DialTo(strings.TrimPrefix(srv.URL, "http://"))

	h.rt.SidecarHealth(pitr.ArchiverName(ss.public()), node.HealthUnhealthy)
	a := h.openAlert(pitr.AlertKey(ss.public()), true)
	if !strings.Contains(a.Message, "unarchived WAL takes 1.1 GB") || !strings.Contains(a.Message, "dock backup pitr off") {
		t.Fatalf("alert = %s", a.Message)
	}
	b, err := h.c.ServiceBackups(h.ctx, testSystem, db)
	if err != nil || b.PITR.Archiver == nil || b.PITR.Archiver.Healthy || b.PITR.Archiver.WaitingBytes != 70<<24 {
		t.Fatalf("backups page: %+v, %v", b.PITR, err)
	}
	h.rt.SidecarHealth(pitr.ArchiverName(ss.public()), node.HealthHealthy)
	h.openAlert(pitr.AlertKey(ss.public()), false)
}

// TestPITRSecretsStayWithDock: the archive's key and the bucket's secret
// reach only the environment of Dock's own containers, the archiver and
// the base backup and restore jobs (the template's image, Dock's
// command). The database's container, which anyone with deploy can
// point at any image, never gets them, nor does any command line: not
// its archive_command, the archiver's arguments or a job's script, which
// docker inspect and ps show.
func TestPITRSecretsStayWithDock(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.baseJobs()
	h.offBoxBackups()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	h.wait(db, 2)
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	side := h.rt.Sidecars()[pitr.ArchiverName(ss.public())]
	key := side.Env["DOCK_WAL_KEY"]
	if len(key) != 2*walarchive.KeySize || side.Env["DOCK_WAL_SECRET_ACCESS_KEY"] != testS3Secret {
		t.Fatalf("the archiver's environment lacks the key or the secret: %v", side.Env)
	}
	secrets := []string{key, testS3Secret}
	leaks := func(what string, texts ...string) {
		t.Helper()
		for _, text := range texts {
			for _, sec := range secrets {
				if strings.Contains(text, sec) {
					t.Errorf("%s holds a secret: %q", what, text)
				}
			}
		}
	}
	leaks("the archiver's command line", side.Args...)

	spec, _ := h.rt.Spec(h.ctr(db, 2))
	leaks("the database's command line", append([]string{spec.Cmd}, spec.Args...)...)
	for k, v := range spec.Env {
		if slices.Contains(walarchive.Secrets, k) || strings.HasPrefix(k, "DOCK_WAL_") {
			t.Errorf("the database's container has %s", k)
		}
		leaks("the database's variable "+k, v)
	}

	// A restore job's: its script and name hold none, its environment
	// all (it runs Postgres for the recovery itself).
	tpl, _ := dbtemplates.Of(ss.svc)
	cfg, err := h.c.pitr.Config(h.ctx, ss.svc.ID, "g1")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	plan := pitr.Plan{Base: store.Backup{SnapshotID: "base0000snap", WalStart: "000000010000000000000003", WalSegmentBytes: walarchive.DefaultSegmentBytes, ConsistentAt: &at}, Archive: cfg, Target: at}
	if _, err := h.c.pitr.Recover(h.ctx, ss.public(), plan, "postgres", "pw", 99); err != nil {
		t.Fatal(err)
	}
	jobs := h.rt.Jobs()
	var restore *node.JobSpec
	for i, j := range jobs {
		leaks("job "+j.Name, j.Name, j.Script)
		if strings.HasSuffix(j.Name, "_pitr99") {
			restore = &jobs[i]
		}
	}
	if restore == nil || restore.Env["DOCK_WAL_KEY"] != key || !restore.Dock || restore.Image != tpl.Image {
		t.Fatalf("restore job = %+v", restore)
	}
}
