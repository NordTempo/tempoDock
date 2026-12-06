package main

import (
	"bufio"
	"cmp"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// renumber moves this branch's migration, ADR and node protocol numbers
// past main's (scripts/dev/renumber; scripts/ci/numbering.sh is the check
// it answers). Parallel branches each take main's highest + 1, so after a
// rebase two migrations can share a number. renumber gives the branch's
// the next free numbers, renames the files, rewrites the references on
// the lines the branch added (main's own lines keep meaning main's
// records), and regenerates what the numbers feed: sqlc's code and the
// ADR index. A second run finds nothing to do.

const (
	migrationDir = "internal/store/migrations"
	protocolFile = "internal/node/remote/protocol.go"
)

var (
	migrationFileRe = regexp.MustCompile(`^(\d{4})_.*\.sql$`)
	// Protocol = 43 in a const block, or const Protocol int = 43.
	protocolLineRe  = regexp.MustCompile(`(?m)^(\s*(?:const\s+)?Protocol(?:\s+int)?\s*=\s*)(\d+)`)
	protocolConstRe = regexp.MustCompile(`(?m)\b(\w*Protocol)(?:\s+int)?\s*=\s*(\d+)\b`)
)

// renumberCommand runs `check renumber [-base REV]`.
func renumberCommand(args []string) int {
	fs := flag.NewFlagSet("renumber", flag.ExitOnError)
	base := fs.String("base", "origin/main", "main's tip, whose numbers the branch's move past")
	_ = fs.Parse(args)
	root := mustRoot()
	if _, err := renumber(root, *base, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "renumber:", err)
		return 1
	}
	return 0
}

// renumber moves the branch's numbers past base's and reports whether it
// changed anything; it prints each change to out.
func renumber(root, base string, out io.Writer) (bool, error) {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, "renumber: "+format+"\n", args...) }
	mb, err := git(root, "merge-base", base, "HEAD")
	if err != nil {
		return false, err
	}
	b := branch{root: root, base: base, mb: mb}
	migrations, err := b.moves(migrationDir, migrationFileRe, true)
	if err != nil {
		return false, err
	}
	adrs, err := b.moves(adrDir, adrFileRe, false)
	if err != nil {
		return false, err
	}
	pc, err := b.protocolMove()
	if err != nil {
		return false, err
	}
	from, to := pc.from, pc.to
	if len(migrations) == 0 && len(adrs) == 0 && from == to && !pc.advertise {
		say("nothing to move; this branch's numbers are past %s's", base)
		return false, nil
	}

	migrations, adrs = renameOrder(migrations), renameOrder(adrs)
	// Nothing is written until every destination is known to be free.
	for _, kind := range []struct {
		dir   string
		moves []move
	}{{migrationDir, migrations}, {adrDir, adrs}} {
		sources := map[string]bool{}
		for _, m := range kind.moves {
			sources[m.file] = true
		}
		for _, m := range kind.moves {
			if exists(filepath.Join(root, kind.dir, m.newFile())) && !sources[m.newFile()] {
				return false, fmt.Errorf("%s/%s would move to %s, which exists: move it by hand", kind.dir, m.file, m.newFile())
			}
		}
	}

	added, err := b.addedLines()
	if err != nil {
		return false, err
	}
	rw := newRewriter(migrations, adrs, pc)
	var rewritten []string
	for _, file := range slices.Sorted(maps.Keys(added)) {
		changed, err := rw.rewrite(filepath.Join(root, file), file, added[file])
		if err != nil {
			return false, err
		}
		if changed {
			rewritten = append(rewritten, file)
		}
	}
	if from != to || pc.advertise {
		p := filepath.Join(root, protocolFile)
		src, err := os.ReadFile(p)
		if err != nil {
			return false, err
		}
		set := protocolLineRe.ReplaceAll(src, []byte("${1}"+strconv.Itoa(to)))
		if string(set) != string(src) {
			if err := os.WriteFile(p, set, 0o644); err != nil {
				return false, err
			}
			if !slices.Contains(rewritten, protocolFile) {
				rewritten = append(rewritten, protocolFile)
			}
		}
		if from != to {
			say("node protocol %d -> %d", from, to)
		} else {
			say("Protocol = %d, which this branch's constants name", to)
		}
	}
	for _, kind := range []struct {
		dir   string
		label string
		moves []move
	}{{migrationDir, "migration", migrations}, {adrDir, "ADR", adrs}} {
		for _, m := range kind.moves {
			from, to := path.Join(kind.dir, m.file), path.Join(kind.dir, m.newFile())
			if err := b.rename(from, to); err != nil {
				return false, err
			}
			if i := slices.Index(rewritten, from); i >= 0 {
				rewritten[i] = to
			}
			say("%s %s -> %s", kind.label, m.file, m.newFile())
		}
	}
	if len(rewritten) > 0 {
		say("references on this branch's lines in %s", strings.Join(rewritten, ", "))
	}
	if len(adrs) > 0 {
		if _, err := writeADRIndex(filepath.Join(root, adrDir)); err != nil {
			return true, err
		}
		say("regenerated %s/README.md", adrDir)
	}
	if _, err := os.Stat(filepath.Join(root, "internal/store/sqlc.yaml")); err == nil && len(migrations) > 0 {
		// The schema is the migrations in name order: another order can
		// change sqlc's models.
		tool, err := sqlcTool()
		if err != nil {
			return true, err
		}
		cmd := exec.Command(tool[0], append(tool[1:], "generate")...)
		cmd.Dir = filepath.Join(root, "internal/store")
		if o, err := cmd.CombinedOutput(); err != nil {
			return true, fmt.Errorf("sqlc generate: %w: %s", err, o)
		}
		say("regenerated sqlc's code")
	}
	return true, nil
}

// move is one of the branch's numbered files and the number it moves to.
type move struct {
	file string // the file's name, "0153_traffic.sql"
	from int
	to   int
}

// newFile is the file's name with its new number.
func (m move) newFile() string { return fmt.Sprintf("%04d", m.to) + m.file[4:] }

// renameOrder orders moves so none lands on a file another has yet to
// leave: the moves keep the files' order, so those going up go from the
// highest down, then those going down from the lowest up.
func renameOrder(moves []move) []move {
	var up, down []move
	for _, m := range moves {
		if m.to > m.from {
			up = append(up, m)
		} else {
			down = append(down, m)
		}
	}
	slices.Reverse(up)
	return append(up, down...)
}

// planMoves returns the moves that put files (the branch's numbered files)
// past mainMax, in their order: none when they are past it already and,
// for gapless kinds, run from mainMax+1 without gaps. Files sharing a
// number all move.
func planMoves(mainMax int, files []string, gapless bool) []move {
	nums := map[string]int{}
	for _, f := range files {
		nums[f], _ = strconv.Atoi(f[:4])
	}
	files = slices.SortedFunc(slices.Values(files), func(a, b string) int {
		return cmp.Or(cmp.Compare(nums[a], nums[b]), cmp.Compare(a, b))
	})
	ok := true
	for i, f := range files {
		n := nums[f]
		if n <= mainMax || gapless && n != mainMax+1+i || i > 0 && n == nums[files[i-1]] {
			ok = false
		}
	}
	if ok {
		return nil
	}
	var moves []move
	for i, f := range files {
		if to := mainMax + 1 + i; to != nums[f] {
			moves = append(moves, move{file: f, from: nums[f], to: to})
		}
	}
	return moves
}

// protocolPlan returns the protocol the branch claims and the one it
// moves to (equal when it stays): the branch claims the Protocol it set
// (tree differs from its merge base) and the value of each protocol
// constant it added: a new constant gates a new op, which only the next
// protocol serves, even when a rebase left it below main's. One claim
// moves to main's + 1.
func protocolPlan(pMain, pTree, pMB int, newConsts []int) (from, to int, err error) {
	claims := map[int]bool{}
	if pTree != pMB {
		claims[pTree] = true
	}
	for _, v := range newConsts {
		claims[v] = true
	}
	switch len(claims) {
	case 0:
		return 0, 0, nil
	case 1:
		for c := range claims {
			return c, pMain + 1, nil
		}
	}
	return 0, 0, fmt.Errorf("this branch claims node protocols %v; a change moves the protocol once, to %d: fix it by hand", slices.Sorted(maps.Keys(claims)), pMain+1)
}

// branch reads what this branch adds on top of main.
type branch struct {
	root, base, mb string
}

// moves plans the moves for the numbered files (named by re) the branch
// adds to dir.
func (b branch) moves(dir string, re *regexp.Regexp, gapless bool) ([]move, error) {
	onMain, err := gitNames(b.root, "ls-tree", "-z", "--name-only", b.base, "--", dir+"/")
	if err != nil {
		return nil, err
	}
	mainMax := 0
	for _, f := range onMain {
		if m := re.FindStringSubmatch(path.Base(f)); m != nil && path.Dir(f) == dir {
			mainMax = max(mainMax, atoi(m[1]))
		}
	}
	added, err := b.addedFiles(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range added {
		// Only the directory's own files: the store embeds those, and the
		// index lists those.
		if path.Dir(f) == dir && re.MatchString(path.Base(f)) {
			files = append(files, path.Base(f))
		}
	}
	return planMoves(mainMax, files, gapless), nil
}

// addedFiles lists the files under dir the branch adds: committed,
// staged, unstaged or untracked.
func (b branch) addedFiles(dir string) ([]string, error) {
	diff, err := gitNames(b.root, "diff", "-z", "--name-only", "--diff-filter=A", "--no-renames", b.mb, "--", dir)
	if err != nil {
		return nil, err
	}
	untracked, err := gitNames(b.root, "ls-files", "-z", "--others", "--exclude-standard", "--", dir)
	return slices.Concat(diff, untracked), err
}

// protocolChange is what renumber does to the node protocol.
type protocolChange struct {
	from, to  int             // the protocol the branch claims and where it moves (equal: it stays)
	names     map[string]bool // the constants the branch added, which move with it
	advertise bool            // Protocol must be set to to
}

// protocolMove plans the node protocol's change.
func (b branch) protocolMove() (protocolChange, error) {
	if fi, err := os.Lstat(filepath.Join(b.root, protocolFile)); err != nil {
		return protocolChange{}, nil // no node protocol here
	} else if !fi.Mode().IsRegular() {
		return protocolChange{}, fmt.Errorf("%s is not a regular file", protocolFile)
	}
	at := func(rev string) (int, error) {
		var src []byte
		if rev == "" {
			src, _ = os.ReadFile(filepath.Join(b.root, protocolFile))
		} else {
			s, err := git(b.root, "show", rev+":"+protocolFile)
			if err != nil {
				return -1, nil // not on that side
			}
			src = []byte(s)
		}
		if m := protocolLineRe.FindSubmatch(src); m != nil {
			return atoi(string(m[2])), nil
		}
		return -1, fmt.Errorf("%s at %s: no Protocol = N to read", protocolFile, cmp.Or(rev, "the working tree"))
	}
	var p [3]int
	for i, rev := range []string{b.base, "", b.mb} {
		v, err := at(rev)
		if err != nil {
			return protocolChange{}, err
		}
		p[i] = v
	}
	pMain, pTree, pMB := p[0], p[1], p[2]
	if pMain < 0 || pMB < 0 {
		return protocolChange{}, nil
	}
	onMain, inTree := b.protocolConsts(b.base), b.protocolConsts("")
	pc := protocolChange{names: map[string]bool{}}
	var added []int
	for name, v := range inTree {
		if _, ok := onMain[name]; !ok && name != "Protocol" {
			added = append(added, v)
			pc.names[name] = true
		}
	}
	var err error
	if pc.from, pc.to, err = protocolPlan(pMain, pTree, pMB, added); err != nil {
		return protocolChange{}, err
	}
	pc.advertise = pc.to != 0 && pTree != pc.to
	return pc, nil
}

// protocolConsts returns the *Protocol = N constants in the remote
// package's non-test files at rev ("" for the working tree).
func (b branch) protocolConsts(rev string) map[string]int {
	args := []string{"grep", "-h", "-E", "-e", `Protocol([[:space:]]+int)?[[:space:]]*=[[:space:]]*[0-9]`}
	if rev == "" {
		args = slices.Insert(args, 1, "--untracked")
	} else {
		args = append(args, rev)
	}
	// No match is an error to git grep: no constants.
	out, _ := git(b.root, append(args, "--", "internal/node/remote/*.go", ":!*_test.go")...)
	consts := map[string]int{}
	for _, m := range protocolConstRe.FindAllStringSubmatch(out, -1) {
		consts[m[1]] = atoi(m[2])
	}
	return consts
}

// addedLines maps each file the branch adds or changes to the line
// numbers (from 1) it added; nil means every line (an untracked file).
func (b branch) addedLines() (map[string]map[int]bool, error) {
	// Explicit prefixes and unjoined hunks: diff.noprefix,
	// diff.interHunkContext and friends can't change the format.
	out, err := gitRaw(b.root, "diff", "-U0", "--inter-hunk-context=0", "--no-color", "--no-ext-diff", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/", b.mb)
	if err != nil {
		return nil, err
	}
	lines := map[string]map[int]bool{}
	var file string
	// The current hunk's body still to come, and the new file's line the
	// next added or context line is.
	oldLeft, newLeft, at := 0, 0, 0
	hunk := regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		l := sc.Text()
		if oldLeft > 0 || newLeft > 0 {
			// A body line, whatever it looks like ("+++ b/x" is an added "++ b/x").
			switch {
			case strings.HasPrefix(l, "-"):
				oldLeft--
			case strings.HasPrefix(l, "+"):
				lines[file][at] = true
				newLeft, at = newLeft-1, at+1
			case strings.HasPrefix(l, " "): // context
				oldLeft, newLeft, at = oldLeft-1, newLeft-1, at+1
			}
			continue
		}
		switch {
		case strings.HasPrefix(l, "+++ "):
			file = ""
			if name, ok := patchPath(l); ok {
				file = name
				lines[file] = map[int]bool{}
			}
		case file != "" && strings.HasPrefix(l, "@@"):
			m := hunk.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			oldLeft, newLeft, at = 1, 1, atoi(m[2])
			if m[1] != "" {
				oldLeft = atoi(m[1])
			}
			if m[3] != "" {
				newLeft = atoi(m[3])
			}
		}
	}
	untracked, err := gitNames(b.root, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	for _, f := range untracked {
		lines[f] = nil
	}
	return lines, nil
}

// patchPath returns the file a diff's "+++ b/NAME" line names: git ends a
// name with a space in a tab, and quotes one with special characters.
func patchPath(l string) (string, bool) {
	name := strings.TrimSuffix(strings.TrimPrefix(l, "+++ "), "\t")
	if strings.HasPrefix(name, `"`) {
		unq, err := strconv.Unquote(name)
		if err != nil {
			return "", false
		}
		name = unq
	}
	return strings.CutPrefix(name, "b/")
}

// rename moves a file, through git when git tracks it.
func (b branch) rename(from, to string) error {
	if _, err := git(b.root, "ls-files", "--error-unmatch", "--", from); err == nil {
		_, err := git(b.root, "mv", "--", from, to)
		return err
	}
	return os.Rename(filepath.Join(b.root, from), filepath.Join(b.root, to))
}

// rewriter rewrites the references on a line to the numbers that moved.
type rewriter struct {
	stems      map[string]string // "0153_traffic" -> "0154_traffic", "0124-x" -> "0125-x"
	stemRe     *regexp.Regexp    // a whole stem: not the start of a longer name
	migrations map[int]int       // number -> number, for "migration NNNN"
	adrs       map[int]int       // number -> number, for "ADR NNNN"
	adrFiles   map[string]move   // a moved record by its old path, for its heading
	adrFrom    map[int]int       // a moved record's new number -> its old, for link labels
	from, to   int               // the node protocol
	names      map[string]bool   // the constants that move with it
}

var (
	migrationWordRe = regexp.MustCompile(`(?i)\b(migrations? )(\d{4})\b`)
	adrWordRe       = regexp.MustCompile(`\b(ADRs? )(\d{4})\b`)
	adrLabelRe      = regexp.MustCompile(`\[(\d{4})\]\(((?:[^)\s]*/)?)(\d{4})-`)
	adrTitleLineRe  = regexp.MustCompile(`^# (\d{4}):`)
	protocolWordRe  = regexp.MustCompile(`(?i)\b(protocols? )(\d+)\b`)
	protocolAddsRe  = regexp.MustCompile(`\b(\d+)( adds\b)`)
	protocolSetRe   = regexp.MustCompile(`\b(\w*Protocol)((?:\s+int)?\s*=\s*)(\d+)\b`)
)

func newRewriter(migrations, adrs []move, pc protocolChange) *rewriter {
	rw := &rewriter{
		migrations: map[int]int{}, adrs: map[int]int{}, adrFiles: map[string]move{}, adrFrom: map[int]int{},
		stems: map[string]string{}, from: pc.from, to: pc.to, names: pc.names,
	}
	var pairs []string
	for _, m := range migrations {
		pairs = append(pairs, strings.TrimSuffix(m.file, ".sql"), strings.TrimSuffix(m.newFile(), ".sql"))
		if _, ok := rw.migrations[m.from]; !ok {
			rw.migrations[m.from] = m.to
		}
	}
	for _, m := range adrs {
		pairs = append(pairs, strings.TrimSuffix(m.file, ".md"), strings.TrimSuffix(m.newFile(), ".md"))
		if _, ok := rw.adrs[m.from]; !ok {
			rw.adrs[m.from] = m.to
		}
		rw.adrFiles[path.Join(adrDir, m.file)] = m
		rw.adrFrom[m.to] = m.from
	}
	var alts []string
	for i := 0; i < len(pairs); i += 2 {
		rw.stems[pairs[i]] = pairs[i+1]
		alts = append(alts, regexp.QuoteMeta(pairs[i]))
	}
	if len(alts) > 0 {
		// Longest first, and never the start of a longer name: 0124-cache
		// doesn't touch 0124-cache-policy.
		slices.SortFunc(alts, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
		rw.stemRe = regexp.MustCompile(`\b(` + strings.Join(alts, "|") + `)([^\w-]|$)`)
	}
	return rw
}

// rewrite rewrites the given lines of the file at p (rel from the root;
// nil lines means all of them) and reports whether it changed it.
func (rw *rewriter) rewrite(p, rel string, only map[int]bool) (bool, error) {
	// A link would rewrite its target, which may be no file of the branch.
	if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
		return false, nil
	}
	src, err := os.ReadFile(p)
	if err != nil {
		return false, err
	}
	lines := strings.SplitAfter(string(src), "\n")
	changed := false
	for i, l := range lines {
		if only != nil && !only[i+1] {
			continue
		}
		if nl := rw.line(l, rel); nl != l {
			lines[i], changed = nl, true
		}
	}
	if !changed {
		return false, nil
	}
	return true, os.WriteFile(p, []byte(strings.Join(lines, "")), 0o644)
}

// line rewrites one line of the file rel.
func (rw *rewriter) line(l, rel string) string {
	if rw.stemRe != nil {
		l = rw.stemRe.ReplaceAllStringFunc(l, func(s string) string {
			m := rw.stemRe.FindStringSubmatch(s)
			return rw.stems[m[1]] + m[2]
		})
	}
	l = renumberMatches(migrationWordRe, l, rw.migrations, "%04d")
	l = renumberMatches(adrWordRe, l, rw.adrs, "%04d")
	// A moved record's heading takes its own new number: records that
	// shared a number move to different ones.
	if m, ok := rw.adrFiles[rel]; ok {
		l = renumberMatches(adrTitleLineRe, l, map[int]int{m.from: m.to}, "%04d")
	}
	// A link's label follows its target, which the stems moved.
	l = adrLabelRe.ReplaceAllStringFunc(l, func(s string) string {
		m := adrLabelRe.FindStringSubmatch(s)
		if from, ok := rw.adrFrom[atoi(m[3])]; ok && from == atoi(m[1]) {
			return "[" + m[3] + "](" + m[2] + m[3] + "-"
		}
		return s
	})
	if rw.from != rw.to {
		p := map[int]int{rw.from: rw.to}
		l = renumberMatches(protocolWordRe, l, p, "%d")
		// Only the branch's own constants: main's keep the protocol
		// that serves their op.
		l = protocolSetRe.ReplaceAllStringFunc(l, func(s string) string {
			m := protocolSetRe.FindStringSubmatch(s)
			if (m[1] == "Protocol" || rw.names[m[1]]) && atoi(m[3]) == rw.from {
				return m[1] + m[2] + strconv.Itoa(rw.to)
			}
			return s
		})
		if rel == protocolFile {
			l = renumberMatches(protocolAddsRe, l, p, "%d")
		}
	}
	return l
}

// renumberMatches replaces the number in each match of re (its last
// group with digits, the other groups kept) found in moved.
func renumberMatches(re *regexp.Regexp, l string, moved map[int]int, format string) string {
	if len(moved) == 0 {
		return l
	}
	return re.ReplaceAllStringFunc(l, func(s string) string {
		m := re.FindStringSubmatchIndex(s)
		// The number is the group made of digits only.
		for g := len(m)/2 - 1; g >= 1; g-- {
			num := s[m[2*g]:m[2*g+1]]
			if n, err := strconv.Atoi(num); err == nil {
				if to, ok := moved[n]; ok {
					return s[:m[2*g]] + fmt.Sprintf(format, to) + s[m[2*g+1]:]
				}
				return s
			}
		}
		return s
	})
}

// atoi parses digits the regular expressions matched.
func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
