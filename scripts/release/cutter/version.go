package main

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
)

// version is a release version, vX.Y.Z. Pre-releases are left out: cut
// makes releases only.
type version struct{ major, minor, patch int }

var versionRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// parseVersion reads vX.Y.Z; anything else, pre-releases included, is not one.
func parseVersion(s string) (version, bool) {
	m := versionRE.FindStringSubmatch(s)
	if m == nil {
		return version{}, false
	}
	n := func(s string) int { i, _ := strconv.Atoi(s); return i }
	return version{n(m[1]), n(m[2]), n(m[3])}, true
}

func (v version) String() string { return fmt.Sprintf("v%d.%d.%d", v.major, v.minor, v.patch) }

func (v version) compare(w version) int {
	return cmp.Or(cmp.Compare(v.major, w.major), cmp.Compare(v.minor, w.minor), cmp.Compare(v.patch, w.patch))
}

// releaseTags returns the release versions among tag names, newest first.
func releaseTags(names []string) []version {
	var vs []version
	for _, n := range names {
		if v, ok := parseVersion(n); ok {
			vs = append(vs, v)
		}
	}
	slices.SortFunc(vs, func(a, b version) int { return b.compare(a) })
	return vs
}

// commit is a conventional commit subject, "type(scope)!: title (#N)".
type commit struct {
	typ, scope, title string
	breaking          bool
	pr                int // 0 without one
}

var (
	conventionalRE = regexp.MustCompile(`^([a-z]+)(?:\(([^)]*)\))?(!)?: (.+)$`)
	prRE           = regexp.MustCompile(` \(#([0-9]+)\)$`)
)

var breakingRE = regexp.MustCompile(`(?m)^BREAKING[ -]CHANGE: `)

// parseCommit reads a commit's subject and body; one that isn't
// conventional keeps its whole subject as the title and no type. A
// BREAKING CHANGE footer in the body makes it breaking, as a "!" does.
func parseCommit(subject, body string) commit {
	c := commit{title: subject}
	if m := prRE.FindStringSubmatch(subject); m != nil {
		c.pr, _ = strconv.Atoi(m[1])
		c.title = subject[:len(subject)-len(m[0])]
	}
	if m := conventionalRE.FindStringSubmatch(c.title); m != nil {
		c.typ, c.scope, c.breaking, c.title = m[1], m[2], m[3] == "!", m[4]
	}
	c.breaking = c.breaking || breakingRE.MatchString(body)
	return c
}

// nextVersion is the version after last for these commits: a feat (or a
// breaking change while Dock is 0.x) bumps the minor version, anything
// else the patch. From 1.0 on a breaking change bumps the major.
func nextVersion(last version, commits []commit) version {
	minor, major := false, false
	for _, c := range commits {
		major = major || c.breaking && last.major > 0
		minor = minor || c.typ == "feat" || c.breaking
	}
	switch {
	case major:
		return version{last.major + 1, 0, 0}
	case minor:
		return version{last.major, last.minor + 1, 0}
	}
	return version{last.major, last.minor, last.patch + 1}
}
