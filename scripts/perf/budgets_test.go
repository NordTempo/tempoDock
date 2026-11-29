package main

import "testing"

// A re-recorded baseline shows its limit's move: a raise warns, a cut is
// info, an unchanged one prints nothing.
func TestBudgetChanges(t *testing.T) {
	o := options{checks: []string{"binary", "bench"}}
	old := baseline{BinaryBytes: 60 << 20, Benchmarks: map[string]bench{"a": {AllocsOp: 4}, "b": {AllocsOp: 4}}}
	cur := baseline{BinaryBytes: 66 << 20, Benchmarks: map[string]bench{"a": {AllocsOp: 5}, "b": {AllocsOp: 3}}}
	type want struct {
		check string
		r     result
	}
	for _, c := range []struct {
		old, cur baseline
		want     []want
	}{
		{old, cur, []want{{"binary size budget", warn}, {"bench allocs baselines raised", warn}}},
		{cur, old, []want{{"binary size budget", info}, {"bench allocs baselines raised", warn}}},
		{cur, cur, nil},
	} {
		rows := budgetChanges(o, c.old, c.cur)
		if len(rows) != len(c.want) {
			t.Fatalf("rows = %+v, want %+v", rows, c.want)
		}
		for i, w := range c.want {
			if rows[i].check != w.check || rows[i].result != w.r {
				t.Errorf("row %d = %+v, want %s %s", i, rows[i], w.check, w.r)
			}
		}
	}
}
