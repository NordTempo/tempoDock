package core

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// TestHeldDumpImport: a token's dump into a locked environment is checked
// and kept as a request; one the database wouldn't take is refused at
// once and nothing is kept; approving runs the import from the kept file,
// which goes with the request.
func TestHeldDumpImport(t *testing.T) {
	h := newRequestHarness(t)
	h.service("db", apitypes.CreateServiceRequest{Template: apitypes.TemplatePostgres})
	db := ServiceRef{"shop", "production", "db"}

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
	// The fake runtime runs no database: the import got as far as finding
	// it not running, so it read the kept file.
	if err != nil || out.Status != apitypes.RequestFailed || !strings.Contains(out.Error, "db isn't running") || len(h.heldFiles()) != 0 {
		t.Fatalf("approve: %+v %v, files %v", out, err, h.heldFiles())
	}
}
