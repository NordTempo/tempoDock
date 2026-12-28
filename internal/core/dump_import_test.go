package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/node"
)

// TestHeldDumpImport: a token's dump into a locked environment is checked
// and kept as a request; one the database wouldn't take is refused at
// once and nothing is kept; approving runs the import from the kept file,
// which goes with the request.
func TestHeldDumpImport(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	db := h.service("db", apitypes.CreateServiceRequest{Template: apitypes.TemplatePostgres})
	h.waitStatus(db, 1, apitypes.ReleaseActive)

	_, err := h.c.ImportDump(h.ctx, h.agent, db, "shop.archive", strings.NewReader("\x6d\xe2\x99\x81mongo"))
	if CodeOf(err) != apitypes.CodeValidation || len(h.heldFiles()) != 0 {
		t.Fatalf("a MongoDB archive into Postgres: %v, files %v", err, h.heldFiles())
	}

	_, err = h.c.ImportDump(h.ctx, h.agent, db, "shop.sql", strings.NewReader("CREATE TABLE t (id int);\n"))
	le, ok := errors.AsType[*LockedError](err)
	if !ok || le.Request == 0 || len(h.heldFiles()) != 1 {
		t.Fatalf("held: %v, files %v", err, h.heldFiles())
	}
	r, _ := h.c.GetRequest(h.ctx, h.admin, le.Request)
	var args heldDump
	_ = json.Unmarshal(r.Args, &args)
	if r.Via != "dump" || args.File != "shop.sql" || args.Bytes != 25 || args.Upload != h.heldFiles()[0] {
		t.Fatalf("request: %+v %+v", r, args)
	}
	out, err := h.c.DecideRequest(h.ctx, h.admin, le.Request, true, apitypes.DecideAccessRequest{})
	var res apitypes.DumpImport
	_ = json.Unmarshal(out.Result, &res)
	if err != nil || out.Status != apitypes.RequestDone || res.Format != "postgres-sql" || res.DumpBytes != 25 || len(h.heldFiles()) != 0 {
		t.Fatalf("approve: %+v %v, files %v", out, err, h.heldFiles())
	}
}

// TestRedisImportRefusesMovedData: a Redis whose running release keeps
// its AOF elsewhere is refused before it stops, so it keeps running on
// its own data.
func TestRedisImportRefusesMovedData(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cache := h.service("cache", apitypes.CreateServiceRequest{Template: apitypes.TemplateRedis})
	h.wait(cache, 1)
	for i, flag := range []string{" --appenddirname elsewhere", " --appendfilename cache.aof", " --appendonly no"} {
		moved := dbtemplates.All[apitypes.TemplateRedis].Cmd + flag
		if _, err := h.c.UpdateService(h.ctx, testSystem, cache, apitypes.UpdateServiceRequest{StartCommand: &moved, Apply: true}); err != nil {
			t.Fatal(err)
		}
		h.waitStatus(cache, int64(i+2), apitypes.ReleaseActive)
		// Only the running release moves its data; the setting doesn't.
		h.exec("UPDATE services SET start_command = ? WHERE name = 'cache'", dbtemplates.All[apitypes.TemplateRedis].Cmd)
		_, err := h.c.ImportDump(h.ctx, testSystem, cache, "dump.rdb", strings.NewReader("REDIS0012\xfa"))
		if CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "changes where it keeps its data") {
			t.Fatalf("import with%s: %v", flag, err)
		}
	}
	snaps, err := h.c.ServiceSnapshots(h.ctx, testSystem, cache)
	if err != nil || len(snaps.Snapshots) != 0 {
		t.Fatalf("snapshots %+v %v, want none", snaps, err)
	}
}

// A MySQL dump that fails halfway may have left part of itself in: the
// snapshot the error says to restore outlives retention until an import
// or a restore in place succeeds.
func TestFailedImportKeepsItsSnapshot(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplateMySQL)
	load := func(exit int) (apitypes.DumpImport, error) {
		h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
			if spec.Stream == nil || spec.Stream.Stdin == nil {
				return nil
			}
			_, _ = io.Copy(io.Discard, spec.Stream.Stdin)
			return &node.JobResult{ExitCode: exit, Output: "ERROR 1064 at line 9"}
		})
		var res apitypes.DumpImport
		var err error
		eventually(t, "the service to be free", func() bool {
			res, err = h.c.ImportDump(h.ctx, testSystem, db, "shop.sql", strings.NewReader("CREATE TABLE t (id int);\n"))
			return err == nil || strings.Contains(err.Error(), "ERROR 1064")
		})
		return res, err
	}
	kept := func() bool {
		eventually(t, "the service to be free", func() bool { return !h.c.claims.Busy(1) })
		h.exec("UPDATE volume_snapshots SET started_at = ?", time.Now().AddDate(0, -1, 0))
		h.c.pruneExpiredSnapshots(h.ctx)
		list, err := h.c.ServiceSnapshots(h.ctx, testSystem, db)
		if err != nil {
			t.Fatal(err)
		}
		return len(list.Snapshots) == 1
	}
	if _, err := load(1); err == nil || !strings.Contains(err.Error(), "in place to put back what it held; it is kept until") {
		t.Fatalf("a failed import: %v", err)
	}
	if !kept() {
		t.Fatal("retention deleted the snapshot the error says to restore")
	}
	if _, err := load(0); err != nil {
		t.Fatal(err)
	}
	h.until("retention to have it again", func() bool { return !kept() })
}

// A Redis import that failed twice, with its data not put back either time,
// names the snapshot from before the first try everywhere: the second one
// holds half-replaced data.
func TestRetriedRedisImportNamesTheWholeSnapshot(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cache := h.service("cache", apitypes.CreateServiceRequest{Template: apitypes.TemplateRedis})
	h.wait(cache, 1)
	h.snapshotJobs(func(spec node.JobSpec) *node.JobResult {
		if spec.Script == snapshotRestoreScript {
			return &node.JobResult{ExitCode: 1, Output: "cp: I/O error"}
		}
		if spec.Stream != nil && spec.Stream.Stdin != nil {
			_, _ = io.Copy(io.Discard, spec.Stream.Stdin)
			return &node.JobResult{ExitCode: 1, Output: "no space left"}
		}
		return nil
	})
	var first int64
	for try := range 2 {
		res, err := h.c.ImportDump(h.ctx, testSystem, cache, "dump.rdb", strings.NewReader("REDIS0012\xfa"))
		if try == 0 {
			first = res.SafetySnapshot
		}
		if err == nil || res.SafetySnapshot != first || !strings.HasSuffix(err.Error(), fmt.Sprintf("restore snapshot %d in place again; it is kept until a restore in place succeeds or you delete it", first)) {
			t.Fatalf("try %d names snapshot %d, want %d: %v", try+1, res.SafetySnapshot, first, err)
		}
	}
}
