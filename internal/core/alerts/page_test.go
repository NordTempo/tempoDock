package alerts

import (
	"slices"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// A page fills past rows the actor can't see, and ends short only when no
// rows are left.
func TestPageAlertsSkipsHiddenRows(t *testing.T) {
	var rows []store.Alert
	for id := int64(10); id >= 1; id-- {
		rows = append(rows, store.Alert{ID: id})
	}
	read := func(before, n int64) ([]store.Alert, error) {
		var out []store.Alert
		for _, r := range rows {
			if r.ID < before && int64(len(out)) < n {
				out = append(out, r)
			}
		}
		return out, nil
	}
	odd := func(r store.Alert) bool { return r.ID%2 == 1 }
	ids := func(as []apitypes.Alert) (out []int64) {
		for _, a := range as {
			out = append(out, a.ID)
		}
		return out
	}
	first, err := Page(2, 0, odd, read)
	if err != nil || !slices.Equal(ids(first), []int64{9, 7}) {
		t.Fatalf("first page = %v, %v; want 9 7", ids(first), err)
	}
	last, _ := Page(2, 2, odd, read)
	if !slices.Equal(ids(last), []int64{1}) {
		t.Fatalf("last page = %v, want 1", ids(last))
	}
}
