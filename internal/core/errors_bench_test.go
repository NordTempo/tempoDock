package core

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/core/errorissues"
	"github.com/NordTempo/tempoDock/internal/core/logdrains"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

// BenchmarkErrorFollowerLine is what a log follower pays per line to
// find errors when there are none: a lock and errparse's byte scan.
func BenchmarkErrorFollowerLine(b *testing.B) {
	c := &Core{}
	f := &errorFollower{src: &logSource{Source: logdrains.NewSource("shop", "production", "web", 1)}}
	lines := []node.LogLine{
		{Text: `10.0.0.1 - - [07/Nov/2026:12:00:00 +0000] "GET /api/cart HTTP/1.1" 200 612 "-" "Mozilla/5.0"`},
		{Text: `{"level":"info","ts":1730980800.5,"logger":"http.log.access","msg":"handled request","status":200,"duration":0.0012}`},
		{Text: `time=2026-11-07T12:00:00Z level=info msg="cache warm" keys=1200 took=31ms`},
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		f.line(c, lines[i%len(lines)])
		i++
	}
}

// errorBench is a Core (not started) with 50 services in one
// environment, each with an active release.
func errorBench(b *testing.B) (*Core, []int64) {
	ctx := context.Background()
	dir := b.TempDir()
	st := openTestStore(b, filepath.Join(dir, "dock.db"))
	b.Cleanup(func() { _ = st.Close() })
	box, _ := secrets.New(bytes.Repeat([]byte{7}, secrets.KeySize))
	cfg := config.Default()
	cfg.DataDir = dir
	c, err := New(ctx, Options{Config: cfg, Store: st, Secrets: box, Runtime: fake.New(), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := c.CreateProject(ctx, testSystem, apitypes.CreateProjectRequest{Name: "shop"}); err != nil {
		b.Fatal(err)
	}
	var ids []int64
	for i := range 50 {
		svc, err := c.CreateService(ctx, testSystem, EnvRef{"shop", "production"}, apitypes.CreateServiceRequest{Name: fmt.Sprintf("s%d", i), Image: "app:1"})
		if err != nil {
			b.Fatal(err)
		}
		sealed, err := c.sealConfig(relconfig.Config{}, svc.ID, 1)
		if err != nil {
			b.Fatal(err)
		}
		rel, err := st.CreateRelease(ctx, store.CreateReleaseParams{ServiceID: svc.ID, Number: 1, Source: "image", Config: sealed, CreatedBy: "b"})
		if err != nil {
			b.Fatal(err)
		}
		_ = st.ActivateRelease(ctx, store.ActivateReleaseParams{FinishedAt: new(now()), ID: rel.ID})
		ids = append(ids, svc.ID)
	}
	return c, ids
}

// sinkBench adds two errors of each of perService fingerprints to every
// service, as a minute's followers would.
func sinkBench(c *Core, ids []int64, perService int, at time.Time) {
	for _, id := range ids {
		for j := range perService {
			fp := fmt.Sprintf("%016x", j)
			for range 2 {
				c.errorIssues.Add(id, fp, errorissues.Error{Source: apitypes.ErrorFromLogs, Title: "TypeError: x is undefined", Sample: "TypeError: x is undefined\n    at f (/app/a.js:1:1)", Count: 1, First: at, Last: at, Release: 1})
			}
		}
	}
}

// BenchmarkErrorsWrite50 is the tick's write of a minute in which 50
// services each logged two errors of two known issues: 100 issues
// counted in one transaction.
func BenchmarkErrorsWrite50(b *testing.B) {
	c, ids := errorBench(b)
	ctx := context.Background()
	at := time.Now()
	sinkBench(c, ids, 2, at)
	c.errorsTick(ctx, at)
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		sinkBench(c, ids, 2, at)
		b.StartTimer()
		c.errorsTick(ctx, at)
	}
}

// BenchmarkListErrors is the errors page of an org with 50 services and
// 200 open issues seen today: issues, trends and facets.
func BenchmarkListErrors(b *testing.B) {
	c, ids := errorBench(b)
	ctx := context.Background()
	sinkBench(c, ids, 4, time.Now())
	c.errorsTick(ctx, time.Now())
	benchListErrors(b, c)
}

// BenchmarkErrorChanges is the sidebar's count for BenchmarkListErrors'
// org, which every open page asks for: the issues alone.
func BenchmarkErrorChanges(b *testing.B) {
	c, ids := errorBench(b)
	ctx := context.Background()
	sinkBench(c, ids, 4, time.Now())
	c.errorsTick(ctx, time.Now())
	b.ReportAllocs()
	for b.Loop() {
		if got, err := c.ErrorChanges(ctx, testSystem); err != nil || got.Changes != 200 {
			b.Fatalf("changes = %+v, %v; want 200", got, err)
		}
	}
}

// BenchmarkListErrorsSpiking is BenchmarkListErrors with a week of hourly
// counts behind every issue and all 200 spiking: the most usual rates
// the list sums.
func BenchmarkListErrorsSpiking(b *testing.B) {
	c, ids := errorBench(b)
	ctx := context.Background()
	sinkBench(c, ids, 4, time.Now())
	c.errorsTick(ctx, time.Now())
	from, before := errorissues.UsualWindow(time.Now())
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO error_counts (issue_id, hour, count)
		  WITH RECURSIVE hours(h) AS (SELECT ? UNION ALL SELECT h + 3600 FROM hours WHERE h + 3600 < ?)
		  SELECT id, h, 3 FROM error_issues, hours WHERE true ON CONFLICT DO NOTHING`, []any{from, before}},
		{`UPDATE error_issues SET first_seen = ?`, []any{time.Now().Add(-48 * time.Hour).UTC()}},
		{`UPDATE error_counts SET count = 400 WHERE hour >= ?`, []any{before}},
	} {
		if _, err := c.store.DB.ExecContext(ctx, q.sql, q.args...); err != nil {
			b.Fatal(err)
		}
	}
	if list, _ := c.ListErrors(ctx, testSystem, ErrorFilter{}); list.Issues[0].Spike == nil {
		b.Fatal("the issues don't spike")
	}
	benchListErrors(b, c)
}

func benchListErrors(b *testing.B, c *Core) {
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		list, err := c.ListErrors(ctx, testSystem, ErrorFilter{})
		if err != nil || len(list.Issues) != 200 || len(list.Facets) != 50 {
			b.Fatalf("list = %d issues, %d facets, %v", len(list.Issues), len(list.Facets), err)
		}
	}
}
