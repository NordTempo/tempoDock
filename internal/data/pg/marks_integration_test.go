//go:build integration

package pg

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

// A marked column is masked in every table that holds its rows: through a
// view of a partition, in the tables that inherit it, and in a table whose
// child has it marked.
func TestMaskedPartitions(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	ownerExec(t, ctx, `CREATE TABLE visits (id int, day date, ip text, PRIMARY KEY (id, day)) PARTITION BY RANGE (day);
CREATE TABLE visits_26 PARTITION OF visits FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
INSERT INTO visits VALUES (1, '2026-05-01', '10.0.0.1');
CREATE VIEW visits_ips AS SELECT id, ip FROM visits_26;
CREATE VIEW visits_days AS SELECT id, day FROM visits_26;
CREATE TABLE logs (id int PRIMARY KEY, ip text);
CREATE TABLE logs_old (PRIMARY KEY (id)) INHERITS (logs);
CREATE TABLE logs_older (PRIMARY KEY (id)) INHERITS (logs_old);
INSERT INTO logs_older VALUES (1, '10.0.0.1');
CREATE VIEW logs_ips AS SELECT id, ip FROM logs_older;
CREATE SCHEMA parts;
CREATE TABLE parts.visits_25 (id int NOT NULL, day date NOT NULL, ip text)`)
	defer ownerExec(t, context.Background(), "DROP TABLE visits, logs CASCADE; DROP SCHEMA parts CASCADE")
	tg := maskedTarget(62)
	if _, err := e.Setup(ctx, tg, owner, tg.Reader, tg.Writer); err != nil {
		t.Fatal(err)
	}
	// Its role could read this one before it became a partition.
	if _, err := e.SyncGrants(ctx, tg, owner, nil); err != nil {
		t.Fatal(err)
	}
	ownerExec(t, ctx, "ALTER TABLE visits ATTACH PARTITION parts.visits_25 FOR VALUES FROM ('2025-01-01') TO ('2026-01-01')")
	defer func() { _, _ = e.SyncGrants(context.Background(), tg, owner, nil) }()
	mark := func(table string) data.Call {
		t.Helper()
		c := data.Call{Masked: true, Sensitive: []apitypes.DataColumnRef{{Schema: "public", Table: "visits", Column: "ip"}, {Schema: "public", Table: table, Column: "ip"}}}
		hash, err := e.SyncGrants(ctx, tg, owner, c.Sensitive)
		if err != nil {
			t.Fatal(err)
		}
		if s, err := e.Schema(ctx, tg, c, c.Sensitive); err != nil || data.GrantsHash(s.Tables) != hash {
			t.Fatalf("hash after sync: %s, %v", hash, err)
		}
		return c
	}
	for _, marked := range []string{"logs", "logs_older"} {
		c := mark(marked)
		for sql, want := range map[string]apitypes.DataFrameType{
			"SELECT * FROM visits_days":      apitypes.FrameEnd,
			"SELECT * FROM visits_ips":       apitypes.FrameError,
			"SELECT ip FROM visits_26":       apitypes.FrameError,
			"SELECT ip FROM parts.visits_25": apitypes.FrameError,
			"SELECT id FROM logs_older":      apitypes.FrameEnd,
			"SELECT ip FROM logs":            apitypes.FrameError,
			"SELECT ip FROM logs_older":      apitypes.FrameError,
			"SELECT * FROM logs_ips":         apitypes.FrameError,
		} {
			var last apitypes.DataQueryFrame
			if _, err := e.Query(ctx, tg, c, apitypes.DataQueryRequest{SQL: sql}, func(f apitypes.DataQueryFrame) error { last = f; return nil }); err != nil || last.Type != want {
				t.Errorf("%s marked, %s: %+v %v, want %s", marked, sql, last, err, want)
			}
		}
		for _, table := range []string{"public.logs", "public.logs_older"} {
			for _, e := range []*Engine{e, newEngine(t)} {
				page, err := e.Page(ctx, tg, c, apitypes.DataPageRequest{Table: table, Limit: 1})
				if err != nil || string(page.Rows[0]) != `[1,{"masked":true}]` {
					t.Errorf("%s marked, page of %s: %s %v", marked, table, page.Rows, err)
				}
			}
		}
		if page, err := e.Page(ctx, tg, data.Call{Sensitive: c.Sensitive}, apitypes.DataPageRequest{Table: "public.logs", Limit: 1}); err != nil || !slices.Equal(page.Revealed, []string{"ip"}) {
			t.Errorf("%s marked, shown in logs: %q %v", marked, page.Revealed, err)
		}
		for _, view := range []string{"public.visits_ips", "public.logs_ips"} {
			if _, err := e.Page(ctx, tg, c, apitypes.DataPageRequest{Table: view, Limit: 1}); !errors.Is(err, data.ErrInvalid) {
				t.Errorf("%s marked, page of %s: %v", marked, view, err)
			}
		}
	}
	// A new table is masked at once.
	fresh := newEngine(t)
	c := data.Call{Masked: true, Sensitive: []apitypes.DataColumnRef{{Schema: "public", Table: "logs", Column: "ip"}}}
	for _, table := range []string{"logs", "logs_newer"} {
		if table == "logs_newer" {
			ownerExec(t, ctx, "CREATE TABLE logs_newer (PRIMARY KEY (id)) INHERITS (logs); INSERT INTO logs_newer VALUES (1, '10.0.0.1')")
		}
		page, err := fresh.Page(ctx, tg, c, apitypes.DataPageRequest{Table: "public." + table, Limit: 1})
		if err != nil || string(page.Rows[0]) != `[1,{"masked":true}]` {
			t.Errorf("page of %s: %s %v", table, page.Rows, err)
		}
	}
}

// A child can compute an inherited column from one only it has: its parent
// hides that column too. Another parent's column of the same name doesn't.
func TestMaskedInAParent(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	ownerExec(t, ctx, `CREATE TABLE calls (id int PRIMARY KEY, name text, label text GENERATED ALWAYS AS (upper(name)) STORED);
CREATE TABLE calls_in (ip text, label text GENERATED ALWAYS AS (upper(ip)) STORED, PRIMARY KEY (id)) INHERITS (calls);
INSERT INTO calls_in (id, name, ip) VALUES (1, 'ada', '10.0.0.1');
CREATE TABLE stamped (id int PRIMARY KEY);
CREATE TABLE users_noted (id int PRIMARY KEY, note text);
CREATE TABLE users_all (PRIMARY KEY (id)) INHERITS (users_noted, stamped);
CREATE TABLE jobs_all (note text, PRIMARY KEY (id)) INHERITS (stamped);
INSERT INTO jobs_all VALUES (1, 'shown')`)
	defer ownerExec(t, context.Background(), "DROP TABLE calls, stamped, users_noted CASCADE")
	tg := maskedTarget(63)
	c := data.Call{Masked: true, Sensitive: []apitypes.DataColumnRef{{Schema: "public", Table: "calls_in", Column: "ip"}, {Schema: "public", Table: "users_noted", Column: "note"}}}
	for table, want := range map[string]string{
		"calls":    `[1,"ada",{"masked":true}]`,
		"calls_in": `[1,"ada",{"masked":true},{"masked":true}]`,
		"jobs_all": `[1,"shown"]`,
	} {
		page, err := e.Page(ctx, tg, c, apitypes.DataPageRequest{Table: "public." + table, Limit: 1})
		if err != nil || string(page.Rows[0]) != want {
			t.Errorf("page of %s: %s %v, want %s", table, page.Rows, err, want)
		}
	}
}
