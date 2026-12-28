//go:build linux

package volsync

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	// takesBlocks is the root's link in the list of a target that answers
	// opAsk. A dock-sync without deltas ignores a directory's link.
	takesBlocks = "blocks"
	blockSize   = 8 << 10
	// minPatch is the smallest file, on both sides, that goes as a patch.
	minPatch = 128 << 10
	// flushEvery is how much of a file a side reads before it passes on
	// what it found, so that both sides work at once.
	flushEvery = 8 << 20
	// unfinished is the time of a file that isn't on disk yet: a whole one
	// from when it is put in place, a patched one from when it is asked
	// about, except between a write and the mark after it: a write sets the
	// target's current time, which stays when the target is killed or loses
	// power right then. The source's file would need that very nanosecond,
	// and the same size, to pass for it (see keepsTimes). The next pass
	// sends either again, a large one as a patch: its sums are of what is
	// there. No source has this time, also where only whole seconds are kept.
	unfinished = 123_456_789_987_654_321
	// distrusted is the time after a flush that failed: the next pass sends
	// the file whole. The source knows it by this value, and may run another
	// version than the target that set it: it never changes.
	distrusted = 2_987_654_321
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// blockSum tells blocks apart quickly. It proves nothing: a patched file
// still has to match its SHA-256.
func blockSum(b []byte) uint64 {
	return uint64(crc32.ChecksumIEEE(b))<<32 | uint64(crc32.Checksum(b, castagnoli))
}

// patchable reports whether e can go as a patch of te. A file with more
// names goes whole: a patch would reach the target's other names.
func (s *sender) patchable(e entry, te *entry) bool {
	return s.blocks && te != nil && te.typ == typeFile && e.nlink == 1 && te.nlink == 1 && te.mtime != distrusted && min(e.size, te.size) >= minPatch
}

// patches sends the files asked about during the walk, then whole the ones
// that came out wrong on the target.
func (s *sender) patches(out io.Writer) error {
	if len(s.asked) == 0 {
		return nil
	}
	s.w.byte(opSums)
	if s.w.compress(out); s.w.err != nil {
		return s.w.err
	}
	for _, rel := range s.asked {
		if err := s.patch(rel); err != nil {
			return err
		}
	}
	s.w.byte(opWrong)
	if err := s.w.flush(); err != nil {
		return err
	}
	// The target reads on once its whole list is taken.
	var wrong []string
	for n := s.in.uint(); n > 0 && s.in.err == nil; n-- {
		wrong = append(wrong, s.in.string())
	}
	if err := s.answered(); err != nil {
		return err
	}
	for _, rel := range wrong {
		if err := s.file(rel, true); err != nil {
			return err
		}
	}
	return nil
}

func (s *sender) answered() error {
	if s.in.err != nil {
		return fmt.Errorf("the target stopped answering: %w", s.in.err)
	}
	return nil
}

func (s *sender) patch(rel string) error {
	s.had = s.in.int()
	if err := s.answered(); err != nil {
		return err
	}
	if err := s.content(opPatch, rel, true, s.changed); err != nil {
		return err
	}
	for ; s.had > 0 && s.in.err == nil; s.had -= blockSize {
		s.in.sum()
	}
	return s.answered()
}

// changed sends the blocks of b, the next part of a file, that the target
// lacks, and counts the others in kept.
func (s *sender) changed(b []byte) {
	s.unflushed += len(b)
	lacks := b[:0]
	for len(b) > 0 {
		block := b[:min(blockSize, len(b))]
		b = b[len(block):]
		if s.same(block) {
			s.run(lacks)
			lacks = b[:0]
			s.kept += int64(len(block))
		} else {
			lacks = lacks[:len(lacks)+len(block)]
		}
	}
	s.run(lacks)
	if s.unflushed >= flushEvery {
		s.unflushed = 0
		s.keep()
		_ = s.w.flush()
	}
}

func (s *sender) same(block []byte) bool {
	had := min(s.had, blockSize)
	if had <= 0 {
		return false
	}
	s.had -= had
	return s.in.sum() == blockSum(block) && had == int64(len(block))
}

func (s *sender) run(b []byte) {
	if len(b) > 0 {
		s.keep()
		s.w.uint(uint64(len(b)) << 1)
		s.w.raw(b)
		s.rep.Bytes += int64(len(b))
	}
}

func (s *sender) keep() {
	if s.kept > 0 {
		s.w.uint(uint64(s.kept)<<1 | 1)
		s.kept = 0
	}
}

func (r *reader) sum() uint64 {
	var b [8]byte
	if r.err == nil {
		_, err := io.ReadFull(r.r, b[:])
		r.fail(err)
	}
	return binary.BigEndian.Uint64(b[:])
}

// sums answers opSums: each asked file's size and block sums. What can't
// be read counts as zeros, which the SHA-256 of the patched file catches.
func (a *applier) sums() {
	defer close(a.summed)
	buf := make([]byte, chunkSize)
	var sum [8]byte
	for _, rel := range a.asked {
		f, size := a.openAsked(rel)
		a.w.int(size)
		for at := int64(0); at < size && a.w.err == nil; {
			b := buf[:min(size-at, chunkSize)]
			if _, err := f.ReadAt(b, at); err != nil {
				clear(b)
			}
			at += int64(len(b))
			for len(b) > 0 {
				n := min(blockSize, len(b))
				binary.BigEndian.PutUint64(sum[:], blockSum(b[:n]))
				a.w.raw(sum[:])
				b = b[n:]
			}
			if at%flushEvery == 0 {
				_ = a.w.flush()
			}
		}
		_ = f.Close()
		_ = a.w.flush()
	}
}

func (a *applier) openAsked(rel string) (*os.File, int64) {
	p, err := safePath(a.root, rel)
	if err != nil {
		return nil, 0
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0
	}
	if st, err := f.Stat(); err == nil && st.Mode().IsRegular() {
		return f, st.Size()
	}
	return f, 0
}

// openBase opens the file a patch goes into: nil when it is gone from the
// target or something else took its place.
func openBase(p string) (*os.File, error) {
	f, err := os.OpenFile(p, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if isGone(err) || errors.Is(err, syscall.EISDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// timeKeeping is how a file system keeps the times it is given.
type timeKeeping int

const (
	unknownTimes timeKeeping = iota
	exactTimes
	roundedTimes
)

// keepsTimes tells whether dir's file system keeps times to the
// nanosecond, tried on a file without a name. One that rounds them (ext3,
// ext4 with 128-byte inodes) can't hold the times of one that doesn't. Only
// one that keeps them is offered blocks: another could give a half patched
// file the source's time.
func keepsTimes(dir *os.File, fstat func(int, *unix.Stat_t) error) timeKeeping {
	fd, err := unix.Openat(int(dir.Fd()), ".", unix.O_TMPFILE|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return unknownTimes
	}
	defer func() { _ = unix.Close(fd) }()
	ts := unix.NsecToTimespec(unfinished)
	var st unix.Stat_t
	if unix.UtimesNanoAt(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", fd), []unix.Timespec{ts, ts}, 0) != nil || fstat(fd, &st) != nil {
		return unknownTimes
	}
	if st.Mtim.Nano() != unfinished {
		return roundedTimes
	}
	return exactTimes
}

// markAsked puts the time unfinished of every asked file on disk, before
// the first block is written. The target may lose power at any moment, and
// a later move trusts a file that has the source's time.
func (a *applier) markAsked() error {
	for _, rel := range a.asked {
		p, err := safePath(a.root, rel)
		if err == nil {
			err = setTime(p, unfinished)
		}
		if err != nil && !isGone(err) {
			return err
		}
	}
	return a.toDisk()
}

// patch writes the blocks that changed into a file in place. A file that
// is gone or doesn't match its SHA-256 after that is listed by listWrong.
// One that matches gets the source's time once it is on disk (settle);
// until then, and when the pass ends here, it has the time unfinished.
func (a *applier) patch(rel string) (err error) {
	p, err := safePath(a.root, rel)
	if err != nil {
		return err
	}
	f, err := openBase(p)
	if err != nil {
		return err
	}
	if f != nil {
		defer func() { err = errors.Join(err, setTime(p, unfinished), f.Close()) }()
	}
	h := sha256.New()
	var size int64
	for {
		v := a.r.uint()
		if a.r.err != nil {
			return a.r.err
		}
		if v == 0 {
			break
		}
		n := int64(v >> 1)
		if v&1 == 1 {
			if f == nil {
				continue
			}
			if _, err := io.CopyBuffer(h, io.NewSectionReader(f, size, n), a.buf); err != nil {
				return err
			}
		} else {
			b, err := a.chunk(v >> 1)
			if err != nil {
				return err
			}
			a.rep.Bytes += n
			if f == nil {
				continue
			}
			h.Write(b)
			if _, err := f.WriteAt(b, size); err != nil {
				return err
			}
			if err := setTime(p, unfinished); err != nil {
				return err
			}
		}
		size += n
	}
	t, err := a.tail(h)
	if err != nil {
		return err
	}
	a.rep.Changed++
	if f == nil || !t.intact {
		a.wrong = append(a.wrong, rel)
		return nil
	}
	if err := f.Truncate(size); err != nil {
		return err
	}
	if err := t.apply(f); err != nil {
		return err
	}
	a.arrived(p, t)
	return nil
}

// listWrong answers opWrong with the files whose patch failed, which the
// source then sends whole.
func (a *applier) listWrong() error {
	if a.summed == nil {
		return errors.New("a question out of order in the stream: it is damaged")
	}
	<-a.summed
	a.w.uint(uint64(len(a.wrong)))
	for _, rel := range a.wrong {
		a.w.string(rel)
	}
	a.wrong = nil
	return a.w.flush()
}
