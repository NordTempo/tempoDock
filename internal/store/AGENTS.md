# internal/store

- A migration that moves existing rows gets a test that migrates a
  database holding those rows (`openBefore` in `data_test.go`).
- Filter "open" subsets through partial indexes
  (`WHERE revoked_at IS NULL`).
- A query gets a comment above it when its name doesn't say everything
  (what it returns, ordering, who uses it).
- Writes that read first go through `Store.Tx`, which takes the write lock
  up front.
- Tests open a migrated database with `storetest.Open(t, path)`, far
  faster than `store.Open` on an empty file.
