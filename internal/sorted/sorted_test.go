package sorted

import (
	"cmp"
	"slices"
	"testing"
)

func TestStableByKeepsEqualElementsInOrder(t *testing.T) {
	type item struct{ key, at int }
	byKey := func(a, b item) int { return cmp.Compare(a.key, b.key) }
	for _, n := range []int{0, 1, shortLen, shortLen + 1, 200} {
		s := make([]item, n)
		for i := range s {
			s[i] = item{(i * 7) % 5, i}
		}
		want := slices.Clone(s)
		slices.SortStableFunc(want, byKey)
		StableBy(s, byKey)
		if !slices.Equal(s, want) {
			t.Errorf("%d elements: got %v, want %v", n, s, want)
		}
		By(s, func(a, b item) int { return cmp.Compare(b.at, a.at) })
		if !slices.IsSortedFunc(s, func(a, b item) int { return cmp.Compare(b.at, a.at) }) {
			t.Errorf("By left %d elements unsorted: %v", n, s)
		}
	}
}
