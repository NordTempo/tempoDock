package core

import (
	"fmt"
	"os"
	"testing"
)

// TestMain runs the package's tests and fails them if the permission
// model disagreed with today's checks anywhere (ADR 0080's shadow): every
// test of a permission path is part of the equivalence test.
func TestMain(m *testing.M) {
	code := m.Run()
	if r := ShadowReport(); code == 0 && len(r) > 0 {
		fmt.Fprintln(os.Stderr, "the permission model disagreed with today's checks:")
		for _, d := range r {
			fmt.Fprintf(os.Stderr, "  %d× %s\n", d.Count, d.Check)
		}
		code = 1
	}
	os.Exit(code)
}
