// Package sorted sorts slices by a comparison, in a few hundred bytes of
// code per element type. slices.SortFunc and slices.SortStableFunc compile
// a whole sort for each, about 20 KB with a struct's.
package sorted

import (
	"slices"
	"sort"
)

// By sorts s as compare says, like slices.SortFunc: the order of equal
// elements isn't kept.
func By[S ~[]E, E any](s S, compare func(a, b E) int) {
	sort.Slice(s, func(i, j int) bool { return compare(s[i], s[j]) < 0 })
}

// CopyBy is a copy of s, sorted as StableBy does.
func CopyBy[S ~[]E, E any](s S, compare func(a, b E) int) S {
	out := slices.Clone(s)
	StableBy(out, compare)
	return out
}

// StableBy sorts s as compare says and keeps the order of equal elements,
// like slices.SortStableFunc.
func StableBy[S ~[]E, E any](s S, compare func(a, b E) int) {
	sort.SliceStable(s, func(i, j int) bool { return compare(s[i], s[j]) < 0 })
}
