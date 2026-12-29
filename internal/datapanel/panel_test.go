package datapanel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/data/pg"
	"github.com/NordTempo/tempoDock/internal/secrets"
)

// Sensitive-column visibilities, short.
const (
	masked  = apitypes.SensitiveMasked
	visible = apitypes.SensitiveVisible
)

// fakeHost is an in-memory Host for one database; its handle is the
// database's name.
type fakeHost struct {
	mu         sync.Mutex
	notRunning bool
	access     *Access
	sensitive  []apitypes.DataColumnRef
	keys       []string
	changesets []Changeset
	audits     []AuditEntry
}

var _ Host[string] = (*fakeHost)(nil)

func (h *fakeHost) Connect(context.Context, string) (Conn, error) {
	if h.notRunning {
		return Conn{}, ErrNotRunning
	}
	dial := func(context.Context) (net.Conn, error) { return nil, data.ErrUnreachable }
	return Conn{Dial: dial, Database: "app", Owner: data.Credentials{User: "postgres", Password: "owner"}}, nil
}

func (h *fakeHost) Access(context.Context, int64) (*Access, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.access == nil {
		return nil, nil
	}
	acc := *h.access
	return &acc, nil
}

func (h *fakeHost) PutAccess(_ context.Context, _ int64, acc Access) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.access = &acc
	return nil
}

func (h *fakeHost) SetGrantsHash(_ context.Context, _ int64, hash string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.access.GrantsSyncedHash = hash
	return nil
}

func (h *fakeHost) SensitiveColumns(context.Context, int64) ([]apitypes.DataColumnRef, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sensitive, nil
}

func (h *fakeHost) ReplaceSensitiveColumns(_ context.Context, _ int64, cols []apitypes.DataColumnRef) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sensitive = cols
	return nil
}

func (h *fakeHost) SensitiveKeys(context.Context, int64) ([]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.keys, nil
}

func (h *fakeHost) ReplaceSensitiveKeys(_ context.Context, _ int64, patterns []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.keys = patterns
	return nil
}

// SavedQueryOwner: users own saved queries, tokens don't.
func (h *fakeHost) SavedQueryOwner(_ context.Context, a Actor) (int64, error) { return a.UserID, nil }

func (h *fakeHost) SavedQueries(context.Context, int64, int64) ([]apitypes.DataSavedQuery, error) {
	return []apitypes.DataSavedQuery{}, nil
}

func (h *fakeHost) SaveQuery(context.Context, int64, int64, int64, string, string, time.Time) (apitypes.DataSavedQuery, error) {
	return apitypes.DataSavedQuery{}, nil
}

func (h *fakeHost) DeleteSavedQuery(context.Context, int64, int64, int64) (bool, error) {
	return false, nil
}

func (h *fakeHost) CreateChangeset(_ context.Context, cs Changeset) (Changeset, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cs.ID = int64(len(h.changesets) + 1)
	h.changesets = append(h.changesets, cs)
	return cs, nil
}

func (h *fakeHost) Changeset(_ context.Context, _, id int64) (Changeset, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if id < 1 || id > int64(len(h.changesets)) {
		return Changeset{}, ErrNotFound
	}
	return h.changesets[id-1], nil
}

func (h *fakeHost) Changesets(context.Context, int64, bool, int) ([]apitypes.DataChangesetSummary, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]apitypes.DataChangesetSummary, len(h.changesets))
	for i, cs := range h.changesets {
		out[i] = apitypes.DataChangesetSummary{ID: cs.ID, Status: cs.Status, Author: cs.Author, Changes: len(cs.Changes) + len(cs.KeyChanges)}
	}
	return out, nil
}

func (h *fakeHost) DecideChangeset(_ context.Context, d Decision) (Changeset, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cs := &h.changesets[d.ID-1]
	if cs.Status != apitypes.ChangesetPending {
		return Changeset{}, ErrNotFound
	}
	at := d.DecidedAt
	cs.Status, cs.DecidedAt, cs.DecidedBy, cs.RowsAffected, cs.Conflicts, cs.Reason = d.Status, &at, d.DecidedBy, d.RowsAffected, d.Conflicts, d.Reason
	return *cs, nil
}

func (h *fakeHost) ExpireChangesets(context.Context, time.Time) error { return nil }

func (h *fakeHost) Audit(_ context.Context, _ Actor, _ string, e AuditEntry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.audits = append(h.audits, e)
}

func (h *fakeHost) QueryHistory(context.Context, Actor, string, int64, int) ([]apitypes.DataHistoryEntry, error) {
	return nil, nil
}

// actions lists the audited actions in order.
func (h *fakeHost) actions() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, e := range h.audits {
		out = append(out, e.Action)
	}
	return strings.Join(out, ",")
}

// fakeEngine implements the engine calls the tests reach; Redact is
// Postgres's. Setup records the passwords it was given. Its schema is
// tables; with fresh set, the catalog holds those, which RereadSchema
// brings in, and Page refuses a table the schema lacks.
type fakeEngine struct {
	data.Engine
	pg      *pg.Engine
	reader  string
	tables  []apitypes.DataTable
	fresh   []apitypes.DataTable
	rereads int
	// tree are tables that share rows: a mark on a column of one covers it
	// in all.
	tree []string
	// revealed is every page's Revealed.
	revealed []string
	// onCommit runs during a Commit.
	onCommit func()
	// onSync runs during a SyncGrants, for the columns it is given.
	onSync func([]apitypes.DataColumnRef)
}

func (e *fakeEngine) Setup(_ context.Context, _ data.Target, _, reader, _ data.Credentials) (data.ServerInfo, error) {
	e.reader = reader.Password
	return data.ServerInfo{Version: "17.2"}, nil
}

func (e *fakeEngine) Status(context.Context, data.Target) (data.ServerInfo, error) {
	return data.ServerInfo{Version: "17.2"}, nil
}

func (e *fakeEngine) SyncGrants(_ context.Context, _ data.Target, _ data.Credentials, cols []apitypes.DataColumnRef) (string, error) {
	if e.onSync != nil {
		e.onSync(cols)
	}
	return "synced", nil
}

func (e *fakeEngine) Schema(_ context.Context, _ data.Target, _ data.Call, marks []apitypes.DataColumnRef) (apitypes.DataSchema, error) {
	out := slices.Clone(e.tables)
	for i, tb := range out {
		out[i].Columns = slices.Clone(tb.Columns)
		for j, col := range tb.Columns {
			out[i].Columns[j].Sensitive = col.Sensitive || slices.Contains(e.tree, tb.Name) && slices.ContainsFunc(marks, func(m apitypes.DataColumnRef) bool {
				return slices.Contains(e.tree, m.Table) && m.Column == col.Name
			})
		}
	}
	return apitypes.DataSchema{Tables: out}, nil
}

func (e *fakeEngine) RereadSchema(int64) bool {
	e.rereads++
	e.tables = e.fresh
	return true
}

func (e *fakeEngine) Render(context.Context, data.Target, []apitypes.DataChange) (string, error) {
	return "UPDATE t SET v = 'x' WHERE id = '1'", nil
}

func (e *fakeEngine) Commit(_ context.Context, _ data.Target, _ data.Call, changes []apitypes.DataChange) (data.CommitResult, error) {
	if e.onCommit != nil {
		e.onCommit()
	}
	return data.CommitResult{SQL: "BEGIN; UPDATE ...; COMMIT;", RowsAffected: make([]int64, len(changes))}, nil
}

func (e *fakeEngine) Redact(sql string) string { return e.pg.Redact(sql) }

func (e *fakeEngine) Kind() apitypes.DataEngine { return apitypes.EnginePostgres }

func (e *fakeEngine) Page(_ context.Context, _ data.Target, _ data.Call, req apitypes.DataPageRequest) (apitypes.DataPage, error) {
	if e.fresh != nil && !slices.ContainsFunc(e.tables, func(tb apitypes.DataTable) bool { return tb.Schema+"."+tb.Name == req.Table }) {
		return apitypes.DataPage{}, fmt.Errorf("%w: %s", data.ErrNoTable, req.Table)
	}
	return apitypes.DataPage{Revealed: e.revealed}, nil
}

func (e *fakeEngine) References(context.Context, data.Target, data.Call, apitypes.DataReferencesRequest) ([]apitypes.DataReferences, error) {
	return nil, nil
}

func newTestPanel(t *testing.T) (*Panel[string], *fakeHost, *fakeEngine) {
	t.Helper()
	box, err := secrets.New(bytes.Repeat([]byte{7}, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	h, eng := &fakeHost{}, &fakeEngine{pg: pg.New()}
	return New(Options[string]{Host: h, Engines: []data.Engine{eng}, Box: box, Words: Words{Product: "Test", SetupHint: "set it up"}}), h, eng
}

func testDB(perm apitypes.DataPermission) *Database[string] {
	return &Database[string]{ID: 1, Name: "orders", Engine: apitypes.EnginePostgres, ConfirmName: "orders", Perm: perm, Host: "orders"}
}

var (
	adminPerm = apitypes.DataPermission{Level: apitypes.LevelWrite, Sensitive: visible, Approve: true, Manage: true}
	agentPerm = apitypes.DataPermission{Level: apitypes.LevelPropose, Sensitive: masked}
	admin     = Actor{Kind: "user", Name: "admin@x", UserID: 1}
	agent     = Actor{Kind: "token", Name: "bot", TokenID: 9}
)

// TestPanelSetup: setup needs Manage, stores the roles' passwords sealed
// and is audited; until then the panel says how to set it up.
func TestPanelSetup(t *testing.T) {
	p, h, eng := newTestPanel(t)
	ctx := context.Background()
	if info, err := p.Info(ctx, admin, testDB(adminPerm)); err != nil || info.Status != apitypes.DataSetupNeeded {
		t.Fatalf("before setup: %+v, %v", info, err)
	}
	if _, err := p.Schema(ctx, admin, testDB(adminPerm), ""); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "set it up") {
		t.Fatalf("schema before setup: %v", err)
	}
	if _, err := p.Setup(ctx, agent, testDB(agentPerm)); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("setup without manage: %v", err)
	}
	info, err := p.Setup(ctx, admin, testDB(adminPerm))
	if err != nil || info.Status != apitypes.DataReady || info.SetUpBy != "admin@x" {
		t.Fatalf("setup: %+v, %v", info, err)
	}
	if eng.reader == "" || bytes.Contains(h.access.ReaderSecret, []byte(eng.reader)) || h.access.GrantsSyncedHash != "synced" {
		t.Fatalf("access record: %+v", h.access)
	}
	if got := h.actions(); got != apitypes.AuditDataSetup || !strings.HasPrefix(h.audits[0].Summary, "set up data access on Postgres 17.2: ") {
		t.Fatalf("audited %s: %+v", got, h.audits)
	}
	h.notRunning = true
	if info, err := p.Info(ctx, admin, testDB(adminPerm)); err != nil || info.Status != apitypes.DataNotRunning {
		t.Fatalf("not running: %+v, %v", info, err)
	}
}

// A table the cached schema lacks (made by a migration, or by a restore
// since) is looked for again before the panel says it doesn't exist.
func TestPanelRereadsSchemaOnMiss(t *testing.T) {
	p, _, eng := newTestPanel(t)
	ctx := context.Background()
	if _, err := p.Setup(ctx, admin, testDB(adminPerm)); err != nil {
		t.Fatal(err)
	}
	eng.fresh = []apitypes.DataTable{{Schema: "public", Name: "orders"}}
	if _, err := p.Rows(ctx, admin, testDB(adminPerm), apitypes.DataPageRequest{Table: "orders"}); err != nil || eng.rereads != 1 {
		t.Fatalf("rows of a new table: %v, %d rereads", err, eng.rereads)
	}
	if s, err := p.Schema(ctx, admin, testDB(adminPerm), "orders"); err != nil || len(s.Tables) != 1 || eng.rereads != 1 {
		t.Fatalf("schema with the table cached: %v %+v, %d rereads", err, s, eng.rereads)
	}
	if _, err := p.Rows(ctx, admin, testDB(adminPerm), apitypes.DataPageRequest{Table: "nope"}); CodeOf(err) != apitypes.CodeNotFound || eng.rereads != 2 {
		t.Fatalf("rows of a missing table: %v, %d rereads", err, eng.rereads)
	}
	eng.tables, eng.fresh = nil, []apitypes.DataTable{{Schema: "app", Name: "users"}}
	if s, err := p.Schema(ctx, admin, testDB(adminPerm), "app.users"); err != nil || len(s.Tables) != 1 {
		t.Fatalf("schema looking for a new table: %v %+v", err, s)
	}
}

// TestPanelChangesets: an agent proposes, can't commit, an approver
// commits with the confirm name, and a decided changeset can't be
// decided again.
func TestPanelChangesets(t *testing.T) {
	p, h, _ := newTestPanel(t)
	ctx := context.Background()
	if _, err := p.Setup(ctx, admin, testDB(adminPerm)); err != nil {
		t.Fatal(err)
	}
	v := "x"
	req := apitypes.DataChangesetRequest{Changes: []apitypes.DataChange{{Op: apitypes.DataChangeUpdate, Table: "public.t", Key: map[string]string{"id": "1"}, New: map[string]*string{"v": &v}}}}
	cs, err := p.CreateChangeset(ctx, agent, testDB(agentPerm), req)
	if err != nil || cs.Status != apitypes.ChangesetPending {
		t.Fatalf("propose: %+v, %v", cs, err)
	}
	if _, err := p.Commit(ctx, agent, testDB(agentPerm), cs.ID, apitypes.DataCommitRequest{}); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("agent committed its proposal: %v", err)
	}
	prod := adminPerm
	prod.ConfirmCommit = true
	if _, err := p.Commit(ctx, admin, testDB(prod), cs.ID, apitypes.DataCommitRequest{Confirm: "wrong"}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("commit without the confirm name: %v", err)
	}
	done, err := p.Commit(ctx, admin, testDB(prod), cs.ID, apitypes.DataCommitRequest{Confirm: "orders"})
	if err != nil || done.Status != apitypes.ChangesetCommitted || done.DecidedBy != "admin@x" {
		t.Fatalf("commit: %+v, %v", done, err)
	}
	if _, err := p.Reject(ctx, admin, testDB(adminPerm), cs.ID, apitypes.DataRejectRequest{}); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("rejected a committed changeset: %v", err)
	}
	if got := h.actions(); got != "data.setup,data.propose,data.commit,data.approve" {
		t.Fatalf("audited %s", got)
	}
	if d := h.audits[2].Detail; d == nil || d.Outcome != apitypes.OutcomeOK || d.Rows != 0 {
		t.Fatalf("commit detail: %+v", d)
	}
	if _, err := p.SavedQueries(ctx, agent, testDB(agentPerm)); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("token without a user listed saved queries: %v", err)
	}
}

// A restore can expire a changeset while it is being written: the write is
// audited all the same, and the error says it went through.
func TestCommitOfAnExpiredChangesetIsAudited(t *testing.T) {
	p, h, eng := newTestPanel(t)
	ctx := t.Context()
	if _, err := p.Setup(ctx, admin, testDB(adminPerm)); err != nil {
		t.Fatal(err)
	}
	cs, err := p.CreateChangeset(ctx, agent, testDB(agentPerm), apitypes.DataChangesetRequest{Changes: []apitypes.DataChange{
		{Op: apitypes.DataChangeUpdate, Table: "public.t", Key: map[string]string{"id": "1"}, New: map[string]*string{"v": new("x")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	eng.onCommit = func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.changesets[cs.ID-1].Status = apitypes.ChangesetExpired
	}
	if _, err := p.Commit(ctx, admin, testDB(adminPerm), cs.ID, apitypes.DataCommitRequest{}); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "were written to orders") {
		t.Fatalf("commit of a changeset that expired meanwhile: %v", err)
	}
	if got := h.actions(); got != "data.setup,data.propose,data.commit,data.approve" {
		t.Fatalf("audited %s", got)
	}
}

type masksItself struct{ *fakeEngine }

func (masksItself) MasksItself() {}

// TestChangesetMasked: a changeset touching a sensitive column shows
// masked callers no value of it, in its changes, conflicts or SQL.
func TestChangesetMasked(t *testing.T) {
	p, _, eng := newTestPanel(t)
	old, cur, name := "old@x.io", "cur@x.io", "a"
	newEmail, newName := "new@x.io", "b"
	cs := Changeset{
		ID: 1, Status: apitypes.ChangesetConflict,
		Changes: []apitypes.DataChange{{Op: apitypes.DataChangeUpdate, Table: "public.customers", Key: map[string]string{"id": "1"},
			Old: map[string]*string{"email": &old, "name": &name}, New: map[string]*string{"email": &newEmail, "name": &newName}}},
		Conflicts: []apitypes.DataConflict{{Change: 0, Reason: "changed", Current: map[string]*string{"email": &cur, "name": &name}, Message: "m"}},
		SQL:       "UPDATE customers SET email = 'new@x.io', name = 'b' WHERE id = '1' AND email = 'old@x.io' AND name = 'a'",
	}
	eng.tables = []apitypes.DataTable{{Schema: "public", Name: "customers", Columns: []apitypes.DataColumn{
		{Name: "id", Generated: true, Identity: true}, {Name: "email", Sensitive: true}, {Name: "email_lower", Generated: true}, {Name: "name"},
	}}}
	reached := data.Target{Dial: func(context.Context) (net.Conn, error) { return nil, errors.New("not dialled") }}
	tg := &target[string]{eng: eng, t: reached, db: testDB(apitypes.DataPermission{Sensitive: masked}), sensitive: []apitypes.DataColumnRef{{Schema: "public", Table: "customers", Column: "email"}}}
	out := p.changesetFor(t.Context(), agent, tg, cs)
	ch := out.Changes[0]
	if _, ok := ch.New["email"]; ok || len(ch.Old) != 1 || *ch.New["name"] != "b" || len(out.Conflicts[0].Current) != 1 {
		t.Fatalf("masked changes: %+v %+v", ch, out.Conflicts)
	}
	if strings.Contains(out.SQL, "@") || !strings.HasPrefix(out.SQL, "UPDATE customers SET email = ?") {
		t.Fatalf("masked SQL: %s", out.SQL)
	}
	if _, ok := cs.Changes[0].New["email"]; !ok {
		t.Fatal("masking changed the host's changeset")
	}
	// A column generated from the sensitive one tells its value.
	lower := "old@x.io"
	only := cs
	only.Changes = []apitypes.DataChange{{Op: apitypes.DataChangeUpdate, Table: "public.customers", Key: map[string]string{"id": "1"},
		Old: map[string]*string{"email_lower": &lower, "name": &name}, New: map[string]*string{"name": &newName}}}
	only.Conflicts = []apitypes.DataConflict{{Change: 0, Reason: "changed", Current: map[string]*string{"email_lower": &cur, "name": &name}}}
	if out := p.changesetFor(t.Context(), agent, tg, only); len(out.Changes[0].Old) != 1 || len(out.Conflicts[0].Current) != 1 || strings.Contains(out.SQL, "@") {
		t.Fatalf("a compared column: %+v %+v %s", out.Changes[0], out.Conflicts, out.SQL)
	}
	// So it is on an engine that masks its pages itself.
	lite := &target[string]{db: testDB(apitypes.DataPermission{Sensitive: masked}), eng: masksItself{eng}, t: reached, sensitive: tg.sensitive}
	lite.db.Engine = apitypes.EngineLibSQL
	if out := p.changesetFor(t.Context(), agent, lite, only); len(out.Changes[0].Old) != 1 || len(out.Conflicts[0].Current) != 1 || out.SQL != redactedText {
		t.Fatalf("a compared column on libSQL: %+v %+v %s", out.Changes[0], out.Conflicts, out.SQL)
	}
	// So does a row's key.
	keyed := cs
	keyed.Changes = []apitypes.DataChange{{Op: apitypes.DataChangeUpdate, Table: "public.customers", Key: map[string]string{"email_lower": lower, "id": "1"},
		New: map[string]*string{"name": &newName}}}
	keyed.Conflicts = nil
	if out := p.changesetFor(t.Context(), agent, tg, keyed); len(out.Changes[0].Key) != 1 || *out.Changes[0].New["name"] != "b" || strings.Contains(out.SQL, "@") {
		t.Fatalf("a computed key: %+v %s", out.Changes[0], out.SQL)
	}
	// Without the schema nothing says which columns those are.
	away := &target[string]{eng: eng, db: tg.db, sensitive: tg.sensitive}
	if out := p.changesetFor(t.Context(), agent, away, keyed); len(out.Changes[0].Key) != 0 || len(out.Changes[0].New) != 0 || out.Changes[0].Table != "public.customers" {
		t.Fatalf("without the schema: %+v", out.Changes[0])
	}
	refused := func(message string) string {
		cs := cs
		cs.Conflicts = []apitypes.DataConflict{{Reason: apitypes.ConflictFailed, Message: message}}
		return p.changesetFor(t.Context(), agent, tg, cs).Conflicts[0].Message
	}
	const masked = "the database refused it; its message is masked for you, as it can quote a value"
	const duplicate = "Duplicate entry '7-it's' for key 'b@x.io' for key 'customers.tenant_email'"
	for message, want := range map[string]string{
		// A key over two columns quotes the one the change didn't name.
		duplicate: "Duplicate entry for key 'customers.tenant_email'",
		"Incorrect date value: '1990-13-01' for column 'dob' at row 1":                      "Incorrect date value for column 'dob' at row 1",
		"Column 'email' cannot be null":                                                     "Column 'email' cannot be null",
		`invalid input syntax for type date: "1990-13-01"`:                                  "invalid input syntax for type date",
		`duplicate key value violates unique constraint "customers_email_key"`:              `duplicate key value violates unique constraint "customers_email_key"`,
		`null value in column "email" of relation "customers" violates not-null constraint`: `null value in column "email" of relation "customers" violates not-null constraint`,
		"CONSTRAINT `age` failed for `shop`.`customers`":                                    "CONSTRAINT `age` failed for `shop`.`customers`",
		"Cannot add or update a child row: a foreign key constraint fails (`shop`.`orders`, CONSTRAINT `o1` FOREIGN KEY (`customer`) REFERENCES `customers` (`id`))": "Cannot add or update a child row: a foreign key constraint fails (`shop`.`orders`, CONSTRAINT `o1` FOREIGN KEY (`customer`) REFERENCES `customers` (`id`))",
		"Incorrect integer value: 'secret' for column `shop`.`customers`.`age` at row 1":                                                                             "Incorrect integer value for column `shop`.`customers`.`age` at row 1",
		"canceling statement due to lock timeout": "canceling statement due to lock timeout",
		// Anything else may quote a value, also in words close to the database's.
		`duplicate key value b@x.io violates unique constraint "customers_email_key"`: masked,
		`new row for relation "customers" violates check constraint "k" (email)=(b)`:  masked,
		"Cannot add or update a child row: a foreign key constraint fails for b@x.io": masked,
		"Table has no partition for value 1990":                                       masked,
		`invalid input value for enum "Role": "secret"`:                               masked,
		`"1e999" is out of range for type real`:                                       masked,
	} {
		if got := refused(message); got != want {
			t.Errorf("masked: %q, want %q", got, want)
		}
	}
	marks := tg.sensitive
	tg.sensitive = nil
	if got := refused(duplicate); got != duplicate {
		t.Errorf("without sensitive columns: %q", got)
	}
	tg.sensitive = marks
	tg.db.Perm.Sensitive = visible
	if got := refused(duplicate); got != duplicate {
		t.Errorf("visible: %q", got)
	}
	if out := p.changesetFor(t.Context(), agent, tg, cs); out.SQL != cs.SQL || *out.Changes[0].New["email"] != "new@x.io" {
		t.Fatalf("visible: %+v", out)
	}
}

// Masked callers can't name a computed column beside a sensitive one, not
// as a key either: the conflict would tell its value.
func TestMaskedChangesLeaveOutComputedColumns(t *testing.T) {
	p, _, eng := newTestPanel(t)
	eng.tables = []apitypes.DataTable{{Schema: "public", Name: "customers", PrimaryKey: []string{"id"}, Columns: []apitypes.DataColumn{
		{Name: "id", Generated: true, Identity: true}, {Name: "email", Sensitive: true}, {Name: "email_lower", Generated: true}, {Name: "name"},
	}}}
	tg := &target[string]{eng: eng, db: testDB(apitypes.DataPermission{Sensitive: masked}), sensitive: []apitypes.DataColumnRef{{Schema: "public", Table: "customers", Column: "email"}}}
	v := "a"
	change := func(compared string) []apitypes.DataChange {
		return []apitypes.DataChange{{Op: apitypes.DataChangeUpdate, Table: "public.customers", Key: map[string]string{"id": "1"},
			Old: map[string]*string{"name": &v, compared: &v}, New: map[string]*string{"name": &v}}}
	}
	if err := p.checkSensitiveChanges(t.Context(), Actor{Name: "ada", Kind: "user", UserID: 1}, tg, change("name")); err != nil {
		t.Fatalf("a change of a plain column: %v", err)
	}
	if err := p.checkSensitiveChanges(t.Context(), Actor{Name: "ada", Kind: "user", UserID: 1}, tg, change("email_lower")); err == nil {
		t.Fatal("a masked caller compared a computed column")
	}
	if err := p.checkSensitiveChanges(t.Context(), Actor{Name: "ada", Kind: "user", UserID: 1}, tg, change("id")); err != nil {
		t.Fatalf("a compared identity column: %v", err)
	}
	keyed := change("name")
	keyed[0].Key = map[string]string{"email_lower": "ada@x.io"}
	if err := p.checkSensitiveChanges(t.Context(), Actor{Name: "ada", Kind: "user", UserID: 1}, tg, keyed); err == nil {
		t.Fatal("a masked caller guessed a computed key")
	}
}

func TestBrowseThrottle(t *testing.T) {
	var b browseLog
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const browse = apitypes.AuditDataBrowse
	k := browseKey{browse, "user:1", 1, "public.orders"}
	if !b.due(k, at) || b.due(k, at.Add(time.Minute)) || !b.due(browseKey{browse, "user:1", 1, "public.items"}, at) || !b.due(browseKey{browse, "user:2", 1, "public.orders"}, at) {
		t.Fatal("first browse per actor and table is audited, repeats are not")
	}
	if !b.due(browseKey{apitypes.AuditDataReveal, "user:1", 1, "public.orders"}, at) {
		t.Fatal("a reveal is throttled apart from browsing")
	}
	if !b.due(k, at.Add(browseInterval)) {
		t.Fatal("audited again after the interval")
	}
	for i := range browseLogMax + 10 {
		b.due(browseKey{browse, "user:1", int64(i), "t"}, at.Add(time.Duration(i)*time.Hour))
	}
	if len(b.last) > browseLogMax {
		t.Fatalf("throttle holds %d entries", len(b.last))
	}
}

func TestCutSQL(t *testing.T) {
	long := strings.Repeat("é", apitypes.AuditSQLMaxBytes)
	got := cutSQL(long)
	if len(got) > apitypes.AuditSQLMaxBytes || !strings.HasPrefix(long, got) || len(got) < apitypes.AuditSQLMaxBytes-1 {
		t.Fatalf("cut to %d bytes", len(got))
	}
	if sqlSummary("SELECT *\n  FROM orders") != "SELECT * FROM orders" {
		t.Fatal(sqlSummary("SELECT *\n  FROM orders"))
	}
}

// A bare table name resolves to public's table, else the one schema that
// has it; in several, the caller names the schema.
func TestQualifyTable(t *testing.T) {
	tables := []apitypes.DataTable{
		{Schema: "public", Name: "users"}, {Schema: "audit", Name: "users"},
		{Schema: "shop", Name: "orders"},
		{Schema: "a", Name: "items"}, {Schema: "b", Name: "items"},
	}
	for name, want := range map[string]string{"users": "public.users", "orders": "shop.orders", "missing": "missing", "b.items": "b.items"} {
		if got, err := QualifyTable(tables, name); err != nil || got != want {
			t.Errorf("QualifyTable(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := QualifyTable(tables, "items"); err == nil || !strings.Contains(err.Error(), "a.items, b.items") {
		t.Errorf("an ambiguous name: %v", err)
	}
}

// Marking or unmarking one column keeps marks the caller doesn't know of.
func TestChangeSensitiveMarks(t *testing.T) {
	p, h, _ := newTestPanel(t)
	db := testDB(apitypes.DataPermission{Level: apitypes.LevelWrite, Manage: true, Sensitive: visible})
	a := Actor{Kind: "user", Name: "ada", UserID: 1}
	col := func(name string) apitypes.DataColumnRef {
		return apitypes.DataColumnRef{Schema: "public", Table: "customers", Column: name}
	}
	h.sensitive = []apitypes.DataColumnRef{col("email")}
	for _, step := range []struct {
		req  apitypes.SetSensitiveColumnsRequest
		want []apitypes.DataColumnRef
	}{
		{apitypes.SetSensitiveColumnsRequest{Add: []apitypes.DataColumnRef{col("phone"), col("email")}}, []apitypes.DataColumnRef{col("phone"), col("email")}},
		{apitypes.SetSensitiveColumnsRequest{Remove: []apitypes.DataColumnRef{col("phone")}}, []apitypes.DataColumnRef{col("email")}},
		{apitypes.SetSensitiveColumnsRequest{Columns: []apitypes.DataColumnRef{col("name")}}, []apitypes.DataColumnRef{col("name")}},
		{apitypes.SetSensitiveColumnsRequest{Columns: []apitypes.DataColumnRef{}}, []apitypes.DataColumnRef{}},
	} {
		if got, err := p.SetSensitiveColumns(t.Context(), a, db, step.req); err != nil || !slices.Equal(got, step.want) {
			t.Fatalf("%+v: %v %v", step.req, got, err)
		}
	}
	for _, req := range []apitypes.SetSensitiveColumnsRequest{{}, {Columns: []apitypes.DataColumnRef{}, Add: []apitypes.DataColumnRef{col("email")}}} {
		if _, err := p.SetSensitiveColumns(t.Context(), a, db, req); err == nil {
			t.Errorf("%+v went through", req)
		}
	}
}

// Tables that share rows share their marks: a change of a covered column is
// refused, showing it is audited, and unmarking it in one table unmarks all.
func TestMarksOfTablesThatShareRows(t *testing.T) {
	p, h, eng := newTestPanel(t)
	db := testDB(adminPerm)
	if _, err := p.Setup(t.Context(), admin, db); err != nil {
		t.Fatal(err)
	}
	ref := func(table string) apitypes.DataColumnRef {
		return apitypes.DataColumnRef{Schema: "public", Table: table, Column: "ip"}
	}
	h.sensitive = []apitypes.DataColumnRef{ref("logs"), ref("users")}
	eng.tree = []string{"logs", "logs_old"}
	for _, table := range []string{"logs", "logs_old", "users"} {
		eng.tables = append(eng.tables, apitypes.DataTable{Schema: "public", Name: table, Columns: []apitypes.DataColumn{{Name: "ip"}}})
	}
	eng.revealed = []string{"ip"}

	ip := "10.0.0.1"
	change := []apitypes.DataChange{{Op: apitypes.DataChangeUpdate, Table: "public.logs_old", Key: map[string]string{"id": "1"}, New: map[string]*string{"ip": &ip}}}
	tg := &target[string]{eng: eng, db: testDB(apitypes.DataPermission{Sensitive: masked}), sensitive: h.sensitive}
	if err := p.checkSensitiveChanges(t.Context(), agent, tg, change); CodeOf(err) != apitypes.CodeForbidden {
		t.Errorf("a masked caller's change of a covered column: %v", err)
	}
	if _, err := p.Rows(t.Context(), admin, db, apitypes.DataPageRequest{Table: "public.logs_old", Reveal: true}); err != nil {
		t.Fatal(err)
	}
	if last := h.audits[len(h.audits)-1]; last.Action != apitypes.AuditDataReveal || last.Summary != "revealed public.logs_old: ip" {
		t.Errorf("audited %+v", last)
	}
	left, err := p.SetSensitiveColumns(t.Context(), admin, db, apitypes.SetSensitiveColumnsRequest{Remove: []apitypes.DataColumnRef{ref("logs_old")}})
	if err != nil || !slices.Equal(left, []apitypes.DataColumnRef{ref("users")}) {
		t.Errorf("after unmarking logs_old: %v, %v", left, err)
	}
}

// MongoDB's schema shows a field with a marked path under it as sensitive,
// so unmarking the field unmarks the path. Elsewhere a dot is part of a
// column's own name.
func TestUnmarkAFieldWithAMarkedPath(t *testing.T) {
	col := func(name string) apitypes.DataColumnRef {
		return apitypes.DataColumnRef{Schema: "app", Table: "users", Column: name}
	}
	for engine, left := range map[apitypes.DataEngine][]apitypes.DataColumnRef{
		apitypes.EngineMongoDB: {col("profiles")},
		apitypes.EngineLibSQL:  {col("profile.email"), col("profiles")},
	} {
		p, h, eng := newTestPanel(t)
		h.sensitive = []apitypes.DataColumnRef{col("profile"), col("profile.email"), col("profiles")}
		db := testDB(adminPerm)
		db.Engine = engine
		tg := &target[string]{eng: eng, db: db}
		if err := p.replaceSensitive(t.Context(), tg, apitypes.SetSensitiveColumnsRequest{Remove: []apitypes.DataColumnRef{col("profile")}}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(tg.sensitive, left) {
			t.Errorf("%s: left marked: %v, want %v", engine, tg.sensitive, left)
		}
	}
}

// Two columns marked at the same moment are both kept from masked callers,
// also when the first one's grants take longer to sync than the second's.
func TestMarksAtOnceAreBothGranted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, _, eng := newTestPanel(t)
		eng.tables = []apitypes.DataTable{{Schema: "public", Name: "customers", Columns: []apitypes.DataColumn{{Name: "email"}, {Name: "phone"}}}}
		db := testDB(adminPerm)
		if _, err := p.Setup(t.Context(), admin, db); err != nil {
			t.Fatal(err)
		}
		var hidden []apitypes.DataColumnRef
		took := 10 * time.Second
		eng.onSync = func(cols []apitypes.DataColumnRef) {
			d := took
			took = time.Second
			time.Sleep(d)
			hidden = cols
		}
		var marks sync.WaitGroup
		for _, name := range []string{"email", "phone"} {
			marks.Go(func() {
				req := apitypes.SetSensitiveColumnsRequest{Add: []apitypes.DataColumnRef{{Schema: "public", Table: "customers", Column: name}}}
				if _, err := p.SetSensitiveColumns(t.Context(), admin, db, req); err != nil {
					t.Error(err)
				}
			})
			synctest.Wait()
		}
		marks.Wait()
		if len(hidden) != 2 {
			t.Errorf("the last grants hide %v, not both", hidden)
		}
	})
}
