package dbimport

import (
	"bufio"
	"io"
	"strings"
	"testing"
)

// BenchmarkFilterPostgres filters a plain dump of INSERTs and COPY data,
// the control plane's share of every Postgres plain import.
func BenchmarkFilterPostgres(b *testing.B) {
	var dump strings.Builder
	dump.WriteString("CREATE TABLE public.t (id int, note text);\nALTER TABLE public.t OWNER TO bob;\n")
	for range 2000 {
		dump.WriteString("INSERT INTO public.t VALUES (1, 'a fairly ordinary note; with a semicolon and ''quotes''');\n")
	}
	dump.WriteString("COPY public.t (id, note) FROM stdin;\n")
	for range 20000 {
		dump.WriteString("1\ta fairly ordinary row of copy data, tab separated\n")
	}
	dump.WriteString("\\.\n")
	in := dump.String()
	b.SetBytes(int64(len(in)))
	for b.Loop() {
		if err := filterPostgres(io.Discard, bufio.NewReaderSize(strings.NewReader(in), bufSize)); err != nil {
			b.Fatal(err)
		}
	}
}
