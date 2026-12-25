package store_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

// TestListServiceStatsSkipsNoPoint compares a service's points with the
// ones added, where some minutes have only other services' rows, some have
// none, and a clock that was ahead left some far in the future.
func TestListServiceStatsSkipsNoPoint(t *testing.T) {
	st := storetest.Open(t, filepath.Join(t.TempDir(), "dock.db"))
	t.Cleanup(func() { _ = st.Close() })

	const start, year = int64(1_800_000_000), int64(365 * 24 * 3600)
	minute := func(n int64) int64 { return start + n*60 }
	points := map[int64][]int64{
		1: {minute(0), minute(1), minute(2), minute(5), minute(6), minute(40), minute(41), minute(43), minute(44) + 50*year, minute(46) + 50*year},
		2: {minute(0), minute(1), minute(2), minute(3), minute(4), minute(5), minute(6), minute(7), minute(42), minute(43)},
		3: {minute(-3), minute(3)},
		4: {},
	}
	add := func(res, at, service, cpu int64) {
		t.Helper()
		if err := st.AddServiceStats(t.Context(), store.AddServiceStatsParams{
			Res: res, At: at, ServiceID: service, ServerID: 1, Cpu: cpu, Memory: cpu + 1, IoRead: cpu + 2, IoWrite: cpu + 3,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for service, times := range points {
		for i, at := range times {
			add(60, at, service, service*100+int64(i))
		}
		add(600, start, service, 9000+service)
	}

	for service, times := range points {
		for _, since := range []int64{0, minute(0), minute(0) + 1, minute(3), minute(6) + 59, minute(43) + 1, minute(60) + 50*year} {
			var want []store.ListServiceStatsRow
			for i, at := range times {
				if cpu := service*100 + int64(i); at >= since {
					want = append(want, store.ListServiceStatsRow{At: at, Cpu: cpu, Memory: cpu + 1, IoRead: cpu + 2, IoWrite: cpu + 3})
				}
			}
			got, err := st.ListServiceStats(t.Context(), store.ListServiceStatsParams{Res: 60, At: since, ServiceID: service})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, want) {
				t.Errorf("service %d since %d:\n got %v\nwant %v", service, since, got, want)
			}
		}
	}
}
