package uptime

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// BenchmarkUptimeRecord is one probe result recorded: the minute row's
// upsert and the check's state, for a check that stays up (no alert, no
// event). Every probe costs this. Most of its time is the disk (SQLite's
// WAL writes and checkpoint fsyncs): about 13 µs with the database on
// tmpfs, 38-54 µs on a shared disk, so it is an io= benchmark, gated on
// allocations only (docs/performance.md).
func BenchmarkUptimeRecord(b *testing.B) {
	f := newFixture(b)
	chk := f.check()
	res := node.ProbeResult{Up: true, Status: 200, Latency: 42 * time.Millisecond}
	at := time.Now()
	f.s.RecordProbe(f.ctx, chk, "edge", res, at, true)
	b.Run("io=sqlite", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			f.s.RecordProbe(f.ctx, chk, "edge", res, at, true)
		}
	})
}

// BenchmarkUptimeRollup is the statistics tick's hourly uptime work with
// 50 checks probed every 30 seconds: one hour of minute rows rolled into
// hour rows, and both trims.
func BenchmarkUptimeRollup(b *testing.B) {
	f := newFixture(b)
	n := time.Now()
	end := n.Unix() - Minute
	end -= end % Hour
	for range 50 {
		chk := f.check()
		for m := end - Hour; m < end; m += Minute {
			for range 2 {
				if err := f.st.AddUptimeProbe(f.ctx, store.AddUptimeProbeParams{CheckID: chk.ID, At: m, Up: 1, Total: 1, LatencyMsSum: 40}); err != nil {
					b.Fatal(err)
				}
			}
		}
	}
	// The first pass prepares the statements. Counted, it would make the
	// allocations depend on how many passes the machine fits in.
	if _, err := f.s.rollUp(f.ctx, n, end-Hour); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if got, err := f.s.rollUp(f.ctx, n, end-Hour); err != nil || got != end {
			b.Fatalf("rolled up to %d, %v", got, err)
		}
	}
}
