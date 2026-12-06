package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPlanMoves(t *testing.T) {
	for _, c := range []struct {
		name    string
		max     int
		files   []string
		gapless bool
		want    []move
	}{
		{"past main already", 152, []string{"0153_a.sql", "0154_b.sql"}, true, nil},
		{"main took the number", 153, []string{"0153_a.sql"}, true, []move{{"0153_a.sql", 153, 154}}},
		{"both move, in order", 153, []string{"0154_b.sql", "0153_a.sql"}, true,
			[]move{{"0153_a.sql", 153, 154}, {"0154_b.sql", 154, 155}}},
		{"a gap in migrations closes", 152, []string{"0155_a.sql"}, true, []move{{"0155_a.sql", 155, 153}}},
		{"a gap in ADRs is fine", 123, []string{"0125-a.md"}, false, nil},
		{"two of the branch's share a number", 123, []string{"0124-b.md", "0124-a.md"}, false,
			[]move{{"0124-b.md", 124, 125}}},
	} {
		if got := planMoves(c.max, c.files, c.gapless); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// TestRenameOrder: no move lands on a file another move has yet to leave.
func TestRenameOrder(t *testing.T) {
	moves := planMoves(153, []string{"0153_add.sql", "0154_add.sql", "0160_x.sql"}, true)
	got := renameOrder(moves)
	want := []move{{"0154_add.sql", 154, 155}, {"0153_add.sql", 153, 154}, {"0160_x.sql", 160, 156}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

// TestRewriteSharedADRNumber: records that shared a number get their own
// headings, and each link's label follows its own target.
func TestRewriteSharedADRNumber(t *testing.T) {
	moves := planMoves(123, []string{"0124-a.md", "0124-b.md", "0124-c.md"}, false)
	rw := newRewriter(nil, moves, protocolChange{})
	for _, c := range []struct{ rel, in, want string }{
		{"docs/decisions/0124-a.md", "# 0124: A\n", "# 0124: A\n"},
		{"docs/decisions/0124-c.md", "# 0124: C\n", "# 0126: C\n"},
		{"x.md", "[0124](0124-a.md), [0124](0124-c.md)\n", "[0124](0124-a.md), [0126](0126-c.md)\n"},
	} {
		if got := rw.line(c.in, c.rel); got != c.want {
			t.Errorf("%s: %q, want %q", c.rel, got, c.want)
		}
	}
}

// TestRewriteWholeNames: a moved stem leaves a longer name alone, and of
// the protocol constants only the branch's move.
func TestRewriteWholeNames(t *testing.T) {
	rw := newRewriter(nil, []move{{"0124-cache.md", 124, 125}}, protocolChange{from: 44, to: 45, names: map[string]bool{"MineProtocol": true}})
	for in, want := range map[string]string{
		"[0124](0124-cache.md) and 0124-cache-policy.md": "[0125](0125-cache.md) and 0124-cache-policy.md",
		"\tMineProtocol = 44":                            "\tMineProtocol = 45",
		"\tMainProtocol = 44 // edited":                  "\tMainProtocol = 44 // edited",
	} {
		if got := rw.line(in, "x.go"); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestPatchPath(t *testing.T) {
	for in, want := range map[string]string{
		"+++ b/internal/x.go":          "internal/x.go",
		"+++ b/my notes.md\t":          "my notes.md",
		`+++ "b/caf\303\251 \"q\".md"`: `café "q".md`,
	} {
		if got, ok := patchPath(in); !ok || got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if _, ok := patchPath("+++ /dev/null"); ok {
		t.Error("/dev/null names a file")
	}
}

func TestProtocolPlan(t *testing.T) {
	for _, c := range []struct {
		name             string
		main, tree, mb   int
		consts           []int
		wantFrom, wantTo int
		wantErr          bool
	}{
		{"untouched", 43, 43, 43, nil, 0, 0, false},
		{"bumped once past main", 43, 44, 43, []int{44}, 44, 44, false},
		{"main took 44 first", 44, 44, 43, []int{44}, 44, 45, false},
		{"rebased, conflict resolved to main's line", 44, 44, 44, []int{44}, 44, 45, false},
		{"main moved past it during the rebase", 45, 45, 45, []int{44}, 44, 46, false},
		{"two bumps", 43, 45, 43, []int{44, 45}, 0, 0, true},
	} {
		from, to, err := protocolPlan(c.main, c.tree, c.mb, c.consts)
		if from != c.wantFrom || to != c.wantTo || (err != nil) != c.wantErr {
			t.Errorf("%s: %d -> %d, %v; want %d -> %d, error %v", c.name, from, to, err, c.wantFrom, c.wantTo, c.wantErr)
		}
	}
}

// TestRenumber: after a rebase onto a main that took the branch's
// migration, ADR and protocol numbers, renumber moves the branch's,
// rewrites the lines the branch added (not main's), and a second run
// changes nothing.
func TestRenumber(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	write := func(name, src string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	readme := "# Decisions\n\n| # | Decision | Status |\n|---|---|---|\n"
	protocol := "package remote\n\nconst (\n\t// 1 is the first.\n\tProtocol = 1\n)\n"

	run("git", "init", "-q", "-b", "main")
	write("internal/store/migrations/0001_a.sql", "-- a\n")
	write("docs/decisions/0001-a.md", "# 0001: A\n\nStatus: accepted\n")
	write("docs/decisions/README.md", readme)
	write("internal/node/remote/protocol.go", protocol)
	run("git", "add", "-A")
	run("git", "commit", "-q", "-m", "base")

	// main takes 0002, ADR 0002 and protocol 2.
	write("internal/store/migrations/0002_main.sql", "-- main\n")
	write("docs/decisions/0002-main.md", "# 0002: Main\n\nStatus: accepted\n")
	write("internal/node/remote/protocol.go", strings.Replace(protocol, "\tProtocol = 1", "\t// 2 adds main's op.\n\tProtocol = 2\n\tMainProtocol = 2", 1))
	write("notes.go", "package x // ADR 0002 is main's\n")
	run("git", "add", "-A")
	run("git", "commit", "-q", "-m", "main's")
	run("git", "update-ref", "refs/remotes/origin/main", "HEAD")

	// The branch, already rebased: the same numbers, conflict resolved by
	// keeping main's Protocol line.
	write("internal/store/migrations/0002_mine.sql", "-- mine\n")
	write("docs/decisions/0002-mine.md", "# 0002: Mine\n\nStatus: accepted. Amends [0001](0001-a.md).\n")
	write("internal/node/remote/protocol.go", strings.Replace(read("internal/node/remote/protocol.go"), "\tProtocol = 2", "\t// 2 adds my op (ADR 0002).\n\tProtocol = 2\n\tMineProtocol = 2", 1))
	// Lines around main's: git may join the hunks (diff.interHunkContext).
	write("notes.go", "// mine\npackage x // ADR 0002 is main's\n// mine\n")
	run("git", "config", "diff.interHunkContext", "3")
	write("store.go", "package x\n\n// migration 0002 adds mine (0002_mine.sql); see ADR 0002,\n// [0002](docs/decisions/0002-mine.md), protocol 2.\n")
	run("git", "add", "-A")
	run("git", "commit", "-q", "-m", "mine")

	var out bytes.Buffer
	changed, err := renumber(dir, "origin/main", &out)
	if err != nil || !changed {
		t.Fatalf("renumber: changed %v, %v", changed, err)
	}
	for _, f := range []string{"internal/store/migrations/0003_mine.sql", "internal/store/migrations/0002_main.sql", "docs/decisions/0003-mine.md", "docs/decisions/0002-main.md"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	if got, want := read("store.go"), "package x\n\n// migration 0003 adds mine (0003_mine.sql); see ADR 0003,\n// [0003](docs/decisions/0003-mine.md), protocol 3.\n"; got != want {
		t.Errorf("store.go:\n%s\nwant:\n%s", got, want)
	}
	if got := read("notes.go"); got != "// mine\npackage x // ADR 0002 is main's\n// mine\n" {
		t.Errorf("main's line changed: %q", got)
	}
	if got, want := read("docs/decisions/0003-mine.md"), "# 0003: Mine\n\nStatus: accepted. Amends [0001](0001-a.md).\n"; got != want {
		t.Errorf("the record: %q, want %q", got, want)
	}
	wantProtocol := "package remote\n\nconst (\n\t// 1 is the first.\n\t// 2 adds main's op.\n\t// 3 adds my op (ADR 0003).\n\tProtocol = 3\n\tMineProtocol = 3\n\tMainProtocol = 2\n)\n"
	if got := read("internal/node/remote/protocol.go"); got != wantProtocol {
		t.Errorf("protocol.go:\n%s\nwant:\n%s", got, wantProtocol)
	}
	if !strings.Contains(read("docs/decisions/README.md"), "| [0003](0003-mine.md) | Mine | accepted |") {
		t.Errorf("index not regenerated:\n%s", read("docs/decisions/README.md"))
	}

	if changed, err := renumber(dir, "origin/main", &out); err != nil || changed {
		t.Errorf("second run: changed %v, %v; want nothing", changed, err)
	}
}
