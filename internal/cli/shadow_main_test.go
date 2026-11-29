package cli

import (
	"fmt"
	"os"
	"testing"

	"github.com/NordTempo/tempoDock/internal/core"
)

// TestMain fails the package's tests if the permission model disagreed
// with today's checks anywhere (ADR 0080's shadow): the permission matrix
// and lock tests walk every operation, so they check the model too.
func TestMain(m *testing.M) {
	code := m.Run()
	if r := core.ShadowReport(); code == 0 && len(r) > 0 {
		fmt.Fprintln(os.Stderr, "the permission model disagreed with today's checks:")
		for _, d := range r {
			fmt.Fprintf(os.Stderr, "  %d× %s\n", d.Count, d.Check)
		}
		code = 1
	}
	os.Exit(code)
}
