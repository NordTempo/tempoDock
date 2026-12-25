//go:build !integration

package core

// SQLite's allocator has one lock per process, so more than four unit
// tests at once only queue for it: twelve take as long as four. The
// integration tests wait for containers instead, and run at go test's
// default.
func init() { parallelTests = 4 }
