package logarchive

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"iter"
	"math"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
)

const (
	markSize  = 42
	markValue = 16
	markSum   = 28
	markEnd   = 32
)

var markForm = [markSize]byte{
	0: 0x1f, 0x8b, 8, 4,
	9:  0xff,
	10: 20, 0, 'T', 'D', 16, 0,
	markEnd: 3, 0,
}

func newMark(size int64, latest time.Time) []byte {
	b := markForm
	binary.LittleEndian.PutUint32(b[markValue:], uint32(size))
	binary.LittleEndian.PutUint64(b[markValue+4:], uint64(latest.UnixMilli()))
	binary.LittleEndian.PutUint32(b[markSum:], crc32.ChecksumIEEE(b[markValue:markSum]))
	return b[:]
}

func parseMark(b []byte) (size, latest int64, ok bool) {
	if len(b) != markSize || !bytes.Equal(b[:markValue], markForm[:markValue]) || !bytes.Equal(b[markEnd:], markForm[markEnd:]) {
		return 0, 0, false
	}
	if binary.LittleEndian.Uint32(b[markSum:]) != crc32.ChecksumIEEE(b[markValue:markSum]) {
		return 0, 0, false
	}
	return int64(binary.LittleEndian.Uint32(b[markValue:])), int64(binary.LittleEndian.Uint64(b[markValue+4:])), true
}

type member struct{ off, size int64 }

func membersBack(f io.ReaderAt, size int64, since time.Time) iter.Seq[member] {
	return func(yield func(member) bool) {
		b := make([]byte, markSize)
		for end := size; end > 0; {
			m, latest := member{size: end}, int64(math.MaxInt64)
			if _, err := f.ReadAt(b, max(end-markSize, 0)); err == nil {
				if n, t, ok := parseMark(b); ok && n > 0 && n <= end-markSize {
					m, latest = member{off: end - markSize - n, size: n}, t
				}
			}
			end = m.off
			if latest >= since.UnixMilli() && !yield(m) {
				return
			}
		}
	}
}

type counter struct {
	w io.Writer
	n int64
}

func (c *counter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

type memberWriter struct {
	file   counter
	gz     *gzip.Writer
	text   counter
	enc    *json.Encoder
	latest time.Time
	marked bool
}

func newMemberWriter(file io.Writer) (*memberWriter, error) {
	w := &memberWriter{file: counter{w: file}}
	gz, err := gzip.NewWriterLevel(&w.file, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	w.gz, w.text.w = gz, gz
	w.enc = json.NewEncoder(&w.text)
	w.enc.SetEscapeHTML(false)
	return w, nil
}

func (w *memberWriter) add(l node.LogLine) error {
	if err := w.enc.Encode(record{T: l.Time, S: l.Stream, X: truncate(l.Text, maxText)}); err != nil {
		return err
	}
	if l.Time.After(w.latest) {
		w.latest = l.Time
	}
	if w.text.n < memberText {
		return nil
	}
	return w.end()
}

func (w *memberWriter) close() error {
	if w.marked && w.text.n == 0 {
		return nil
	}
	return w.end()
}

func (w *memberWriter) end() error {
	if err := w.gz.Close(); err != nil {
		return err
	}
	if _, err := w.file.Write(newMark(w.file.n, w.latest)); err != nil {
		return err
	}
	w.gz.Reset(&w.file)
	w.file.n, w.text.n, w.latest, w.marked = 0, 0, time.Time{}, true
	return nil
}
