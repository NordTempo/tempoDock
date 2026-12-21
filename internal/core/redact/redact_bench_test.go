package redact

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
)

// benchValues are the values of a realistic service environment: a few
// of them too short to mask.
func benchValues() []string {
	values := []string{
		"production", "info",
		"postgres://shop:Zx8vQ2mN4pL7wR1t@postgres:5432/shop?sslmode=disable",
		"redis://:aS9dF3gH6jK2@redis:6379/0",
		"sk_fake_51HxQ2bK8mN3pL9rT4vW7yZ0aC5dE6fG",
		"c2VjcmV0LXNlc3Npb24ta2V5LWZvci1iZW5jaA",
	}
	for i := range 11 {
		values = append(values, fmt.Sprintf("value-%d-%x", i, i*7919))
	}
	return values
}

// benchManyValues is benchValues and n more lines in one value: what a
// large key file or a pasted .env makes of a service's values.
func benchManyValues(n int) []string {
	var lines strings.Builder
	for i := range n {
		fmt.Fprintf(&lines, "tok_%x_%d\n", i*2654435761, i)
	}
	return append(benchValues(), lines.String())
}

// benchLogLines are 100 typical app log lines, one of which prints a
// secret.
func benchLogLines() []string {
	lines := make([]string, 100)
	for i := range lines {
		lines[i] = fmt.Sprintf(`2026-11-03T10:%02d:%02d.123Z INFO http request method=GET path=/api/orders/%d status=200 duration=%dms ip=10.0.%d.7`, i/60, i%60, 1000+i, i%40, i%255)
	}
	lines[50] = "2026-11-03T10:00:50.123Z WARN connecting to postgres://shop:Zx8vQ2mN4pL7wR1t@postgres:5432/shop?sslmode=disable"
	return lines
}

// BenchmarkLine is the cost per container log line for someone who
// can't reveal secrets: 100 lines, one with a secret, per 100 ops.
func BenchmarkLine(b *testing.B) {
	red := New(benchValues())
	lines := benchLogLines()
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		_, _ = red.Line(lines[i%len(lines)])
		i++
	}
}

// BenchmarkBuildLog reads a 1 MB build log through the redacting
// reader, as BuildLog serves it to someone who can't reveal secrets.
func BenchmarkBuildLog(b *testing.B) {
	red := New(benchValues())
	var log bytes.Buffer
	for log.Len() < 1<<20 {
		for _, l := range benchLogLines() {
			log.WriteString(l)
			log.WriteByte('\n')
		}
	}
	data := log.Bytes()
	buf := make([]byte, 32<<10)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		r := red.Reader(io.NopCloser(bytes.NewReader(data)))
		if _, err := io.CopyBuffer(io.Discard, struct{ io.Reader }{r}, buf); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkLineValues is BenchmarkLine by how many values the
// service has: a line costs about the same with 20 as with 20,000, since
// the values are found in one pass (matcher). More values only mean more
// places in a line where one could begin.
func BenchmarkLineValues(b *testing.B) {
	for _, n := range []int{0, 1_000, 20_000} {
		b.Run(fmt.Sprintf("values=%d", 20+n), func(b *testing.B) {
			red := New(benchManyValues(n))
			lines := benchLogLines()
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				_, _ = red.Line(lines[i%len(lines)])
				i++
			}
		})
	}
}

// BenchmarkNew is what a log read pays once to mask with a
// service's values: sorting them and building the matchers. It grows
// with the values' bytes, as opening the release's config does.
func BenchmarkNew(b *testing.B) {
	for _, n := range []int{0, 20_000} {
		b.Run(fmt.Sprintf("values=%d", 20+n), func(b *testing.B) {
			values := benchManyValues(n)
			b.ReportAllocs()
			for b.Loop() {
				_ = New(values)
			}
		})
	}
}
