package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestADRIndex: the table comes from each record's title and Status
// paragraph, a later record's "Amends" shows on the earlier one's row,
// dated records follow the numbered ones, and the README's prose around
// the table stays.
func TestADRIndex(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("0001-go.md", "# 0001: Go for the daemon\n\nStatus: accepted (decided by the agent); superseded in part by\n[0003](0003-caddy.md) (the proxy part)\n\n## Context\n")
	write("0002-old.md", "# 0002: An old idea\n\nStatus: superseded by [0003](0003-caddy.md#decision) (replaced)\n")
	write("0003-caddy.md", "# 0003: Caddy | the proxy\n\nStatus: accepted (2026-12-06). Amends [0001](0001-go.md): its\nlisteners (see [0002](0002-old.md)). Supersedes [0002](0002-old.md).\n")
	write("2026-12-06-dated.md", "# A dated one\n\nStatus: accepted. Amends [0003](0003-caddy.md).\n")
	write("2026-12-07-later.md", "# Later\n\nStatus: accepted. Supersedes [2026-12-06-dated](2026-12-06-dated.md).\n")
	write("README.md", "# Decisions\n\nIntro prose.\n\n| # | Decision | Status |\n|---|---|---|\n| [0001](0001-go.md) | hand-written | accepted |\n\n## Template\n\nText.\n")

	if changed, err := writeADRIndex(dir); err != nil || !changed {
		t.Fatalf("writeADRIndex: changed %v, %v", changed, err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "README.md"))
	want := "# Decisions\n\nIntro prose.\n\n" + adrIndexNote + "\n\n" +
		"| # | Decision | Status |\n|---|---|---|\n" +
		"| [0001](0001-go.md) | Go for the daemon | accepted; superseded in part by [0003](0003-caddy.md) |\n" +
		"| [0002](0002-old.md) | An old idea | superseded by [0003](0003-caddy.md) |\n" +
		"| [0003](0003-caddy.md) | Caddy \\| the proxy | accepted; amended by [2026-12-06-dated](2026-12-06-dated.md) |\n" +
		"| [2026-12-06-dated](2026-12-06-dated.md) | A dated one | superseded by [2026-12-07-later](2026-12-07-later.md) |\n" +
		"| [2026-12-07-later](2026-12-07-later.md) | Later | accepted |\n" +
		"\n## Template\n\nText.\n"
	if string(got) != want {
		t.Errorf("README.md:\n%s\nwant:\n%s", got, want)
	}
	if changed, err := writeADRIndex(dir); err != nil || changed {
		t.Errorf("second run: changed %v, %v; want no change", changed, err)
	}
}

// TestADRTitles: a numbered record's title carries its number, a dated
// record's doesn't.
func TestADRTitles(t *testing.T) {
	for name, src := range map[string]string{
		"0004-x.md":              "# X\n\nStatus: accepted\n",
		"2026-12-06-x.md":        "# 0004: X\n\nStatus: accepted\n",
		"2026-12-06-nostatus.md": "# X\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readADRs(dir); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// TestADRDuplicateNumber: two records with one number fail the index.
func TestADRDuplicateNumber(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"0004-a.md", "0004-b.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("# 0004: X\n\nStatus: accepted\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := readADRs(dir); err == nil {
		t.Error("no error")
	}
}
