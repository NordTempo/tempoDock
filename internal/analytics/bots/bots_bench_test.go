package bots

import "testing"

// BenchmarkMatchBrowser is the uncached path for a real browser: every
// catalog token and isbot pattern is tried.
func BenchmarkMatchBrowser(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		Match(browsers[0])
	}
}

// BenchmarkCacheMatch is the path the traffic counter and ingest take for
// a user agent seen before.
func BenchmarkCacheMatch(b *testing.B) {
	var c Cache
	c.Match(browsers[0])
	b.ReportAllocs()
	for b.Loop() {
		c.Match(browsers[0])
	}
}
