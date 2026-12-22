// Package redact masks secret values in what a container or a job prints:
// a line, a log read back, or a stream as it is written. What a line
// costs doesn't grow with the number of values.
package redact

import (
	"io"
	"slices"
	"strings"
	"sync"
)

// Mask stands where a secret was.
const Mask = "*****"

// minLen is the shortest value masked: a shorter one is no secret, and
// would mask ordinary text.
const minLen = 6

// Redactor masks a set of values. Make one with New; a nil one masks
// nothing.
type Redactor struct {
	longest int

	starts *matcher

	prefixes func() *matcher
}

// New returns a Redactor of each line of values that is long enough to be
// a secret; nil when none is.
func New(values []string) *Redactor {
	var secrets []string
	for _, v := range values {
		for line := range strings.Lines(v) {
			if line = strings.TrimRight(line, "\r\n"); len(line) >= minLen {
				secrets = append(secrets, line)
			}
		}
	}
	if len(secrets) == 0 {
		return nil
	}
	slices.Sort(secrets)
	secrets = slices.Compact(secrets)
	r := &Redactor{}

	var all []byte
	for _, s := range secrets {
		r.longest = max(r.longest, len(s))
		all = append(all, s...)
		slices.Reverse(all[len(all)-len(s):])
	}
	reversed, rest := make([]string, len(secrets)), string(all)
	for i, s := range secrets {
		reversed[i], rest = rest[:len(s)], rest[len(s):]
	}
	r.starts = newMatcher(reversed)

	r.prefixes = sync.OnceValue(func() *matcher { return newMatcher(secrets) })
	return r
}

// Line masks text, one line or all a job printed, and says whether
// anything was masked.
func (r *Redactor) Line(s string) (string, bool) {
	if r == nil {
		return s, false
	}
	var few [4]found
	at := findBackwards(r.starts, s, few[:0])
	if len(at) == 0 {
		return s, false
	}
	out, _ := maskFound(make([]byte, 0, len(s)), s, len(s), at)
	return string(out), true
}

func (r *Redactor) appendTo(dst, src []byte, hold int, at *[]found) ([]byte, int) {
	*at = findBackwards(r.starts, src, (*at)[:0])
	return maskFound(dst, src, hold, *at)
}

func maskFound[T string | []byte](dst []byte, src T, hold int, at []found) ([]byte, int) {
	pos := 0
	for _, f := range slices.Backward(at) {
		if f.at < pos {
			continue
		}
		if f.at >= hold {
			break
		}
		dst = append(append(dst, src[pos:f.at]...), Mask...)
		pos = f.at + f.n
	}
	end := max(pos, hold)
	return append(dst, src[pos:end]...), end
}

const chunk = 32 << 10

// Reader is rc masked, a value split across reads too.
func (r *Redactor) Reader(rc io.ReadCloser) io.ReadCloser {
	if r == nil {
		return rc
	}

	size := chunk + r.longest
	rr := &reader{src: rc, red: r, in: make([]byte, 0, size), out: make([]byte, 0, size)}
	rr.at = rr.few[:0]
	return rr
}

type reader struct {
	src io.ReadCloser
	red *Redactor
	in  []byte
	out []byte
	off int
	err error
	at  []found
	few [16]found
}

// Read implements io.Reader.
func (rr *reader) Read(p []byte) (int, error) {
	for rr.off == len(rr.out) {
		if rr.err != nil {
			return 0, rr.err
		}
		n, err := rr.src.Read(rr.in[len(rr.in):cap(rr.in)])
		rr.in = rr.in[:len(rr.in)+n]
		rr.err = err
		var used int
		hold := len(rr.in)
		if err == nil {
			hold = max(0, hold-(rr.red.longest-1))
		}
		rr.out, used = rr.red.appendTo(rr.out[:0], rr.in, hold, &rr.at)
		rr.off = 0
		rr.in = rr.in[:copy(rr.in, rr.in[used:])]
	}
	n := copy(p, rr.out[rr.off:])
	rr.off += n
	return n, nil
}

// Close implements io.Closer.
func (rr *reader) Close() error { return rr.src.Close() }

// Writer masks what is written to w as it comes, holding back only a tail
// that could start a value; flush writes what is still held.
func (r *Redactor) Writer(w io.Writer) (masked io.Writer, flush func() error) {
	if r == nil {
		return w, func() error { return nil }
	}
	rw := &writer{dst: w, red: r}
	return rw, rw.flush
}

type writer struct {
	dst     io.Writer
	red     *Redactor
	pending []byte
	out     []byte
	at      []found
}

// Write implements io.Writer: it masks what can't be part of a secret
// still being written, and keeps the rest for the next write.
func (rw *writer) Write(p []byte) (int, error) {
	rw.pending = append(rw.pending, p...)
	hold := len(rw.pending) - rw.red.secretPrefixAt(rw.pending)
	var used int
	rw.out, used = rw.red.appendTo(rw.out[:0], rw.pending, hold, &rw.at)
	rw.pending = rw.pending[:copy(rw.pending, rw.pending[used:])]
	if len(rw.out) > 0 {
		if _, err := rw.dst.Write(rw.out); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (rw *writer) flush() error {
	if len(rw.pending) == 0 {
		return nil
	}
	out, _ := rw.red.appendTo(rw.out[:0], rw.pending, len(rw.pending), &rw.at)
	rw.pending = rw.pending[:0]
	_, err := rw.dst.Write(out)
	return err
}

func (r *Redactor) secretPrefixAt(b []byte) int {
	return r.prefixes().tail(b[max(0, len(b)-(r.longest-1)):])
}
