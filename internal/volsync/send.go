//go:build linux

package volsync

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Mode is how a send pass treats its source.
type Mode int

const (
	// Final: nothing writes to the source, so the copy is exact.
	Final Mode = iota
	// Live: the source may change while it is read. Files that could
	// have changed unseen are marked, and the next pass sends them again.
	Live
	// Check compares only: nothing is sent, the differences are
	// reported (and make dock-sync exit non-zero).
	Check
)

const racyWindow = 2 * time.Second

const maxDifferences = 20

// Send compares root with the target's manifest, read from manifest up to
// its end marker, and writes the operations that make the target equal to
// out, ending with opEnd. The manifest is spooled to a temporary file
// first, so the target is done listing before it gets an operation.
func Send(root string, manifest io.Reader, out io.Writer, mode Mode) (Report, error) {
	in := newReader(manifest)
	spool, err := spoolManifest(in)
	if err != nil {
		return Report{}, fmt.Errorf("read the target's list: %w", err)
	}
	defer func() { _ = spool.Close(); _ = os.Remove(spool.Name()) }()
	s := &sender{root: root, mode: mode, w: newWriter(out), t: newReader(spool), in: in, links: map[uint64]linked{}}
	s.next()
	s.blocks = s.cur != nil && s.cur.path == "" && s.cur.link == takesBlocks
	err = walk(root, func(e entry) error {
		s.rep.Entries++
		for s.cur != nil && key(s.cur.path) < key(e.path) {
			s.remove(*s.cur)
		}
		var te *entry
		if s.cur != nil && s.cur.path == e.path {
			te = s.cur
		}
		if err := s.entry(e, te); err != nil {
			return err
		}
		if te != nil {
			if te.typ == typeDir && e.typ != typeDir {
				s.skip = te.path
			}
			s.next()
		}
		return s.w.err
	})
	if err == nil {
		err = s.t.err
	}
	for err == nil && s.cur != nil {
		s.remove(*s.cur)
		err = s.t.err
	}
	if err == nil {
		err = s.patches(out)
	}
	if err != nil {
		return s.rep, err
	}
	s.w.byte(opEnd)
	s.w.uint(uint64(s.rep.Entries))
	if mode == Check {
		s.w.uint(0)
		s.w.uint(0)
	} else {
		s.w.uint(uint64(s.rep.Changed))
		s.w.uint(uint64(s.rep.Deleted))
	}
	if err := s.w.flush(); err != nil {
		return s.rep, fmt.Errorf("send: %w", err)
	}
	return s.rep, nil
}

func spoolManifest(r *reader) (*os.File, error) {
	f, err := os.CreateTemp("", "dock-sync-manifest-*")
	if err != nil {
		return nil, err
	}
	w := newWriter(f)
	for {
		tag := r.byte()
		if r.err != nil {
			break
		}
		if tag == tagEnd {
			w.byte(tagEnd)
			w.uint(r.uint())
			break
		}
		if tag != tagEntry {
			r.err = fmt.Errorf("unexpected tag %q in the list", tag)
			break
		}
		w.entry(r.entry())
	}
	if err := errors.Join(r.err, w.flush()); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

type sender struct {
	root string
	mode Mode
	w    *writer
	t    *reader

	cur *entry

	skip string

	links map[uint64]linked
	rep   Report

	// Patches (delta.go): the target's answers, whether it gives any, the
	// files asked about, and of the file being sent the bytes the target
	// has sums for, those it keeps and those read since the last flush.
	in        *reader
	blocks    bool
	asked     []string
	had, kept int64
	unflushed int
}

type linked struct {
	path string
	tino uint64
}

func (s *sender) next() {
	for {
		tag := s.t.byte()
		if s.t.err != nil || tag == tagEnd {
			s.cur = nil
			return
		}
		e := s.t.entry()
		if s.t.err != nil {
			s.cur = nil
			return
		}
		if s.skip != "" && strings.HasPrefix(e.path, s.skip+"/") {
			continue
		}
		s.skip = ""
		s.cur = &e
		return
	}
}

func (s *sender) differ(path string) bool {
	if s.mode != Check {
		return false
	}
	s.rep.Changed++
	if len(s.rep.Differences) < maxDifferences {
		s.rep.Differences = append(s.rep.Differences, "/"+path)
	}
	return true
}

func (s *sender) remove(t entry) {
	if t.typ == typeDir {
		s.skip = t.path
	}
	if !s.differ(t.path) {
		s.w.byte(opDelete)
		s.w.string(t.path)
		s.rep.Deleted++
	}
	s.next()
}

func sameMeta(a, b entry) bool {
	return a.mode == b.mode && a.uid == b.uid && a.gid == b.gid && a.mtime == b.mtime
}

func (s *sender) entry(e entry, te *entry) error {
	switch e.typ {
	case typeDir:
		switch {
		case te == nil || te.typ != typeDir:
			if !s.differ(e.path) {
				s.meta(opDir, e)
			}
		case !sameMeta(e, *te):
			if !s.differ(e.path) {
				s.meta(opMeta, e)
			}
		}
		return nil
	case typeSymlink:
		if te != nil && te.typ == typeSymlink && te.link == e.link && te.uid == e.uid && te.gid == e.gid {
			return nil
		}
		if !s.differ(e.path) {
			s.w.byte(opSymlink)
			s.w.string(e.path)
			s.w.string(e.link)
			s.w.uint(uint64(e.uid))
			s.w.uint(uint64(e.gid))
			s.rep.Changed++
		}
		return nil
	case typeNode:
		if te != nil && te.typ == typeNode && te.fmt == e.fmt && te.rdev == e.rdev && sameMeta(e, *te) {
			return nil
		}
		if !s.differ(e.path) {
			s.w.byte(opNode)
			s.w.string(e.path)
			s.w.uint(uint64(e.fmt | e.mode))
			s.w.uint(e.rdev)
			s.w.uint(uint64(e.uid))
			s.w.uint(uint64(e.gid))
			s.w.int(e.mtime)
			s.rep.Changed++
		}
		return nil
	}

	if e.nlink > 1 {
		if first, ok := s.links[e.ino]; ok {

			if te != nil && te.typ == typeFile && first.tino != 0 && te.ino == first.tino {
				return nil
			}
			if !s.differ(e.path) {
				s.w.byte(opHardlink)
				s.w.string(e.path)
				s.w.string(first.path)
				s.rep.Changed++
			}
			return nil
		}
		l := linked{path: e.path}
		if te != nil && te.typ == typeFile {
			l.tino = te.ino
		}
		s.links[e.ino] = l
	}

	sameFile := te != nil && te.typ == typeFile && te.size == e.size && te.mtime == e.mtime && (e.nlink > 1 || te.nlink <= 1)
	switch {
	case sameFile && sameMeta(e, *te):
		return nil
	case sameFile:
		if !s.differ(e.path) {
			s.meta(opMeta, e)
		}
		return nil
	case s.differ(e.path):
		return nil
	}
	if l, ok := s.links[e.ino]; ok && e.nlink > 1 {
		l.tino = 0
		s.links[e.ino] = l
	}
	if s.patchable(e, te) {
		s.w.byte(opAsk)
		s.w.string(e.path)
		s.asked = append(s.asked, e.path)
		return nil
	}
	return s.file(e.path, te != nil)
}

func (s *sender) meta(op byte, e entry) {
	s.w.byte(op)
	s.w.string(e.path)
	s.w.uint(uint64(e.mode))
	s.w.uint(uint64(e.uid))
	s.w.uint(uint64(e.gid))
	s.w.int(e.mtime)
	s.rep.Changed++
}

// file sends a file whole.
func (s *sender) file(rel string, onTarget bool) error {
	return s.content(opFile, rel, onTarget, func(b []byte) {
		s.w.bytes(b)
		s.rep.Bytes += int64(len(b))
	})
}

func (s *sender) open(path string) (*os.File, syscall.Stat_t, error) {
	var st syscall.Stat_t
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, st, err
	}
	if err = syscall.Fstat(int(f.Fd()), &st); err != nil {
		err = &os.PathError{Op: "fstat", Path: path, Err: err}
	} else if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		err = &os.PathError{Op: "read", Path: path, Err: errReplaced}
	}
	if err != nil {
		_ = f.Close()
		return nil, st, err
	}
	return f, st, nil
}

// isGone reports whether opening a file failed because its path no longer
// leads to one: it, or a directory above it, was removed or replaced.
func isGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR)
}

// timeNextWrite writes f's changed pages out, so that the next write to any
// of them sets f's time. Through a memory map only the first write to a page
// does, until the page is written out.
func timeNextWrite(f *os.File) error {
	return unix.SyncFileRange(int(f.Fd()), 0, 0, unix.SYNC_FILE_RANGE_WAIT_BEFORE|unix.SYNC_FILE_RANGE_WRITE|unix.SYNC_FILE_RANGE_WAIT_AFTER)
}

var errReplaced = errors.New("something else took the file's place")

// content sends op for a file: its bytes as put writes them, their SHA-256
// and its metadata. In a Live pass a file that is gone is deleted on the
// target instead.
func (s *sender) content(op byte, rel string, onTarget bool, put func([]byte)) error {
	path, err := safePath(s.root, rel)
	if err != nil {
		return err
	}
	start := time.Now()
	f, pre, err := s.open(path)
	if (isGone(err) || errors.Is(err, errReplaced)) && s.mode == Live {
		if onTarget {
			s.w.byte(opDelete)
			s.w.string(rel)
			s.rep.Deleted++
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	timed := true
	if s.mode == Live {
		err := timeNextWrite(f)
		if timed = err == nil; !timed && !errors.Is(err, errors.ErrUnsupported) {
			return &os.PathError{Op: "write out", Path: path, Err: err}
		}
	}
	s.w.byte(op)
	s.w.string(rel)
	h := sha256.New()
	buf := make([]byte, chunkSize)
	var n int64
	for {
		k, rerr := io.ReadFull(f, buf)
		if k > 0 {
			h.Write(buf[:k])
			put(buf[:k])
			n += int64(k)
		}
		if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			break
		}
		if rerr != nil {
			return fmt.Errorf("read %s: %w", path, rerr)
		}
		if s.w.err != nil {
			return s.w.err
		}
	}
	s.keep()
	s.w.uint(0)
	s.w.raw(h.Sum(nil))
	var post syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &post); err != nil {
		return &os.PathError{Op: "fstat", Path: path, Err: err}
	}
	racy := s.mode == Live && (!timed || pre.Size != post.Size || pre.Mtim != post.Mtim || pre.Ctim != post.Ctim || post.Size != n ||
		post.Mtim.Nano() >= start.Add(-racyWindow).UnixNano())
	s.w.uint(uint64(post.Mode & 0o7777))
	s.w.uint(uint64(post.Uid))
	s.w.uint(uint64(post.Gid))
	s.w.int(post.Mtim.Nano())
	if racy {
		s.w.byte(1)
		s.rep.Racy++
	} else {
		s.w.byte(0)
	}
	s.rep.Changed++
	return s.w.err
}
