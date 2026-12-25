package logarchive

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
)

// busy makes n lines of about 700 bytes, first of them numbered first,
// each up to a minute off its turn (as stdout and stderr interleave).
func busy(first, n int) []node.LogLine {
	rng := rand.New(rand.NewPCG(uint64(first), 2))
	out := make([]node.LogLine, n)
	for i := range out {
		at := t0.Add(time.Duration(first+i)*time.Second + time.Duration(rng.IntN(120)-60)*time.Second)
		out[i] = node.LogLine{Time: at, Stream: "stdout", Text: fmt.Sprintf("%d %s %x", first+i, strings.Repeat("busy ", 130), rng.Uint64())}
	}
	return out
}

// writeUnmarked appends lines the way daemons before marks did: one gzip
// member for all of them.
func writeUnmarked(t *testing.T, root, service, release string, ls []node.LogLine) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, service), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(root, service, release+ext), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	enc := json.NewEncoder(gz)
	for _, l := range ls {
		if err := enc.Encode(record{T: l.Time, S: l.Stream, X: l.Text}); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(gz.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
}

func texts(ls []node.LogLine) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.Text
	}
	return out
}

// Tail and since pick the same lines whichever versions wrote the archive
// (an upgrade, a downgrade and both midway through a release), and any
// gzip reader gets every line, so an older daemon does.
func TestReadAcrossVersions(t *testing.T) {
	const n = 3000
	for _, tc := range []struct{ name, writers string }{
		{"new", "nn"},
		{"old", "oo"},
		{"upgraded", "on"},
		{"downgraded", "no"},
		{"upgraded again", "non"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			var all []node.LogLine
			for i, w := range tc.writers {
				ls := busy(i*n, n)
				all = append(all, ls...)
				if w == 'o' {
					writeUnmarked(t, root, "1", "2", ls)
				} else {
					write(t, root, "1", "2", node.LogLimits{}, ls)
				}
			}
			for _, since := range []time.Time{{}, t0.Add(n / 2 * time.Second), all[len(all)-9].Time, t0.Add(10 * n * time.Second)} {
				kept := slices.DeleteFunc(slices.Clone(all), func(l node.LogLine) bool { return l.Time.Before(since) })
				for _, tail := range []int{0, 1, 500, maxRing + 1, 4 * n} {
					want := kept
					if tail > 0 {
						want = kept[max(len(kept)-tail, 0):]
					}
					if got := read(t, root, node.LogArchiveQuery{Service: "1", Release: "2", Tail: tail, Since: since}); !slices.Equal(got, texts(want)) {
						t.Errorf("tail %d since %v: %d lines, want %d", tail, since, len(got), len(want))
					}
				}
			}
			f, err := os.Open(filepath.Join(root, "1", "2"+ext))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			gz, err := gzip.NewReader(f)
			if err != nil {
				t.Fatal(err)
			}
			dec := json.NewDecoder(gz)
			for i := range all {
				var r record
				if err := dec.Decode(&r); err != nil || r.X != all[i].Text {
					t.Fatalf("gzip reader, line %d: %v", i, err)
				}
			}
			if err := dec.Decode(new(record)); !errors.Is(err, io.EOF) {
				t.Fatalf("gzip reader after the last line: %v", err)
			}
		})
	}
}

// readerAt counts the bytes read of a file.
type readerAt struct {
	f io.ReaderAt
	n int64
}

func (r *readerAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.f.ReadAt(p, off)
	r.n += int64(n)
	return n, err
}

// A tail, short or long, and a late since read the end of a large
// archive, not all of it.
func TestReadsOnlyWhatItNeeds(t *testing.T) {
	root := t.TempDir()
	const n = 60_000
	size := write(t, root, "1", "2", node.LogLimits{}, busy(0, n))
	f, err := os.Open(filepath.Join(root, "1", "2"+ext))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	for _, tc := range []struct {
		q     node.LogArchiveQuery
		share int64
	}{
		{node.LogArchiveQuery{Tail: 500}, 15},
		{node.LogArchiveQuery{Tail: maxRing + 1}, 4},
		{node.LogArchiveQuery{Since: t0.Add((n - 500) * time.Second)}, 15},
	} {
		r := &readerAt{f: f}
		lines := 0
		if err := readArchive(context.Background(), r, size, tc.q, func(node.LogLine) bool { lines++; return true }); err != nil {
			t.Fatal(err)
		}
		if lines < 400 || r.n > size/tc.share {
			t.Errorf("%+v: %d lines from %d of %d bytes, want at most 1/%d", tc.q, lines, r.n, size, tc.share)
		}
	}
}

// A corrupt member in the middle loses its own lines from the damage on.
// A damaged mark (its length, time or checksum) loses none, with since
// either.
func TestReadCorruptMember(t *testing.T) {
	const n = 6000
	all := texts(busy(0, n))
	for _, tc := range []struct {
		name   string
		damage func(b []byte, m member)
		lost   bool
	}{
		{"data", func(b []byte, m member) { clear(b[m.off+m.size/2:][:64]) }, true},
		{"mark", func(b []byte, m member) { b[m.off+m.size] ^= 1 }, false},
		{"mark length, low bit", func(b []byte, m member) { b[m.off+m.size+markValue] ^= 1 }, false},
		{"mark length, high bit", func(b []byte, m member) { b[m.off+m.size+markValue+2] ^= 1 }, false},
		{"mark time", func(b []byte, m member) { b[m.off+m.size+markValue+4+7] ^= 0x80 }, false},
		{"mark checksum", func(b []byte, m member) { b[m.off+m.size+markSum] ^= 1 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			size := write(t, root, "1", "2", node.LogLimits{}, busy(0, n))
			p := filepath.Join(root, "1", "2"+ext)
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			ms := slices.Collect(membersBack(f, size, time.Time{}))
			_ = f.Close()
			if len(ms) < 3 {
				t.Fatalf("%d members", len(ms))
			}
			tc.damage(b, ms[1])
			if err := os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
			got := read(t, root, node.LogArchiveQuery{Service: "1", Release: "2"})
			if !tc.lost {
				if !slices.Equal(got, all) {
					t.Fatalf("%d of %d lines", len(got), n)
				}
				if got := read(t, root, node.LogArchiveQuery{Service: "1", Release: "2", Since: t0}); len(got) < n-60 {
					t.Fatalf("since the start: %d of %d lines", len(got), n)
				}
				return
			}
			same := 0
			for same < len(got) && got[same] == all[same] {
				same++
			}
			after := len(got) - same
			if len(got) == n || same < n/2 || after < 100 || !slices.Equal(got[same:], all[n-after:]) {
				t.Fatalf("%d lines before the damage and %d after it, of %d", same, after, n)
			}
			for _, tail := range []int{after + 10, maxRing + 1} {
				if tailed := read(t, root, node.LogArchiveQuery{Service: "1", Release: "2", Tail: tail}); !slices.Equal(tailed, got[len(got)-tail:]) {
					t.Errorf("tail %d reads %d lines, not the end of the whole", tail, len(tailed))
				}
			}
		})
	}
}
