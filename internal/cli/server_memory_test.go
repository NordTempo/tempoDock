package cli

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func TestMemoryUse(t *testing.T) {
	const gib = 1 << 30
	for _, tc := range []struct {
		name string
		s    apitypes.Server
		want string
	}{
		{"never reported", apitypes.Server{}, "-"},
		{"no sample", apitypes.Server{MemoryBytes: 4 * gib}, "? of 4.0 GB"},
		{"sampled", apitypes.Server{MemoryBytes: 4 * gib, Usage: &apitypes.ServerUsage{MemoryUsedBytes: 3 * gib, MemoryTotalBytes: 4 * gib}}, "3.0 GB of 4.0 GB (75%)"},
	} {
		if got := memoryUse(tc.s); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
