package checks

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// longCommentBudget is the number of comment lines wider than
// maxCommentWidth left in the Go sources (2026-12-04: lines
// extended in place, the pattern this holds back; rewrap one when you
// touch its paragraph). TestCommentsFitTheLine fails above it, and below it
// so that a fixed line lowers it and no new one slips into the gap.
const longCommentBudget = 27

// maxCommentWidth is the widest a comment line may be, a tab counting 4.
// Comments here wrap near 72; an edit that extends a line instead of
// rewrapping its paragraph leaves one far past it.
const maxCommentWidth = 100

// TestCommentsFitTheLine counts comment lines wider than maxCommentWidth
// in tracked Go files (web/src/ui/copy.unit.test.ts checks the UI's). A
// comment edited in place grows a long line; rewrap the paragraph instead.
func TestCommentsFitTheLine(t *testing.T) {
	comment := regexp.MustCompile(`^\s*//`)
	var found []string
	for _, f := range trackedFiles(t, "*.go") {
		if strings.HasPrefix(f, "third_party/") {
			continue
		}
		src, err := os.ReadFile(repoRoot + "/" + f)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(bytes.NewReader(src))
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for n := 1; sc.Scan(); n++ {
			line := strings.ReplaceAll(sc.Text(), "\t", "    ")
			if comment.MatchString(line) && len([]rune(line)) > maxCommentWidth {
				found = append(found, fmt.Sprintf("%s:%d", f, n))
			}
		}
	}
	switch {
	case len(found) > longCommentBudget:
		t.Errorf("%d comment lines are wider than %d columns, over the budget of %d. Rewrap the paragraph you edited "+
			"(a generated file's comes from its source, like a query's comment in internal/store/queries):\n%s",
			len(found), maxCommentWidth, longCommentBudget, strings.Join(found, "\n"))
	case len(found) < longCommentBudget:
		t.Errorf("%d comment lines are wider than %d columns, under the budget of %d: lower longCommentBudget to %d",
			len(found), maxCommentWidth, longCommentBudget, len(found))
	}
}

// trackedFiles lists the files git tracks that match the pathspecs,
// relative to the root.
func trackedFiles(t *testing.T, specs ...string) []string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"ls-files", "--"}, specs...)...)
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(out))
}
