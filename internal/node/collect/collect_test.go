package collect

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics/ingest"
	"github.com/NordTempo/tempoDock/internal/node"
)

// TestRulesFailureKeepsNoYearlySalts sets analytics on a server whose
// rules can't be saved: it keeps its old rules, so it must keep no yearly
// salts either, on disk too, or a restart would remember visitors on
// rules it never confirmed (ADR 0122). Once the rules save, so do they.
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
	if keys := savedKeys(t, saltsPath); len(keys) != 1 || strings.HasPrefix(keys[0], "y") {
		t.Errorf("salts saved beside unsaved rules: %v, want today's only", keys)
	}
	if err := os.Remove(rulesDir); err != nil {
		t.Fatal(err)
	}
	if err := c.SetAnalytics(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if keys := savedKeys(t, saltsPath); len(keys) != 2 {
		t.Errorf("salts saved with the rules: %v, want today's and 2026's", keys)
	}
}

// savedKeys are the salts file's keys: days, and "y<year>" for years.
func savedKeys(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string][]byte
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
