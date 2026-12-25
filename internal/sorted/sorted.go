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
	if !short(s, compare) {
		sort.Slice(s, func(i, j int) bool { return compare(s[i], s[j]) < 0 })
	}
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
	if !short(s, compare) {
		sort.SliceStable(s, func(i, j int) bool { return compare(s[i], s[j]) < 0 })
	}
}

// shortLen is the longest slice sorted without allocating, in about ten
// microseconds at most.
const shortLen = 64

// short sorts a slice of a few elements in place, without allocating. It
// reports false for a longer one, which it leaves alone.
func short[E any](s []E, compare func(a, b E) int) bool {
	if len(s) > shortLen {
		return false
	}
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && compare(s[j], s[j-1]) < 0; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return true
}
