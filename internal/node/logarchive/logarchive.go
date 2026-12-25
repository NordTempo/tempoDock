// Package logarchive keeps the output of removed containers on the server
// that ran them (ADR 0046): one gzip'd JSON lines file per release under
// <data dir>/logs/<service id>/<release id>.jsonl.gz, bounded per service
// in bytes and age.
//
// Each line is {"t","s","x"}: time (RFC 3339), stream (stdout, stderr)
// and text. The file is a series of gzip members of about 1 MB of lines
// each, every one followed by its mark: an empty member whose extra field
// holds that member's length, the time of its latest line (Unix ms) and a
// CRC-32 of the two. Read steps back from mark to mark, so it opens only
// the members it needs. gzip readers read the file as one stream, marks
// and all, and what no mark leads to (a file from before marks, one cut
// short) Read reads that way too. A release that had several containers
// has each one's members appended to its file. Writing and reading both
// stream: memory is bounded by a line, or by the tail a reader asked for.
//
// The docker runtime writes and reads archives (docker.Runtime's
// ArchiveLogs, ArchivedLogs and PruneLogs); nothing here talks to Docker.
package logarchive

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/sorted"
)

// Dir is where a data dir keeps its log archives.
func Dir(dataDir string) string { return filepath.Join(dataDir, "logs") }

const (
	ext = ".jsonl.gz"

	tempPrefix = ".archive-"
	tempStale  = time.Hour

	maxText = 64 << 10

	maxLine = 1 << 20

	memberText = 1 << 20

	minFreeBytes   = 1 << 30
	minFreePercent = 5
)

// ErrLowDisk is Write refusing to archive on a nearly full disk.
var ErrLowDisk = errors.New("the disk is nearly full")

var freeSpace = diskFree

func checkFree(dir string) error {
	free, total, ok := freeSpace(dir)
	if !ok || total == 0 {
		return nil
	}
	if free < minFreeBytes || free*100 < total*minFreePercent {
		return fmt.Errorf("%w (%d MB of %d MB free): logs aren't kept below 1 GB or 5%% free; free some space or prune", ErrLowDisk, free>>20, total>>20)
	}
	return nil
}

var mu sync.Mutex

type record struct {
	T time.Time `json:"t"`
	S string    `json:"s"`
	X string    `json:"x"`
}

func validID(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && strconv.FormatUint(n, 10) == s
}

func path(root, service, release string) (string, error) {
	if !validID(service) || !validID(release) {
		return "", fmt.Errorf("log archive: service %q and release %q must be numeric IDs", service, release)
	}
	return filepath.Join(root, service, release+ext), nil
}

// Write appends the lines fill adds to the release's archive under root,
// then applies limits to the service's archives. They are written to a
// temporary file first and renamed into place (or appended to the
// release's file), so a reader never sees half of them unless the process
// dies while appending. It returns the compressed bytes added. On a nearly
// full disk nothing is written (ErrLowDisk); a write that fails partway (a
// disk filling meanwhile) leaves nothing.
func Write(root, service, release string, limits node.LogLimits, fill func(add func(node.LogLine) error) error) (int64, error) {
	target, err := path(root, service, release)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return 0, err
	}
	if err := checkFree(root); err != nil {
		return 0, err
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()
	bw := bufio.NewWriterSize(tmp, 64<<10)
	mw, err := newMemberWriter(bw)
	if err != nil {
		return 0, err
	}
	if err := fill(mw.add); err != nil {
		return 0, err
	}
	if err := mw.close(); err != nil {
		return 0, err
	}
	if err := bw.Flush(); err != nil {
		return 0, err
	}
	size, err := tmp.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}

	mu.Lock()
	defer mu.Unlock()
	if err := commit(tmp, target); err != nil {
		return 0, err
	}
	now := time.Now()
	if _, err := enforce(dir, limits, now); err != nil {
		return size, err
	}
	if _, err := enforceTotal(root, limits.MaxTotalBytes); err != nil {
		return size, err
	}
	return size, nil
}

func commit(tmp *os.File, target string) error {
	if _, err := os.Stat(target); errors.Is(err, fs.ErrNotExist) {
		return os.Rename(tmp.Name(), target)
	} else if err != nil {
		return err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	before, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		_ = f.Close()
		return err
	}
	if _, err := copyMember(f, tmp); err != nil {

		_ = f.Truncate(before)
		_ = f.Close()
		return err
	}
	return f.Close()
}

var copyMember = io.Copy

type archiveFile struct {
	name    string
	release uint64
	size    int64
	mtime   time.Time
}

func newestFirst(a, b archiveFile) int {
	if c := b.mtime.Compare(a.mtime); c != 0 {
		return c
	}
	return cmp.Compare(b.release, a.release)
}

func archiveRelease(name string) (uint64, bool) {
	id, ok := strings.CutSuffix(name, ext)
	if !ok || !validID(id) {
		return 0, false
	}
	n, _ := strconv.ParseUint(id, 10, 64)
	return n, true
}

func enforce(dir string, limits node.LogLimits, now time.Time) (node.PruneResult, error) {
	var out node.PruneResult
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	files := make([]archiveFile, 0, len(entries))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		name := e.Name()
		switch {
		case strings.HasPrefix(name, tempPrefix):
			if now.Sub(info.ModTime()) > tempStale {
				_ = os.Remove(filepath.Join(dir, name))
			}
		default:
			if rel, ok := archiveRelease(name); ok {
				files = append(files, archiveFile{name: name, release: rel, size: info.Size(), mtime: info.ModTime()})
			}
		}
	}

	sorted.By(files, newestFirst)
	var total int64
	var errs []error
	for _, f := range files {
		total += f.size
		tooOld := limits.MaxAge > 0 && now.Sub(f.mtime) > limits.MaxAge
		tooBig := limits.MaxBytes > 0 && total > limits.MaxBytes
		if !tooOld && !tooBig {
			continue
		}
		total -= f.size
		if err := os.Remove(filepath.Join(dir, f.name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		out.Removed++
		out.ReclaimedBytes += f.size
	}
	return out, errors.Join(errs...)
}

// Prune applies p.Limits to every kept service's archives under root and
// removes the directories of services not in p.KeepServices that weren't
// written to within the last hour. Entries that aren't service
// directories are left alone.
func Prune(root string, p node.LogPrune) (node.PruneResult, error) {
	var out node.PruneResult
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	keep := make(map[string]bool, len(p.KeepServices))
	for _, s := range p.KeepServices {
		keep[s] = true
	}
	mu.Lock()
	defer mu.Unlock()
	now := time.Now()
	var errs []error
	for _, e := range entries {
		if !e.IsDir() || !validID(e.Name()) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if keep[e.Name()] {
			r, err := enforce(dir, p.Limits, now)
			out.Removed += r.Removed
			out.ReclaimedBytes += r.ReclaimedBytes
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}

		if info, err := e.Info(); err != nil || now.Sub(info.ModTime()) < tempStale {
			continue
		}
		files, bytes := usage(dir)
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, err)
			continue
		}
		out.Removed += files
		out.ReclaimedBytes += bytes
	}
	r, err := enforceTotal(root, p.Limits.MaxTotalBytes)
	out.Removed += r.Removed
	out.ReclaimedBytes += r.ReclaimedBytes
	if err != nil {
		errs = append(errs, err)
	}
	return out, errors.Join(errs...)
}

func enforceTotal(root string, limit int64) (node.PruneResult, error) {
	var out node.PruneResult
	if limit <= 0 {
		return out, nil
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		return out, err
	}
	var files []archiveFile
	for _, d := range dirs {
		if !d.IsDir() || !validID(d.Name()) {
			continue
		}
		entries, _ := os.ReadDir(filepath.Join(root, d.Name()))
		for _, e := range entries {
			rel, ok := archiveRelease(e.Name())
			if !ok {
				continue
			}
			info, err := e.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			files = append(files, archiveFile{name: filepath.Join(d.Name(), e.Name()), release: rel, size: info.Size(), mtime: info.ModTime()})
		}
	}
	sorted.By(files, newestFirst)
	var total int64
	var errs []error
	for _, f := range files {
		total += f.size
		if total <= limit {
			continue
		}
		total -= f.size
		if err := os.Remove(filepath.Join(root, f.name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		out.Removed++
		out.ReclaimedBytes += f.size
	}
	return out, errors.Join(errs...)
}

func usage(dir string) (files int, bytes int64) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && strings.HasSuffix(e.Name(), ext) {
			files++
			bytes += info.Size()
		}
	}
	return files, bytes
}

const lineBuffer = 256

// Read streams the lines of a release's archive under root, oldest first:
// those at or after q.Since, and of them the last q.Tail (all for 0). A
// tail keeps only that many lines in memory while it reads. The channel
// closes after the last line or when ctx ends. A damaged member is read up
// to the damage, and the members after it whole. A file the disk fails to
// read ends with LogLine.Err. No archive is node.ErrNotFound.
func Read(ctx context.Context, root string, q node.LogArchiveQuery) (<-chan node.LogLine, error) {
	p, err := path(root, q.Service, q.Release)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("logs of release %s: %w", q.Release, node.ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	ch := make(chan node.LogLine, lineBuffer)
	go func() {
		defer close(ch)
		defer func() { _ = f.Close() }()
		emit := func(l node.LogLine) bool {
			select {
			case ch <- l:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if err := readArchive(ctx, f, info.Size(), q, emit); err != nil {
			emit(node.LogLine{Err: err})
		}
	}()
	return ch, nil
}

func readArchive(ctx context.Context, f io.ReaderAt, size int64, q node.LogArchiveQuery, emit func(node.LogLine) bool) error {
	var r lineReader
	if q.Tail > 0 && q.Tail <= maxRing {
		return r.shortTail(f, size, q, emit)
	}
	var newestFirst []member
	lines := 0
	for m := range membersBack(f, size, q.Since) {
		newestFirst = append(newestFirst, m)
		if q.Tail == 0 {
			continue
		}
		if err := r.scan(f, m, q.Since, func([]byte) bool { lines++; return ctx.Err() == nil }); err != nil {
			return err
		}
		if lines >= q.Tail {
			break
		}
	}
	skip := lines - q.Tail
	open := true
	for _, m := range slices.Backward(newestFirst) {
		err := r.scan(f, m, q.Since, func(raw []byte) bool {
			if skip > 0 {
				skip--
				return ctx.Err() == nil
			}
			if l, ok := decode(raw); ok {
				open = emit(l)
			}
			return open
		})
		if err != nil || !open {
			return err
		}
	}
	return nil
}

const maxRing = 4096

func (r *lineReader) shortTail(f io.ReaderAt, size int64, q node.LogArchiveQuery, emit func(node.LogLine) bool) error {
	var newestFirst []*ring
	var err error
	left := q.Tail
	for m := range membersBack(f, size, q.Since) {
		lines := &ring{n: left}
		err = r.scan(f, m, q.Since, lines.add)
		newestFirst = append(newestFirst, lines)
		if left -= len(lines.slots); err != nil || left == 0 {
			break
		}
	}
	for _, lines := range slices.Backward(newestFirst) {
		for raw := range lines.all() {
			if l, ok := decode(raw); ok && !emit(l) {
				return nil
			}
		}
	}
	return err
}

type lineReader struct {
	br  *bufio.Reader
	gz  gzip.Reader
	buf []byte
}

func (r *lineReader) scan(f io.ReaderAt, m member, since time.Time, line func(raw []byte) bool) error {
	section := io.NewSectionReader(f, m.off, m.size)
	if r.br == nil {
		r.br = bufio.NewReaderSize(section, 64<<10)
		r.buf = make([]byte, 0, 64<<10)
	} else {
		r.br.Reset(section)
	}
	if err := r.gz.Reset(r.br); err != nil {
		return diskErr(err)
	}
	sc := bufio.NewScanner(&r.gz)
	sc.Buffer(r.buf, maxLine)
	sc.Split(wholeLines)
	for sc.Scan() {
		raw := sc.Bytes()
		if !since.IsZero() {
			if t, ok := lineTime(raw); ok && t.Before(since) {
				continue
			}
		}
		if !line(raw) {
			return nil
		}
	}
	return diskErr(sc.Err())
}

func diskErr(err error) error {
	if disk, ok := errors.AsType[*fs.PathError](err); ok {
		return disk
	}
	return nil
}

func wholeLines(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF {
		return len(data), nil, nil
	}
	return 0, nil, nil
}

type ring struct {
	slots [][]byte
	n     int
	next  int
}

func (r *ring) add(line []byte) bool {
	if len(r.slots) < r.n {
		r.slots = append(r.slots, append([]byte(nil), line...))
		return true
	}
	r.slots[r.next] = append(r.slots[r.next][:0], line...)
	r.next = (r.next + 1) % r.n
	return true
}

func (r *ring) all() func(yield func([]byte) bool) {
	return func(yield func([]byte) bool) {
		for i := range r.slots {
			if !yield(r.slots[(r.next+i)%len(r.slots)]) {
				return
			}
		}
	}
}

var timePrefix = []byte(`{"t":"`)

func lineTime(raw []byte) (time.Time, bool) {
	rest, ok := bytes.CutPrefix(raw, timePrefix)
	if !ok {
		return time.Time{}, false
	}
	before, _, ok := bytes.Cut(rest, []byte{'"'})
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, string(before))
	return t, err == nil
}

func decode(raw []byte) (node.LogLine, bool) {
	var r record
	if err := json.Unmarshal(raw, &r); err != nil {
		return node.LogLine{}, false
	}
	return node.LogLine{Time: r.T, Stream: r.S, Text: r.X}, true
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
