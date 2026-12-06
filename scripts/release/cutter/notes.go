package main

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// placeholder marks the draft's line that the person cutting the release
// replaces with prose; cut refuses notes that still have it.
const placeholder = "REPLACE THIS LINE"

// sections are the draft's groups, in order, and the commit types in each.
// Commits scoped to the repository's own tooling go to "Docs and repo"
// whatever their type; anything else unknown goes to "Other".
var sections = []struct {
	title string
	types []string
}{
	{"Features", []string{"feat"}},
	{"Fixes", []string{"fix"}},
	{"Performance", []string{"perf"}},
	{"Docs and repo", []string{"docs", "test", "refactor", "chore", "ci", "build", "style"}},
	{"Other", nil},
}

var repoScopes = []string{"dev", "ci", "docs", "repo", "test", "e2e", "agents"}

// section returns the title of the section c belongs in.
func section(c commit) string {
	if slices.Contains(repoScopes, c.scope) {
		return "Docs and repo"
	}
	for _, s := range sections {
		if slices.Contains(s.types, c.typ) {
			return s.title
		}
	}
	return "Other"
}

// upgrade is what the draft's Upgrading section says: the migrations the
// release adds and its node protocol against the last release's.
type upgrade struct {
	migrations             []string // file names, sorted
	protocol, lastProtocol int      // 0 when unknown
}

// draftNotes writes the release notes' draft: a placeholder for the
// highlights, the commits grouped by type with their pull requests, and
// the upgrade facts. commits are newest first, as git log lists them.
func draftNotes(v, last version, commits []commit, up upgrade) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Highlights\n\n%s: a few sentences on what %s brings, for the people who run Dock. Then rewrite the lists below as prose for them, as earlier releases' notes do.\n", placeholder, v)
	for _, s := range sections {
		var lines []string
		for _, c := range slices.Backward(commits) {
			if section(c) != s.title {
				continue
			}
			line := "- " + c.title
			if c.scope != "" {
				line = "- " + c.scope + ": " + c.title
			}
			if c.pr != 0 {
				line += " (#" + strconv.Itoa(c.pr) + ")"
			}
			lines = append(lines, line)
		}
		if len(lines) > 0 {
			fmt.Fprintf(&b, "\n## %s\n\n%s\n", s.title, strings.Join(lines, "\n"))
		}
	}
	b.WriteString("\n## Upgrading\n\n")
	switch n := len(up.migrations); n {
	case 0:
		b.WriteString("- No migrations.\n")
	case 1:
		fmt.Fprintf(&b, "- Migration %s.\n", up.migrations[0])
	default:
		fmt.Fprintf(&b, "- Migrations %s to %s.\n", up.migrations[0], up.migrations[n-1])
	}
	switch up.protocol {
	case 0:
	case up.lastProtocol:
		fmt.Fprintf(&b, "- Node protocol %d, unchanged since %s.\n", up.protocol, last)
	default:
		fmt.Fprintf(&b, "- Node protocol %d (%s had %d).\n", up.protocol, last, up.lastProtocol)
	}
	return b.String()
}

var (
	migrationRE = regexp.MustCompile(`^internal/store/migrations/([0-9]{4})_[^/]+\.sql$`)
	protocolRE  = regexp.MustCompile(`(?m)^\s*(?:const\s+)?Protocol(?:\s+int)?\s*=\s*([0-9]+)`)
)

// migrationNumbers returns the migration numbers among added file paths, sorted.
func migrationNumbers(paths []string) []string {
	var ns []string
	for _, p := range paths {
		if m := migrationRE.FindStringSubmatch(p); m != nil {
			ns = append(ns, m[1])
		}
	}
	slices.Sort(ns)
	return ns
}

// protocolNumber reads Protocol = N from internal/node/remote/protocol.go's
// source; 0 when it isn't there.
func protocolNumber(src string) int {
	m := protocolRE.FindStringSubmatch(src)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}
