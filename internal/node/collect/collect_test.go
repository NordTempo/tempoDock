package collect

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics/ingest"
	"github.com/NordTempo/tempoDock/internal/node"
)

// TestRulesFailureKeepsNoYearlySalts sets analytics on a server whose
// rules can't be saved: it keeps its old rules, so it must keep no yearly
// salt either, or it would remember visitors on rules it never confirmed
// (ADR 0122). Once the rules save, the yearly salt is in; a restart drops
// it again until the next hand-out.
func TestRulesFailureKeepsNoYearlySalts(t *testing.T) {
	dir := t.TempDir()
	saltsPath, rulesDir := filepath.Join(dir, "salts.json"), filepath.Join(dir, "rules")
	salts, err := ingest.OpenSalts(saltsPath)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := ingest.OpenRules(filepath.Join(rulesDir, "rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	c := &Collector{Salts: salts, Rules: rules, Now: func() time.Time { return now }}
	cfg := node.AnalyticsConfig{
		Salts:     map[int64][]byte{ingest.Day(now): bytes.Repeat([]byte{1}, ingest.SaltBytes)},
		YearSalts: map[int][]byte{2026: bytes.Repeat([]byte{2}, ingest.SaltBytes)},
		Sites:     map[int64]node.SiteRules{3: {Remember: true}},
	}
	// A file where the rules' directory should be: saving them fails.
	if err := os.WriteFile(rulesDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.SetAnalytics(context.Background(), cfg); err == nil {
		t.Fatal("rules saved into a file")
	}
	if salts.Remembers(now) {
		t.Error("a yearly salt beside rules that didn't save")
	}
	if err := os.Remove(rulesDir); err != nil {
		t.Fatal(err)
	}
	if err := c.SetAnalytics(context.Background(), cfg); err != nil || !salts.Remembers(now) {
		t.Fatalf("set with saved rules: %v, remembers %v", err, salts.Remembers(now))
	}
	restarted, err := ingest.OpenSalts(saltsPath)
	if err != nil || restarted.Remembers(now) {
		t.Errorf("a restart brought back the yearly salt (%v)", err)
	}
}
