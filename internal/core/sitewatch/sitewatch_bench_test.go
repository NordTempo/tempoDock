package sitewatch

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// BenchmarkWritten is what the forwarder adds per batch for the analytics
// alerts: a batch of 1,000 events, 10 of them errors, counted for spikes
// (ADR 0037). A batch without errors is one bytes.Contains.
func BenchmarkWritten(b *testing.B) {
	var s Service
	// Spiking already, so counting raises nothing (no database here).
	s.alerts.rates = map[int64]*errorRate{3: {spiking: true}}
	ms := now().UnixMilli()
	var batch bytes.Buffer
	for i := range 1000 {
		if i%100 == 0 {
			fmt.Fprintf(&batch, `{"t":%d,"s":3,"sv":40,"rl":981,"k":4,"p":"/cart","n":"boom %d","v":1,"er":{"ty":"TypeError","g":%d}}`, ms, i, i)
		} else {
			fmt.Fprintf(&batch, `{"t":%d,"s":3,"sv":40,"rl":981,"h":"shop.example.com","k":1,"p":"/products/%d","v":%d,"b":"Chrome","o":"macOS","d":"desktop"}`, ms, i, i)
		}
		batch.WriteByte('\n')
	}
	lines := batch.Bytes()
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		s.written(ctx, analytics.WriteResult{}, lines)
	}
}
