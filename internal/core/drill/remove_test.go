package drill

import (
	"path/filepath"
	"testing"

	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

// A table that holds a service's or a release's ID and isn't in
// deletes would keep a removed drill service's rows, or fail its
// removal on the foreign key.
func TestDeletesCoverForeignKeys(t *testing.T) {
	st := storetest.Open(t, filepath.Join(t.TempDir(), "dock.db"))
	t.Cleanup(func() { _ = st.Close() })
	deleted := map[string]bool{}
	for _, d := range deletes {
		deleted[d.table] = true
	}
	rows, err := st.DB.QueryContext(t.Context(), `SELECT m.name, f."from", f."table", f.on_delete
		FROM sqlite_master m, pragma_foreign_key_list(m.name) f WHERE m.type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var table, col, parent, onDelete string
		if err := rows.Scan(&table, &col, &parent, &onDelete); err != nil {
			t.Fatal(err)
		}
		unlinked := table == "backups" && col == "restored_to" // deleteRows deletes the restore first
		if (parent == "services" || parent == "releases") && !deleted[table] && !unlinked && onDelete != "CASCADE" && onDelete != "SET NULL" {
			t.Errorf("%s.%s references %s: add %s to deletes", table, col, parent, table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
