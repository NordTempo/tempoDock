package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The commit a time is judged against is the one that recorded it, under
// the name it had there, not a later one that renamed the row or
// re-recorded another.
func TestRecordedAt(t *testing.T) {
	t.Chdir(t.TempDir())
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Setenv("GIT_DIR", ".git")
	t.Setenv("GIT_WORK_TREE", ".")
	git("init", "-q")
	record := func(rows map[string]bench) string {
		t.Helper()
		if err := writeBaseline(options{baseline: "b.json"}, baseline{}, baseline{Benchmarks: rows}); err != nil {
			t.Fatal(err)
		}
		git("add", "b.json")
		git("commit", "-q", "-m", "record")
		return git("rev-parse", "HEAD")
	}
	first := record(map[string]bench{"core.BenchmarkA/x": {NsOp: 6.696}, "core.BenchmarkB": {NsOp: 100}})
	second := record(map[string]bench{"core.BenchmarkA/x": {NsOp: 6.696}, "core.BenchmarkB": {NsOp: 90}})
	record(map[string]bench{"core/a.BenchmarkX/x": {NsOp: 6.696}, "core.BenchmarkB": {NsOp: 90, AllocsOp: 3}})
	record(map[string]bench{"core/a.BenchmarkX/x": {NsOp: 6.696}, "core.BenchmarkB": {NsOp: 90}, "core.BenchmarkC": {NsOp: 90}})
	for _, c := range []struct {
		name string
		ns   float64
		rev  string
		then string
	}{
		{"core/a.BenchmarkX/x", 6.696, first, "core.BenchmarkA/x"},
		{"core.BenchmarkB", 90, second, "core.BenchmarkB"},
	} {
		rev, then, err := recordedAt("b.json", c.name, c.ns)
		if err != nil || rev != c.rev || then != c.then {
			t.Errorf("recordedAt(%s) = %s %s %v, want %s %s", c.name, rev, then, err, c.rev, c.then)
		}
	}
	if _, _, err := recordedAt("b.json", "core.BenchmarkB", 91); err == nil {
		t.Error("a time nobody recorded has a commit")
	}
}
