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
// otherwise; 0 is go test's own default. parallel_test.go sets it for the
// unit tests.
var parallelTests int

// TestMain runs the package's tests and fails them if the permission
// model disagreed with today's checks anywhere (ADR 0080's shadow): every
// test of a permission path is part of the equivalence test.
func TestMain(m *testing.M) {
	flag.Parse()
	explicit := false
	flag.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "test.parallel" })
	if !explicit && parallelTests > 0 && parallelTests < runtime.GOMAXPROCS(0) {
		if err := flag.Set("test.parallel", strconv.Itoa(parallelTests)); err != nil {
			panic(err)
		}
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
