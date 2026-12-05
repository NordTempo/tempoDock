package analytics

import (
	"testing"
	"time"
)

// A year before keeps the range's length, even around 29 February.
func TestPreviousYearKeepsLength(t *testing.T) {
	from := time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC).UnixMilli()
	to := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	prev, ok := DashboardQuery{Query: Query{From: from, To: to}, Compare: CompareYear}.Previous()
	if !ok || prev.To-prev.From != to-from || prev.From != time.Date(2023, 3, 1, 0, 0, 0, 0, time.UTC).UnixMilli() {
		t.Errorf("year before [%d, %d) = [%d, %d), want a day from 2023-03-01", from, to, prev.From, prev.To)
	}
}
