package store

import (
	"strings"
	"testing"
	"time"
)

// An org's open issues are read through the index of open ones, so
// resolved ones cost nothing however many were seen since.
func TestOpenErrorIssuesSkipResolvedOnes(t *testing.T) {
	f := newDataFixture(t)
	var id, parent, unused int
	var step string
	err := f.s.DB.QueryRow("EXPLAIN QUERY PLAN "+listOrgOpenErrorIssues, 1, "", "[]", 201).Scan(&id, &parent, &unused, &step)
	if err != nil || !strings.Contains(step, "error_issues_open_seen") {
		t.Fatalf("the open issues are read with %q, %v; want error_issues_open_seen", step, err)
	}
}

// The errors page's queries, the tick's writes and the retention pass's
// read error issues through their indexes, without sorting.
func TestErrorIssueQueryPlans(t *testing.T) {
	f := newDataFixture(t)
	now := time.Now().UTC()
	checkPlans(t, f.s, []planCase{
		{"GetErrorIssueByFingerprint", getErrorIssueByFingerprint, []any{1, "abc"}},
		{"CountServiceErrorIssues", countServiceErrorIssues, []any{1}},
		{"GetErrorTarget", getErrorTarget, []any{1}},
		{"ListOrgErrorIssues", listOrgErrorIssues, []any{1, "production", 1, "[2]", 201}},
		{"ListOrgOpenErrorIssues", listOrgOpenErrorIssues, []any{1, "production", "[2]", 201}},
		{"ListProjectErrorIssues", listProjectErrorIssues, []any{1, "", 0, "[2]", 201}},
		{"ListServiceErrorIssues", listServiceErrorIssues, []any{1, 2, 201}},
		{"ListErrorCounts", listErrorCounts, []any{0, "[1]"}},
		{"ListBusyErrorIssues", listBusyErrorIssues, []any{0, 20, "[1]"}},
		{"ListErrorFacets", listErrorFacets, []any{now, 0, 1, ""}},
		{"GetErrorIssue", getErrorIssue, []any{1}},
		{"ListErrorIssueCounts", listErrorIssueCounts, []any{1, 0}},
		{"ResolveErrorIssue", resolveErrorIssue, []any{now, "a", 1}},
		{"AutoResolveErrorIssues", autoResolveErrorIssues, []any{now, now}},
		{"PruneErrorIssues", pruneErrorIssues, []any{now, now}},
		{"PruneErrorCounts", pruneErrorCounts, []any{0}},
		{"CountReleaseNewErrors", countReleaseNewErrors, []any{1, 3}},
		{"ListFollowContainers", listFollowContainers, []any{1}},
	})
}
