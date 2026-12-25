package sorted

import (
	"cmp"
	"slices"
	"testing"
)

func TestStableByKeepsEqualElementsInOrder(t *testing.T) {
	type item struct{ key, at int }
	s := make([]item, 0, 100)
	for i := range 100 {
		s = append(s, item{(i * 7) % 5, i})
	}
	byKey := func(a, b item) int { return cmp.Compare(a.key, b.key) }
	want := slices.Clone(s)
	slices.SortStableFunc(want, byKey)
	StableBy(s, byKey)
	if !slices.Equal(s, want) {
		t.Errorf("got %v, want %v", s, want)
	}
	By(s, func(a, b item) int { return cmp.Compare(b.at, a.at) })
	if s[0].at != 99 || s[99].at != 0 {
		t.Errorf("By left %v first and %v last", s[0], s[99])
	}
}
