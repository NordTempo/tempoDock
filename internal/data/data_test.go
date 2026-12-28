package data

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// The grants leave out a generated column beside a sensitive one, so
// databases synced before a column counted as generated are synced again.
func TestGrantsHashCoversGeneratedColumns(t *testing.T) {
	table := func(sensitive, generated bool) []apitypes.DataTable {
		return []apitypes.DataTable{{Schema: "public", Name: "people", Columns: []apitypes.DataColumn{
			{Name: "email", Sensitive: sensitive}, {Name: "email_lower", Generated: generated},
		}}}
	}
	if GrantsHash(table(true, true)) == GrantsHash(table(true, false)) {
		t.Error("the generated column of a table with a sensitive one doesn't change the hash")
	}
	if GrantsHash(table(false, true)) != GrantsHash(table(false, false)) {
		t.Error("without a sensitive column a generated one changes the hash, though not the grants")
	}
}
