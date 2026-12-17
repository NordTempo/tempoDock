package scans

import "testing"

// BenchmarkScanBusy is what image scanning adds to every build, deploy,
// wake and move (ADR 0074): marking it busy and done, with no scan
// running. Budget: under 100 ns, no allocation.
func BenchmarkScanBusy(b *testing.B) {
	s := New(Deps{})
	s.running = true // a kick is a non-blocking send, as while a scanner waits
	b.ReportAllocs()
	for b.Loop() {
		s.Busy()
		s.Done()
	}
}
