package traffic

import (
	"fmt"
	"testing"
)

// BenchmarkCounterAdd is the node's cost per proxied request on a counted
// route: parsing Caddy's line and counting it.
func BenchmarkCounterAdd(b *testing.B) {
	lines := make([][]byte, 64)
	for i := range lines {
		lines[i] = line("shop.example.com", "GET", fmt.Sprintf("/products/%d?ref=home", i), 200)
		// Caddy appends the user agent for the bot counts (ADR 0116) and
		// the fetch's destination for the page loads (ADR 0119).
		lines[i] = append(lines[i][:len(lines[i])-2], `,"ua":"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36","dest":"document","purpose":""}`+"\n"...)
	}
	c := NewCounter()
	if c.Add(lines[0]); len(c.hosts) != 1 {
		b.Fatal("the line doesn't parse")
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		c.Add(lines[i%len(lines)])
		i++
	}
}
