package core

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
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
