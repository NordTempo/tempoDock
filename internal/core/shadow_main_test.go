package core

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"testing"
)

// parallelTests is how many tests run at once unless -parallel says
// otherwise. SQLite's allocator has one lock per process, so more only
// queue for it: twelve take as long as four. A test that sets a package
// variable, or measures the whole process (goroutines, the shadow report),
// doesn't call t.Parallel: Go runs those first, one at a time.
const parallelTests = 4

// TestMain runs the package's tests and fails them if the permission
// model disagreed with today's checks anywhere (ADR 0080's shadow): every
// test of a permission path is part of the equivalence test.
func TestMain(m *testing.M) {
	flag.Parse()
	parallel := flag.Lookup("test.parallel").Value
	if parallel.String() == strconv.Itoa(runtime.GOMAXPROCS(0)) && runtime.GOMAXPROCS(0) > parallelTests {
		_ = parallel.Set(strconv.Itoa(parallelTests))
	}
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
