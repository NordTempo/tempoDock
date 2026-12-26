package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// budgetNow is the tests' "now": two days after day0, at noon.
var budgetNow = day0.Add(2*24*time.Hour + 12*time.Hour)

// arriving is n page views for site, received at when.
func arriving(site int64, when time.Time, n int) []analytics.Event {
	out := make([]analytics.Event, n)
	for i := range out {
		out[i] = at(uint64(i+1), 0, "/")
		out[i].Site, out[i].Time = site, when.UnixMilli()
	}
	return out
}

// recording is a replay chunk for site received at when, of about size
// bytes that don't compress.
func recording(site int64, segment uint64, when time.Time, size int) analytics.ReplayChunk {
	noise := make([]byte, size/2)
	_, _ = rand.Read(noise)
	ch := chunk(1, segment, 0, when.Sub(day0), `[{"timestamp":1,"data":"`+hex.EncodeToString(noise)+`"}]`)
	ch.Site = site
	return ch
}

// events counts site's rows.
func events(t *testing.T, s *Store, site int64) (n int) {
	t.Helper()
	if err := s.db.QueryRow("SELECT count(*) FROM events WHERE site_id = $1", uint32(site)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A site keeps its budget of events a day and no more, however many
// arrive: a day of batches at many times the budget leaves exactly the
// budget, the site is named once, another site is not held back, a
// restart remembers what the day already took, and the next day starts
// over.
func TestSiteDayEventBudget(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "a.duckdb")
	open := func(now time.Time) *Store {
		s, err := Open(ctx, path, Options{MemoryLimit: 128 << 20})
		if err != nil {
			t.Fatal(err)
		}
		s.now = func() time.Time { return now }
		return s
	}
	lim := analytics.StoreLimits{SiteDayEvents: 5000, SiteDayReplayBytes: -1, MaxBytes: -1}
	day := utcDay(budgetNow)

	s := open(day)
	var written, rejected int
	var named []int64
	pos := uint64(0)
	for hour := range 24 {
		now := day.Add(time.Duration(hour) * time.Hour)
		s.now = func() time.Time { return now }
		pos++
		res, err := s.WriteLimited(ctx, "server-1", pos, arriving(1, now, 1000), nil, lim)
		if err != nil {
			t.Fatal(err)
		}
		written, rejected, named = written+res.Written, rejected+res.Rejected, append(named, res.OverBudget...)
	}
	if written != 5000 || rejected != 19000 || events(t, s, 1) != 5000 {
		t.Fatalf("a day at 24,000 events with a budget of 5,000: %d written, %d rejected, %d kept", written, rejected, events(t, s, 1))
	}
	if !slices.Equal(named, []int64{1}) {
		t.Fatalf("the site should be named over its budget once: %v", named)
	}
	if res, err := s.WriteLimited(ctx, "server-1", 100, arriving(2, day.Add(23*time.Hour), 10), nil, lim); err != nil || res.Written != 10 || res.Rejected != 0 {
		t.Fatalf("another site the same day: %+v, %v", res, err)
	}
	// A batch sent again counts for nothing.
	if res, err := s.WriteLimited(ctx, "server-1", 100, arriving(2, day.Add(23*time.Hour), 10), nil, lim); err != nil || res.Written != 0 || res.Rejected != 0 {
		t.Fatalf("the batch again: %+v, %v", res, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open(day.Add(23*time.Hour + 30*time.Minute))
	if res, err := s.WriteLimited(ctx, "server-1", 101, arriving(1, day.Add(23*time.Hour), 10), nil, lim); err != nil || res.Written != 0 || res.Rejected != 10 {
		t.Fatalf("after a restart the same day: %+v, %v", res, err)
	}
	next := day.Add(24*time.Hour + time.Minute)
	s.now = func() time.Time { return next }
	if res, err := s.WriteLimited(ctx, "server-1", 102, arriving(1, next, 10), nil, lim); err != nil || res.Written != 10 {
		t.Fatalf("the next day: %+v, %v", res, err)
	}
	_ = s.Close()
}

// A site keeps its budget of replay bytes a day: chunks past it are
// dropped and counted, and nothing of them reaches the disk.
func TestSiteDayReplayBudget(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	s.now = func() time.Time { return budgetNow }
	lim := analytics.StoreLimits{SiteDayEvents: -1, SiteDayReplayBytes: 100 << 10, MaxBytes: -1}
	var written, rejected int
	for i := range 20 {
		res, err := s.WriteReplayLimited(ctx, "replay:server:1", uint64(i+1), []analytics.ReplayChunk{recording(1, uint64(i+1), budgetNow, 30<<10)}, nil, lim)
		if err != nil {
			t.Fatal(err)
		}
		written, rejected = written+res.Written, rejected+res.Rejected
	}
	// What is on disk decides: the file passes the budget by less than
	// the one chunk that took it there, and the rest are dropped.
	fi, err := os.Stat(filepath.Join(s.replayDir(), replayFile(1, utcDay(budgetNow))))
	if err != nil || written == 0 || rejected == 0 || written+rejected != 20 || fi.Size() > lim.SiteDayReplayBytes+40<<10 {
		t.Fatalf("20 chunks of about 30 KB with a budget of %d: %d written, %d rejected, the day's file %d bytes, %v", lim.SiteDayReplayBytes, written, rejected, fi.Size(), err)
	}
	if res, err := s.WriteReplayLimited(ctx, "replay:server:1", 21, []analytics.ReplayChunk{recording(2, 99, budgetNow, 30<<10)}, nil, lim); err != nil || res.Written != 1 {
		t.Fatalf("another site: %+v, %v", res, err)
	}
}

// Over its size the store drops the oldest days of replays first, one at
// a time and only as many as it takes; then old raw events; and never
// anything of today, whatever the size asked for.
func TestStoreKeepsWithinItsSize(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	s.now = func() time.Time { return budgetNow }
	today := utcDay(budgetNow)
	days := []time.Time{day0.Add(time.Hour), day0.Add(25 * time.Hour), budgetNow}
	for i, when := range days {
		if _, _, err := s.WriteReplay(ctx, "replay:server:1", uint64(i+1), []analytics.ReplayChunk{recording(1, uint64(i+1), when, 400<<10), recording(2, uint64(i+10), when, 400<<10)}, nil); err != nil {
			t.Fatal(err)
		}
		write(t, s, "server-1", uint64(i+1), arriving(1, when, 50)...)
	}
	replayDays := func() (out []string) {
		rows, err := s.db.Query("SELECT DISTINCT strftime(day, '%Y-%m-%d') FROM replay_chunks ORDER BY 1")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var d string
			_ = rows.Scan(&d)
			out = append(out, d)
		}
		return out
	}
	used, err := s.usedBytes(ctx)
	if err != nil || used < 3*800<<10 {
		t.Fatalf("used: %d, %v", used, err)
	}

	// A little under what is used: the oldest day of replays is enough.
	if err := s.keepWithin(ctx, used-100<<10, today); err != nil {
		t.Fatal(err)
	}
	if got := replayDays(); !slices.Equal(got, []string{"2026-03-03", "2026-03-04"}) {
		t.Fatalf("replay days after a small cut: %v", got)
	}
	for _, site := range []string{"1", "2"} {
		if _, err := os.Stat(filepath.Join(s.replayDir(), site, "2026-03-02")); !os.IsNotExist(err) {
			t.Fatalf("site %s's oldest day is still on disk: %v", site, err)
		}
	}
	if n := events(t, s, 1); n != 150 {
		t.Fatalf("events went before the replays did: %d left", n)
	}

	// Next to nothing: every day but today goes, replays and then raw
	// events once they are rolled up; today stays.
	if err := s.BuildRollups(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.keepWithin(ctx, 1, today); err != nil {
		t.Fatal(err)
	}
	if got := replayDays(); !slices.Equal(got, []string{"2026-03-04"}) {
		t.Fatalf("replay days with no room: %v", got)
	}
	var todays, older int
	if err := s.db.QueryRow("SELECT count(*) FILTER (ts >= $1), count(*) FILTER (ts < $1) FROM events", today).Scan(&todays, &older); err != nil {
		t.Fatal(err)
	}
	if todays != 50 || older >= 100 {
		t.Fatalf("events with no room: %d of today (want 50), %d older (the oldest day's 50 should be gone)", todays, older)
	}
}

// holdCheckpoints leaves a read open that is older than a replaced cursor,
// as a source's every later batch replaces its own: DuckDB refuses every
// CHECKPOINT until the returned func ends the read.
func holdCheckpoints(t *testing.T, db *sql.DB) (end func()) {
	t.Helper()
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO cursors VALUES ('another', 1)")
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow("SELECT count(*) FROM cursors").Scan(&n); err != nil {
		t.Fatal(err)
	}
	exec("INSERT OR REPLACE INTO cursors VALUES ('another', 2)")
	if _, err := db.Exec("CHECKPOINT"); err == nil {
		t.Fatal("CHECKPOINT ran beside an older read: this test needs it refused")
	}
	return func() { _ = tx.Rollback() }
}

// captureLog returns what the test logs through slog's default logger.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &logged
}

// walBytes is the size of the write-ahead log of the database at path.
func walBytes(path string) int64 {
	fi, err := os.Stat(path + ".wal")
	if err != nil {
		return 0
	}
	return fi.Size()
}

// A write is answered as stored, with the errors it saw first, when the
// size check after it can't run; the check is due again at every next
// write, logged once, until it empties the write-ahead log. A write that
// isn't stored is an error and leaves the batch to be sent again.
func TestWriteIsStoredWhenItsSizeCheckFails(t *testing.T) {
	ctx := context.Background()
	logged := captureLog(t)
	s := open(t)
	s.now = func() time.Time { return budgetNow }

	end := holdCheckpoints(t, s.db)
	batch := []analytics.Event{at(1, 0, "/"), boom(1, time.Minute, big, "x of 1")}
	res, err := s.WriteLimited(ctx, "server-1", 1, batch, nil, analytics.StoreLimits{})
	if err != nil || res.Written != 2 || len(res.NewErrors) != 1 || res.NewErrors[0].Group != groupHex(big) {
		t.Fatalf("a stored batch whose size check failed: %+v, %v", res, err)
	}
	if res, err := s.WriteLimited(ctx, "server-1", 1, batch, nil, analytics.StoreLimits{}); err != nil || res.Written != 0 {
		t.Fatalf("the batch again: %+v, %v", res, err)
	}
	if res, err := s.WriteReplayLimited(ctx, "replay:server:1", 1, []analytics.ReplayChunk{recording(1, 1, budgetNow, 1<<10)}, nil, analytics.StoreLimits{}); err != nil || res.Written != 1 {
		t.Fatalf("stored chunks whose size check failed: %+v, %v", res, err)
	}
	for i := range 20 {
		if _, err := s.WriteLimited(ctx, "server-1", uint64(i+2), arriving(1, budgetNow, 1), nil, analytics.StoreLimits{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(logged.String(), "level=WARN"); n != 1 {
		t.Errorf("23 failed checks in a row were logged %d times, want once:\n%s", n, logged)
	}
	if walBytes(s.path) == 0 {
		t.Fatal("the write-ahead log is empty though no checkpoint could run")
	}

	end()
	if _, err := s.WriteLimited(ctx, "server-1", 22, arriving(1, budgetNow, 1), nil, analytics.StoreLimits{}); err != nil {
		t.Fatal(err)
	}
	if n := walBytes(s.path); n != 0 {
		t.Errorf("the first write after the read ended left %d bytes in the write-ahead log", n)
	}
	if n := events(t, s, 1); n != 22 {
		t.Errorf("%d events kept, want each of 22 once", n)
	}

	if _, err := s.db.Exec("ALTER TABLE events RENAME TO gone"); err != nil {
		t.Fatal(err)
	}
	if res, err := s.WriteLimited(ctx, "server-1", 23, arriving(1, budgetNow, 1), nil, analytics.StoreLimits{}); err == nil {
		t.Errorf("a batch that couldn't be written was answered as stored: %+v", res)
	}
	if pos, err := s.Cursor(ctx, "server-1"); err != nil || pos != 22 {
		t.Errorf("the cursor after a failed write: %d, %v; want 22", pos, err)
	}
}

// A store over its size drops nothing it couldn't measure first; the next
// write that can drops the old days, even once its caller is gone, and
// keeps today's.
func TestSizeIsKeptAfterACheckFailed(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	s.now = func() time.Time { return budgetNow }
	for i, when := range []time.Time{day0, budgetNow} {
		if _, _, err := s.WriteReplay(ctx, "replay:server:1", uint64(i+1), []analytics.ReplayChunk{recording(1, uint64(i+1), when, 1<<10)}, nil); err != nil {
			t.Fatal(err)
		}
	}
	replays := func() (n int) {
		if err := s.db.QueryRow("SELECT count(*) FROM replay_chunks").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	small := analytics.StoreLimits{MaxBytes: 1}

	end := holdCheckpoints(t, s.db)
	s.budget.writes = sizeCheckEvery
	if _, err := s.WriteLimited(ctx, "server-1", 1, arriving(1, budgetNow, 1), nil, small); err != nil {
		t.Fatal(err)
	}
	if n := replays(); n != 2 {
		t.Fatalf("%d of 2 recordings left by a check that couldn't measure the store", n)
	}
	end()
	if !s.sizeDue() {
		t.Fatal("the check isn't due at the next write")
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	s.checkSize(gone, small.MaxBytes, utcDay(budgetNow))
	if n := replays(); n != 1 {
		t.Fatalf("%d recordings left with no room, want today's one", n)
	}
	if n := events(t, s, 1); n != 1 {
		t.Fatalf("%d of today's events left, want 1", n)
	}
}

// The next write checks again only when nothing could be measured: a day
// that can't be dropped waits its turn, so days never go faster than the
// size asks for, and is logged each time.
func TestAfterSizeCheck(t *testing.T) {
	refused := fmt.Errorf("%w: refused", errNotMeasured)
	for _, tc := range []struct {
		name                   string
		err                    error
		writes, failed, logged int
	}{
		{"kept", nil, 0, 0, 0},
		{"not measured", refused, sizeCheckEvery, 3, 1},
		{"not dropped", errors.New("drop the oldest day"), 0, 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			var writes, failed int
			for range 3 {
				writes = 0
				afterSizeCheck(tc.err, &writes, &failed)
			}
			if n := strings.Count(logged.String(), "level=WARN"); writes != tc.writes || failed != tc.failed || n != tc.logged {
				t.Errorf("after 3 checks: %d writes, %d failed, logged %d times, want %d, %d and %d", writes, failed, n, tc.writes, tc.failed, tc.logged)
			}
		})
	}
}
