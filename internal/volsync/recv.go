//go:build linux

package volsync

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/NordTempo/tempoDock/internal/sorted"
)

// Recv lists root as a manifest on manifest, then applies the operations
// it reads from ops until their end, and flushes the file system. The
// counts at the end must match what it applied: a stream cut short, or
// a file whose bytes don't match their hash, is an error.
func Recv(root string, ops io.Reader, manifest io.Writer) (Report, error) {
	return recv(root, ops, manifest, fileSystem{
		syncfs:     func(dir *os.File) error { return unix.Syncfs(int(dir.Fd())) },
		keepsTimes: func(dir *os.File) timeKeeping { return keepsTimes(dir, unix.Fstat) },
		timeOf:     timeOf,
	})
}

var errRoundedTimes = errors.New("this server's file system rounds the times of files, which the other server's doesn't, so a copy on it can't be checked: put Docker's volumes on one that keeps nanoseconds, like ext4 with 256-byte inodes")

// fileSystem is what applying needs of the target's: a flush, how it keeps
// times, and the time a path has.
type fileSystem struct {
	syncfs     func(dir *os.File) error
	keepsTimes func(dir *os.File) timeKeeping
	timeOf     func(p string) (int64, error)
}

func recv(root string, ops io.Reader, manifest io.Writer, fs fileSystem) (Report, error) {
	dir, err := os.Open(root)
	if err != nil {
		return Report{}, err
	}
	defer func() { _ = dir.Close() }()
	times := fs.keepsTimes(dir)
	w := newWriter(manifest)
	var n uint64
	err = walk(root, func(e entry) error {
		n++
		if e.path == "" && times == exactTimes {
			e.link = takesBlocks
		}
		w.entry(e)
		return w.err
	})
	if err != nil {
		return Report{}, fmt.Errorf("list %s: %w", root, err)
	}
	w.byte(tagEnd)
	w.uint(n)
	if err := w.flush(); err != nil {
		return Report{}, fmt.Errorf("send the list: %w", err)
	}
	a := &applier{root: root, r: newReader(ops), w: w, flush: func() error { return fs.syncfs(dir) }, buf: make([]byte, chunkSize), dirTimes: map[string]int64{}}
	if times == roundedTimes {
		a.timeOf = fs.timeOf
	}
	err = a.run()
	if err != nil && len(a.times) > 0 {
		err = errors.Join(err, a.settle())
	}
	return a.rep, err
}

type applier struct {
	root string
	r    *reader

	dirTimes map[string]int64
	tmp      int
	rep      Report
	buf      []byte

	// Patches (delta.go): where answers go, the files asked about, closed
	// once their sums are sent, and the files whose patch failed.
	w      *writer
	asked  []string
	summed chan struct{}
	wrong  []string

	// flush puts the file system on disk, with the errors since the pass
	// began. times are of the files that arrived since the last one, which
	// settle sets, and held about how much memory they take.
	flush func() error
	times []fileTime
	held  int

	// timeOf reads a time back, where the file system rounds them.
	timeOf func(p string) (int64, error)
}

// maxHeld is how much memory times may take: about 100,000 files' worth.
const maxHeld = 16 << 20

type fileTime struct {
	path  string
	mtime int64
}

func (a *applier) run() error {
	for {
		op := a.r.byte()
		if a.r.err != nil {
			return cut(a.r.err)
		}
		var err error
		switch op {
		case opDelete:
			err = a.delete(a.r.string())
		case opDir, opMeta:
			p := a.r.string()
			mode, uid, gid, mtime := uint32(a.r.uint()), int(a.r.uint()), int(a.r.uint()), a.r.int()
			if a.r.err == nil {
				err = a.dirOrMeta(op, p, mode, uid, gid, mtime)
			}
		case opFile:
			err = a.file(a.r.string())
		case opAsk:
			a.asked = append(a.asked, a.r.string())
		case opSums:
			if a.summed != nil {
				return errors.New("sums asked for twice in the stream: it is damaged")
			}
			a.summed = make(chan struct{})
			go a.sums()
			a.r.decompress()
			err = a.markAsked()
		case opPatch:
			err = a.patch(a.r.string())
		case opWrong:
			err = a.listWrong()
		case opSymlink:
			p, target := a.r.string(), a.r.string()
			uid, gid := int(a.r.uint()), int(a.r.uint())
			if a.r.err == nil {
				err = a.symlink(p, target, uid, gid)
			}
		case opHardlink:
			p, to := a.r.string(), a.r.string()
			if a.r.err == nil {
				err = a.hardlink(p, to)
			}
		case opNode:
			p := a.r.string()
			mode, rdev, uid, gid, mtime := uint32(a.r.uint()), a.r.uint(), int(a.r.uint()), int(a.r.uint()), a.r.int()
			if a.r.err == nil {
				err = a.node(p, mode, rdev, uid, gid, mtime)
			}
		case opEnd:
			entries, changed, deleted := int64(a.r.uint()), int64(a.r.uint()), int64(a.r.uint())
			if a.r.err != nil {
				return a.r.err
			}
			a.rep.Entries = entries
			if changed != a.rep.Changed || deleted != a.rep.Deleted {
				return fmt.Errorf("the source sent %d changes and %d deletions, %d and %d arrived", changed, deleted, a.rep.Changed, a.rep.Deleted)
			}
			return a.finish()
		default:
			return fmt.Errorf("unexpected operation %q in the stream: it is damaged", op)
		}
		if err == nil {
			err = a.r.err
		}
		if err == nil && a.held >= maxHeld {
			err = a.settle()
		}
		if err != nil {
			return cut(err)
		}
	}
}

func cut(err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("the stream ended before the pass did: the source stopped sending")
	}
	return err
}

func (a *applier) finish() error {
	dirs := make([]string, 0, len(a.dirTimes))
	for d := range a.dirTimes {
		dirs = append(dirs, d)
	}
	sorted.By(dirs, func(x, y string) int {
		return strings.Count(y, "/") - strings.Count(x, "/") + boolInt(x == "") - boolInt(y == "")
	})
	for _, d := range dirs {
		p, err := safePath(a.root, d)
		if err != nil {
			return err
		}
		if err := a.setTime(p, a.dirTimes[d]); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return a.settle()
}

// arrived notes the time that settle gives the file at p.
func (a *applier) arrived(p string, t fileTail) {
	a.times = append(a.times, fileTime{p, a.mtime(t)})
	a.held += len(p) + 64
}

// settle flushes, then gives the files that arrived the source's times: a
// file that has it is whole on disk. Until then they have the time
// unfinished.
func (a *applier) settle() error {
	if err := a.toDisk(); err != nil {
		return err
	}
	for _, t := range a.times {
		if err := a.setTime(t.path, t.mtime); err != nil {
			return err
		}
	}
	a.times, a.held = nil, 0
	return nil
}

// toDisk flushes. After a flush that fails the page cache may show blocks
// the disk doesn't have, which a patch would keep, and nothing says in which
// files: all get the time distrusted. The next flush doesn't report it again.
func (a *applier) toDisk() error {
	err := a.flush()
	if err == nil {
		return nil
	}
	a.times = nil
	return errors.Join(fmt.Errorf("flush %s to disk: %w", a.root, err), walk(a.root, func(e entry) error {
		if e.typ != typeFile {
			return nil
		}
		return setTime(filepath.Join(a.root, e.path), distrusted)
	}))
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (a *applier) touch(rel string) {
	if rel == "" {
		return
	}
	parent := path.Dir(rel)
	if parent == "." {
		parent = ""
	}
	if _, ok := a.dirTimes[parent]; ok {
		return
	}
	p, err := safePath(a.root, parent)
	if err != nil {
		return
	}
	if st, err := lstat(p); err == nil {
		a.dirTimes[parent] = st.Mtim.Nano()
	}
}

func (a *applier) prepare(rel string) (string, error) {
	if rel == "" {
		return "", errors.New("the stream replaces the volume's root: it is damaged")
	}
	p, err := safePath(a.root, rel)
	if err != nil {
		return "", err
	}
	a.touch(rel)
	if err := os.RemoveAll(p); err != nil {
		return "", err
	}
	return p, nil
}

func (a *applier) delete(rel string) error {
	if _, err := a.prepare(rel); err != nil {
		return err
	}
	a.rep.Deleted++
	return nil
}

func (a *applier) dirOrMeta(op byte, rel string, mode uint32, uid, gid int, mtime int64) error {
	p, err := safePath(a.root, rel)
	if err != nil {
		return err
	}
	st, err := lstat(p)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	isDir := exists && st.Mode&syscall.S_IFMT == syscall.S_IFDIR
	if op == opDir && !isDir {
		if p, err = a.prepare(rel); err != nil {
			return err
		}
		if err := os.Mkdir(p, 0o700); err != nil {
			return err
		}
		isDir = true
	} else if op == opMeta && !exists {
		return fmt.Errorf("%s is gone from the target during the pass", p)
	}
	if err := os.Lchown(p, uid, gid); err != nil {
		return err
	}
	a.rep.Changed++
	if exists && st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
		return nil
	}
	if err := syscall.Chmod(p, mode); err != nil {
		return &os.PathError{Op: "chmod", Path: p, Err: err}
	}
	if isDir {
		a.dirTimes[rel] = mtime
		return nil
	}
	return a.setTime(p, mtime)
}

func (a *applier) file(rel string) error {
	p, err := safePath(a.root, rel)
	if err != nil || rel == "" {
		return errors.Join(err, errors.New("a file in place of the volume's root: the stream is damaged"))
	}
	a.touch(rel)
	f, tmp, err := a.createTemp(filepath.Dir(p))
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	h := sha256.New()
	for {
		size := a.r.uint()
		if a.r.err != nil {
			return a.r.err
		}
		if size == 0 {
			break
		}
		b, err := a.chunk(size)
		if err != nil {
			return err
		}
		h.Write(b)
		if _, err := f.Write(b); err != nil {
			return err
		}
		a.rep.Bytes += int64(size)
	}
	t, err := a.tail(h)
	if err != nil {
		return err
	}
	if !t.intact {
		return fmt.Errorf("%s arrived damaged: its SHA-256 doesn't match the source's", p)
	}
	if err := errors.Join(t.apply(f), f.Close(), setTime(tmp, unfinished)); err != nil {
		return err
	}
	if st, err := lstat(p); err == nil && st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, p); err != nil {
		return err
	}
	done = true
	a.rep.Changed++
	a.arrived(p, t)
	return nil
}

// chunk reads the next size bytes of a file, valid until the next one.
func (a *applier) chunk(size uint64) ([]byte, error) {
	if size > chunkSize {
		return nil, fmt.Errorf("a chunk of %d bytes in the stream: it is damaged", size)
	}
	b := a.buf[:size]
	_, err := io.ReadFull(a.r.r, b)
	a.r.fail(err)
	return b, a.r.err
}

// fileTail is what follows a file's bytes; intact is whether they match
// the SHA-256 in it.
type fileTail struct {
	intact   bool
	mode     uint32
	uid, gid int
	mtime    int64
	racy     bool
}

func (a *applier) tail(h hash.Hash) (fileTail, error) {
	sum := make([]byte, sha256.Size)
	if a.r.err == nil {
		_, err := io.ReadFull(a.r.r, sum)
		a.r.fail(err)
	}
	t := fileTail{intact: bytes.Equal(sum, h.Sum(nil)), mode: uint32(a.r.uint()), uid: int(a.r.uint()), gid: int(a.r.uint()), mtime: a.r.int(), racy: a.r.byte() != 0}
	return t, a.r.err
}

func (t fileTail) apply(f *os.File) error {
	if err := f.Chown(t.uid, t.gid); err != nil {
		return err
	}
	if err := syscall.Fchmod(int(f.Fd()), t.mode); err != nil {
		return &os.PathError{Op: "chmod", Path: f.Name(), Err: err}
	}
	return nil
}

// mtime is the time a file gets: 0 for a racy one, so that the next pass
// sends it again.
func (a *applier) mtime(t fileTail) int64 {
	if t.racy {
		a.rep.Racy++
		return 0
	}
	return t.mtime
}

func (a *applier) createTemp(dir string) (*os.File, string, error) {
	for {
		a.tmp++
		p := filepath.Join(dir, ".dock-sync-tmp-"+strconv.Itoa(a.tmp))
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return f, p, err
	}
}

func (a *applier) symlink(rel, target string, uid, gid int) error {
	p, err := a.prepare(rel)
	if err != nil {
		return err
	}
	if err := os.Symlink(target, p); err != nil {
		return err
	}
	if err := os.Lchown(p, uid, gid); err != nil {
		return err
	}
	a.rep.Changed++
	return nil
}

func (a *applier) hardlink(rel, to string) error {
	src, err := safePath(a.root, to)
	if err != nil {
		return err
	}
	p, err := a.prepare(rel)
	if err != nil {
		return err
	}
	if err := os.Link(src, p); err != nil {
		return err
	}
	a.rep.Changed++
	return nil
}

func (a *applier) node(rel string, mode uint32, rdev uint64, uid, gid int, mtime int64) error {
	p, err := a.prepare(rel)
	if err != nil {
		return err
	}
	if err := syscall.Mknod(p, mode, int(rdev)); err != nil {
		return &os.PathError{Op: "mknod", Path: p, Err: err}
	}
	if err := os.Lchown(p, uid, gid); err != nil {
		return err
	}
	if err := syscall.Chmod(p, mode&0o7777); err != nil {
		return &os.PathError{Op: "chmod", Path: p, Err: err}
	}
	if err := setTime(p, mtime); err != nil {
		return err
	}
	a.rep.Changed++
	return nil
}

// setTime gives p the source's time. The check compares times, so one the
// file system can't hold ends the pass.
func (a *applier) setTime(p string, mtime int64) error {
	if err := setTime(p, mtime); err != nil || a.timeOf == nil {
		return err
	}
	if got, err := a.timeOf(p); err != nil || got != mtime {
		return errors.Join(err, errRoundedTimes)
	}
	return nil
}

func timeOf(p string) (int64, error) {
	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil {
		return 0, &os.PathError{Op: "lstat", Path: p, Err: err}
	}
	return st.Mtim.Nano(), nil
}

func setTime(p string, mtime int64) error {
	ts := unix.NsecToTimespec(mtime)
	if err := unix.UtimesNanoAt(unix.AT_FDCWD, p, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return &os.PathError{Op: "utimes", Path: p, Err: err}
	}
	return nil
}
