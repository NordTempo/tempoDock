package pg

import (
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A mark follows its column through the tables that share rows, and stops
// where a table has a column of its own by that name. What a table computes
// its own way shows in its parent too.
func TestMarksFollowSharedColumns(t *testing.T) {
	ls, err := parseLinks([]byte(`[
  {"child": ["public", "users"], "parent": ["public", "base"], "own": ["name"]},
  {"child": ["public", "users_old"], "parent": ["public", "users"]},
  {"child": ["public", "orders"], "parent": ["public", "base"], "own": ["name"]},
  {"child": ["public", "logs_new"], "parent": ["public", "logs"], "own": ["ip"], "computed": ["host"]}]`))
	if err != nil {
		t.Fatal(err)
	}
	for marked, want := range map[string][]string{
		"users.name":         {"users.name", "users_old.name"},
		"users_old.name":     {"users.name", "users_old.name"},
		"orders.name":        {"orders.name"},
		"orders.created_at":  {"base.created_at", "orders.created_at", "users.created_at", "users_old.created_at"},
		"logs_new.ip":        {"logs.host", "logs_new.host", "logs_new.ip"},
		"somewhere.password": {"somewhere.password"},
	} {
		table, column, _ := strings.Cut(marked, ".")
		var got []string
		for c := range ls.marks([]apitypes.DataColumnRef{{Schema: "public", Table: table, Column: column}}).cols {
			got = append(got, c.name+"."+c.column)
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("%s marked covers %v, want %v", marked, got, want)
		}
	}
}
