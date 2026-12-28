//go:build linux

package volsync

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func noise(seed uint64, n int) []byte {
	b := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{byte(seed)}).Read(b)
	return b
}

// TestPatchesMakeTheTargetEqual: large files that changed the ways a
// database's do arrive byte for byte and in place, and only their changed
// blocks cross.
func TestPatchesMakeTheTargetEqual(t *testing.T) {
	const size = 9<<20 + 1234
	base := noise(1, size)
	edit := func(at int, b []byte) []byte {
		out := bytes.Clone(base)
		copy(out[at:], b)
		return out
	}
	for name, tc := range map[string]struct {
		now []byte
		max int64
	}{
		"a block":        {edit(5<<20, []byte("new")), blockSize},
		"across a chunk": {edit(chunkSize-2, []byte("news")), 2 * blockSize},
		"the last bytes": {edit(size-3, []byte("end")), blockSize},
		"grown":          {append(bytes.Clone(base), noise(2, 300_000)...), 300_000 + blockSize},
		"shrunk":         {base[:4<<20+77], blockSize},
		"a hole":         {edit(1<<20, make([]byte, 2<<20)), 2 << 20},
		"all over":       {noise(3, size), size},
		"same bytes":     {base, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src, dst := t.TempDir(), t.TempDir()
			old := time.Now().Add(-time.Hour)
			write(t, filepath.Join(dst, "f"), string(base), old)
			write(t, filepath.Join(src, "f"), string(tc.now), old.Add(time.Minute))
			if err := os.Chmod(filepath.Join(dst, "f"), 0o600); err != nil {
				t.Fatal(err)
			}
			before, _ := lstat(filepath.Join(dst, "f"))
			sent, got := pass(t, src, dst, Final)
			if sent.Bytes > tc.max || got.Bytes != sent.Bytes || got.Changed != sent.Changed {
				t.Fatalf("sent %+v, applied %+v, at most %d bytes differ", sent, got, tc.max)
			}
			if b, err := os.ReadFile(filepath.Join(dst, "f")); err != nil || !bytes.Equal(b, tc.now) {
				t.Fatalf("the target differs: %d bytes, %v", len(b), err)
			}
			if after, _ := lstat(filepath.Join(dst, "f")); after.Ino != before.Ino {
				t.Fatal("the file was replaced, not patched")
			}
			if sent, _ := pass(t, src, dst, Check); sent.Changed != 0 {
				t.Fatalf("the check finds %+v", sent)
			}
		})
	}
}

// TestPatchFallsBackToTheWholeFile: the target's file changes between its
// sums and the patch, so the patched file is wrong: it goes whole in the
// same pass. A stream that ends before the whole file arrived leaves one
// the next pass doesn't take for the source's.
func TestPatchFallsBackToTheWholeFile(t *testing.T) {
	const size = 1 << 20
	base := noise(1, size)
	now := bytes.Clone(base)
	copy(now, "changed")
	for name, left := range map[string]int{"arrives": 1 << 30, "is cut": 300_000} {
		t.Run(name, func(t *testing.T) {
			src, dst := t.TempDir(), t.TempDir()
			old := time.Now().Add(-time.Hour)
			write(t, filepath.Join(src, "f"), string(now), old)
			write(t, filepath.Join(dst, "f"), string(base), old.Add(-time.Hour))
			manR, manW := io.Pipe()
			opsR, opsW := io.Pipe()
			recv := make(chan error, 1)
			go func() {
				_, err := Recv(dst, opsR, manW)
				_ = opsR.CloseWithError(err)
				recv <- err
			}()
			sent, serr := Send(src, &spoilAfterSums{r: manR, sums: size / blockSize * 8, spoil: func() {
				f, err := os.OpenFile(filepath.Join(dst, "f"), os.O_WRONLY, 0)
				if err == nil {
					_, err = f.WriteAt([]byte("spoiled"), 900_000)
					_ = f.Close()
				}
				if err != nil {
					t.Error(err)
				}
			}}, &cutWriter{w: opsW, left: left}, Final)
			_ = opsW.Close()
			rerr := <-recv
			cut := left < size
			if sent.Bytes <= blockSize || !cut && sent.Bytes != blockSize+size {
				t.Fatalf("sent %d bytes, want the changed block and then the whole file", sent.Bytes)
			}
			if cut != (serr != nil) || cut != (rerr != nil) {
				t.Fatalf("send: %v, recv: %v", serr, rerr)
			}
			if rerr != nil {
				if check, _ := pass(t, src, dst, Check); !slices.Contains(check.Differences, "/f") {
					t.Fatalf("the wrong file passes for the source's: %+v", check)
				}
				pass(t, src, dst, Final)
			}
			if b, _ := os.ReadFile(filepath.Join(dst, "f")); !bytes.Equal(b, now) {
				t.Fatal("the target differs")
			}
		})
	}
}

// spoilAfterSums calls spoil once the target sent all its sums, before the
// source sees the last of them.
type spoilAfterSums struct {
	r     io.Reader
	sums  int
	spoil func()
	list  bool
}

func (s *spoilAfterSums) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if !s.list {
		s.list = true // the list of two entries is one write
		return n, err
	}
	if s.sums > 0 {
		if s.sums -= n; s.sums <= 0 {
			s.spoil()
		}
	}
	return n, err
}

// TestHardLinksGoWhole: a patch would reach every name of the target's
// file, and a name linked to it during the walk would miss a second try.
func TestHardLinksGoWhole(t *testing.T) {
	const size = 1 << 20
	old := time.Now().Add(-time.Hour)
	base := string(noise(1, size))
	now := "changed" + base[7:]
	for name, linked := range map[string]string{"on the source": "src", "on the target": "dst"} {
		t.Run(name, func(t *testing.T) {
			dirs := map[string]string{"src": t.TempDir(), "dst": t.TempDir()}
			write(t, filepath.Join(dirs["dst"], "a"), base, old)
			write(t, filepath.Join(dirs["src"], "a"), now, old.Add(time.Minute))
			if err := os.Link(filepath.Join(dirs[linked], "a"), filepath.Join(dirs[linked], "b")); err != nil {
				t.Fatal(err)
			}
			if sent, _ := pass(t, dirs["src"], dirs["dst"], Final); sent.Bytes != size {
				t.Fatalf("sent %+v, want the file whole", sent)
			}
			if b, _ := os.ReadFile(filepath.Join(dirs["dst"], "a")); string(b) != now {
				t.Error("a differs")
			}
			if sent, _ := pass(t, dirs["src"], dirs["dst"], Check); sent.Changed != 0 {
				t.Errorf("the check finds %+v", sent)
			}
		})
	}
}

// TestNamesSplitOnTheSource: two names of one file, moved, become two files
// of the same size and time on the source. The next move brings each its own
// bytes, though the target still has them as one.
func TestNamesSplitOnTheSource(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	old := time.Now().Add(-time.Hour)
	base := string(noise(1, 1<<20))
	write(t, filepath.Join(src, "a"), base, old)
	if err := os.Link(filepath.Join(src, "a"), filepath.Join(src, "b")); err != nil {
		t.Fatal(err)
	}
	pass(t, src, dst, Final)
	want := map[string]string{"a": base, "b": "changed" + base[7:]}
	if err := os.Remove(filepath.Join(src, "b")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(src, "b"), want["b"], old)
	pass(t, src, dst, Final)
	for name, data := range want {
		if b, _ := os.ReadFile(filepath.Join(dst, name)); string(b) != data {
			t.Errorf("%s differs", name)
		}
	}
	if sent, _ := pass(t, src, dst, Check); sent.Changed != 0 {
		t.Errorf("the check finds %+v", sent)
	}
}

// TestSomethingElseInTheFilesPlace: a link, a directory or a FIFO where the
// target should have the file, before it lists its files or after, gives way
// to the source's file, and nothing at the link's end changes.
func TestSomethingElseInTheFilesPlace(t *testing.T) {
	const size = 1 << 20
	outside := t.TempDir()
	victim, untouched := filepath.Join(outside, "victim"), noise(7, size)
	for name, put := range map[string]func(p string) error{
		"a link":      func(p string) error { return os.Symlink(victim, p) },
		"a directory": func(p string) error { return os.MkdirAll(filepath.Join(p, "inner"), 0o755) },
		"a FIFO":      func(p string) error { return syscall.Mkfifo(p, 0o600) },
	} {
		for when, listed := range map[string]bool{"before the list": false, "after the list": true} {
			t.Run(name+" "+when, func(t *testing.T) {
				src, dst := t.TempDir(), t.TempDir()
				old := time.Now().Add(-time.Hour)
				base := noise(1, size)
				write(t, victim, string(untouched), old)
				write(t, filepath.Join(dst, "f"), string(base), old)
				copy(base, "changed")
				write(t, filepath.Join(src, "f"), string(base), old.Add(time.Minute))
				swap := func() {
					if err := errors.Join(os.Remove(filepath.Join(dst, "f")), put(filepath.Join(dst, "f"))); err != nil {
						t.Error(err)
					}
				}
				if !listed {
					swap()
				}
				_, serr, rerr := joined(t, src, dst, Final, flushing(noFlush), func(w io.Writer) io.Writer {
					if !listed {
						return w
					}
					return &onFirstWrite{w: w, do: swap}
				})
				if serr != nil || rerr != nil {
					t.Fatal(serr, rerr)
				}
				st, err := lstat(filepath.Join(dst, "f"))
				if err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG {
					t.Fatalf("not a file: %+v, %v", st, err)
				}
				if b, _ := os.ReadFile(filepath.Join(dst, "f")); !bytes.Equal(b, base) {
					t.Error("the target differs")
				}
				if b, _ := os.ReadFile(victim); !bytes.Equal(b, untouched) {
					t.Error("the file at the link's end changed")
				}
				if names, err := readNames(outside); err != nil || len(names) != 1 {
					t.Errorf("outside the volume: %v, %v", names, err)
				}
				if st, _ := lstat(victim); st.Mtim.Nano() != old.UnixNano() {
					t.Error("the time of the file at the link's end changed")
				}
			})
		}
	}
}

// TestLivePatchOfARecentFileGoesAgain: a patched file modified just now is
// racy too: a write of the same size in the same clock tick still arrives.
func TestLivePatchOfARecentFileGoesAgain(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	base, now := noise(1, 1<<20), time.Now()
	write(t, filepath.Join(dst, "f"), string(base), now.Add(-time.Hour))
	copy(base, "first")
	write(t, filepath.Join(src, "f"), string(base), now)
	if sent, _ := pass(t, src, dst, Live); sent.Racy != 1 || sent.Bytes != blockSize {
		t.Fatalf("live pass: %+v", sent)
	}
	copy(base, "again")
	write(t, filepath.Join(src, "f"), string(base), now)
	pass(t, src, dst, Final)
	if b, _ := os.ReadFile(filepath.Join(dst, "f")); !bytes.Equal(b, base) {
		t.Fatal("the write after the live pass is lost")
	}
}

// TestLivePassSeesMappedWrites: a write through a memory map to a page that
// isn't on disk yet keeps the file's time. One after a live pass still
// arrives, in a file sent whole and in a patched one.
func TestLivePassSeesMappedWrites(t *testing.T) {
	for name, had := range map[string]bool{"whole": false, "patched": true} {
		t.Run(name, func(t *testing.T) {
			src, dst := t.TempDir(), t.TempDir()
			old := time.Now().Add(-time.Hour)
			base := noise(1, 1<<20)
			p := filepath.Join(src, "f")
			write(t, p, string(base), old)
			if had {
				write(t, filepath.Join(dst, "f"), string(base), old.Add(-time.Hour))
			}
			f, err := os.OpenFile(p, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			m, err := unix.Mmap(int(f.Fd()), 0, len(base), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = unix.Munmap(m) }()
			if err := f.Sync(); err != nil {
				t.Fatal(err)
			}
			copy(m, "first")
			if st, err := f.Stat(); err != nil || st.ModTime().Equal(old) {
				t.Skipf("this file system never sets the time of a mapped write (%v)", err)
			}
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}

			for _, mode := range []Mode{Live, Final} {
				if _, sendErr, recvErr := joined(t, src, dst, mode, flushing(noFlush), func(w io.Writer) io.Writer { return w }); sendErr != nil || recvErr != nil {
					t.Fatal(sendErr, recvErr)
				}
				if mode == Live {
					copy(m, "again")
				}
			}
			if b, err := os.ReadFile(filepath.Join(dst, "f")); err != nil || !bytes.Equal(b, m) {
				t.Fatalf("the write after the live pass is lost: %q, %v", b[:min(5, len(b))], err)
			}
		})
	}
}

// joined runs a pass with fs as the target's file system and what the source writes to
// passed through ops, and returns both sides' errors. It fails after
// 20 seconds: the two wait for each other.
func joined(t *testing.T, src, dst string, mode Mode, fs fileSystem, ops func(io.Writer) io.Writer) (sent Report, sendErr, recvErr error) {
	t.Helper()
	manR, manW := io.Pipe()
	opsR, opsW := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		got := make(chan error, 1)
		go func() {
			_, err := recv(dst, opsR, manW, fs)
			_ = manW.CloseWithError(err)
			_ = opsR.CloseWithError(err)
			got <- err
		}()
		sent, sendErr = Send(src, manR, ops(opsW), mode)
		_ = opsW.Close()
		recvErr = <-got
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the source and the target wait for each other")
	}
	return sent, sendErr, recvErr
}

// flushing is a file system with exact times whose flush is fn.
func flushing(fn func() error) fileSystem {
	return fileSystem{syncfs: func(*os.File) error { return fn() }, keepsTimes: func(*os.File) timeKeeping { return exactTimes }}
}

func noFlush() error { return nil }

// TestTimesFollowTheDisk: what a power cut can leave. The time unfinished
// is flushed for every file before any block is written, whole files have it
// from the start, and all bytes are flushed before the source's times are
// set, in two flushes however many files there are. So a file with the
// source's time is whole on disk.
func TestTimesFollowTheDisk(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	base := noise(1, 1<<20)
	now := bytes.Clone(base)
	copy(now, "changed")
	old := time.Now().Add(-time.Hour)
	const files = 5
	for i := range files {
		write(t, filepath.Join(dst, fmt.Sprint(i)), string(base), old.Add(-time.Minute))
		write(t, filepath.Join(src, fmt.Sprint(i)), string(now), old)
	}
	whole := []string{"new", "small", "linked", "name"}
	for _, name := range whole[:3] {
		write(t, filepath.Join(src, name), name, old)
	}
	write(t, filepath.Join(dst, "small"), "before", old.Add(-time.Minute))
	if err := os.Link(filepath.Join(src, "linked"), filepath.Join(src, "name")); err != nil {
		t.Fatal(err)
	}
	flushes := 0
	_, serr, rerr := joined(t, src, dst, Final, flushing(func() error {
		flushes++
		for _, name := range whole {
			if st, err := lstat(filepath.Join(dst, name)); err != nil || st.Mtim.Nano() != unfinished {
				t.Errorf("flush %d: %s has the time %d before it (%v)", flushes, name, st.Mtim.Nano(), err)
			}
		}
		for i := range files {
			name := filepath.Join(dst, fmt.Sprint(i))
			b, err := os.ReadFile(name)
			st, serr := lstat(name)
			if err != nil || serr != nil {
				return errors.Join(err, serr)
			}
			switch {
			case flushes == 1 && (!bytes.Equal(b, base) || st.Mtim.Nano() != unfinished):
				t.Errorf("file %d was written to before its mark was flushed (time %d)", i, st.Mtim.Nano())
			case flushes == 2 && (!bytes.Equal(b, now) || st.Mtim.Nano() != unfinished):
				t.Errorf("file %d has the time %d before its blocks were flushed", i, st.Mtim.Nano())
			}
		}
		return nil
	}), func(w io.Writer) io.Writer { return w })
	if serr != nil || rerr != nil || flushes != 2 {
		t.Fatalf("%d flushes, %v, %v", flushes, serr, rerr)
	}
	if sent, _ := pass(t, src, dst, Check); sent.Changed != 0 {
		t.Fatalf("the check finds %+v", sent)
	}
}

// TestFailedFlushIsNotTrusted: a flush that fails fails the pass, and the
// next one sends every file whole, also one that changed since, instead of
// keeping blocks that only the page cache has.
func TestFailedFlushIsNotTrusted(t *testing.T) {
	for fails, name := range map[int]string{1: "the marks", 2: "the blocks"} {
		t.Run(name, func(t *testing.T) {
			src, dst := t.TempDir(), t.TempDir()
			base := noise(1, 1<<20)
			old := time.Now().Add(-time.Hour)
			write(t, filepath.Join(dst, "f"), string(base), old.Add(-time.Minute))
			write(t, filepath.Join(src, "new"), string(base), old)
			copy(base, "changed")
			write(t, filepath.Join(src, "f"), string(base), old)
			n := 0
			_, _, err := joined(t, src, dst, Final, flushing(func() error {
				if n++; n == fails {
					return syscall.EIO
				}
				return nil
			}), func(w io.Writer) io.Writer { return w })
			if !errors.Is(err, syscall.EIO) {
				t.Fatalf("the pass ended with %v", err)
			}
			for _, name := range []string{"f", "new"} {
				if st, err := lstat(filepath.Join(dst, name)); err != nil || st.Mtim.Nano() != 2_987_654_321 { // other versions know this value
					t.Errorf("%s has the time %d after the flush failed (%v)", name, st.Mtim.Nano(), err)
				}
			}
			write(t, filepath.Join(src, "new"), string(base), old.Add(time.Minute))
			if sent, _ := pass(t, src, dst, Final); sent.Bytes != 2<<20 {
				t.Fatalf("the next pass sent %+v, want both files whole", sent)
			}
			for _, name := range []string{"f", "new"} {
				if b, _ := os.ReadFile(filepath.Join(dst, name)); !bytes.Equal(b, base) {
					t.Errorf("%s differs", name)
				}
			}
		})
	}
}

// TestManyFilesFlushInBatches: the files that wait for their time take a
// bounded amount of memory, here with 4,000 byte names, and each batch is
// flushed before it gets its times, once: a file that changes after that
// keeps its new time.
func TestManyFilesFlushInBatches(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	deep := strings.Repeat(strings.Repeat("d", 250)+"/", 15)
	old := time.Now().Add(-time.Hour)
	const files = maxHeld/3900 + 100
	write(t, filepath.Join(src, deep, "0"), "x", old)
	dir, err := os.Open(filepath.Join(src, deep))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	ts := unix.NsecToTimespec(old.UnixNano())
	for i := 1; i < files; i++ {
		fd, err := unix.Openat(int(dir.Fd()), fmt.Sprint(i), unix.O_CREAT|unix.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(unix.UtimesNanoAt(int(dir.Fd()), fmt.Sprint(i), []unix.Timespec{ts, ts}, 0), unix.Close(fd)); err != nil {
			t.Fatal(err)
		}
	}
	var waiting []int
	var settled string
	_, serr, rerr := joined(t, src, dst, Final, flushing(func() error {
		n := 0
		err := walk(dst, func(e entry) error {
			if e.typ == typeFile && e.mtime == unfinished {
				n++
			} else if e.typ == typeFile {
				settled = e.path
			}
			return nil
		})
		waiting = append(waiting, n)
		if settled != "" {
			err = errors.Join(err, setTime(filepath.Join(dst, settled), 1))
		}
		return err
	}), func(w io.Writer) io.Writer { return w })
	if serr != nil || rerr != nil || len(waiting) != 2 || waiting[0]+waiting[1] != files {
		t.Fatalf("files that waited at each flush: %v of %d, %v, %v", waiting, files, serr, rerr)
	}
	if sent, _ := pass(t, src, dst, Check); !slices.Equal(sent.Differences, []string{"/" + settled}) {
		t.Fatalf("the check finds %d differences, want only the file changed after its flush", sent.Changed)
	}
}

// TestWholeFilesWithoutExactTimes: a target whose file system rounds times
// gets no patches.
func TestWholeFilesWithoutExactTimes(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	base := noise(1, 1<<20)
	old := time.Now().Add(-time.Hour)
	write(t, filepath.Join(dst, "f"), string(base), old)
	copy(base, "changed")
	fs := flushing(noFlush)
	fs.keepsTimes = func(*os.File) timeKeeping { return unknownTimes }
	write(t, filepath.Join(src, "f"), string(base), old.Add(time.Minute))
	sent, serr, rerr := joined(t, src, dst, Final, fs, func(w io.Writer) io.Writer { return w })
	if serr != nil || rerr != nil || sent.Bytes != 1<<20 {
		t.Fatalf("%+v, %v, %v, want the file whole", sent, serr, rerr)
	}
}

// TestRoundedTimes: a file system that rounds times takes files whose times
// it can hold, and refuses others in the first pass, since every check would
// find those changed.
func TestRoundedTimes(t *testing.T) {
	fs := flushing(noFlush)
	fs.keepsTimes = func(*os.File) timeKeeping { return roundedTimes }
	fs.timeOf = func(p string) (int64, error) {
		mtime, err := timeOf(p)
		return mtime / 1e9 * 1e9, err
	}
	whole := time.Unix(1_700_000_000, 0)
	for _, tc := range []struct {
		at   time.Time
		want error
	}{{whole, nil}, {whole.Add(time.Nanosecond), errRoundedTimes}} {
		src, dst := t.TempDir(), t.TempDir()
		write(t, filepath.Join(src, "f"), "data", tc.at)
		if err := os.Chtimes(src, whole, whole); err != nil {
			t.Fatal(err)
		}
		_, _, rerr := joined(t, src, dst, Live, fs, func(w io.Writer) io.Writer { return w })
		if !errors.Is(rerr, tc.want) {
			t.Errorf("a file of %v: %v, want %v", tc.at, rerr, tc.want)
		}
	}
}

// TestKeepsTimes: how a file system keeps times is what it gives back for
// one, on an unnamed file; without those it can't say.
func TestKeepsTimes(t *testing.T) {
	open := func(p string) *os.File {
		d, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	if keepsTimes(open("/proc/self"), unix.Fstat) != unknownTimes {
		t.Error("procfs has no unnamed files, yet says how it keeps times")
	}
	dir := open(t.TempDir())
	fd, err := unix.Openat(int(dir.Fd()), ".", unix.O_TMPFILE|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
	if err != nil {
		t.Skipf("the temporary directory has no unnamed files: %v", err)
	}
	_ = unix.Close(fd)
	for round, want := range map[int64]timeKeeping{1: exactTimes, 100: roundedTimes, 1e9: roundedTimes} {
		if got := keepsTimes(dir, func(fd int, st *unix.Stat_t) error {
			err := unix.Fstat(fd, st)
			st.Mtim = unix.NsecToTimespec(st.Mtim.Nano() / round * round)
			return err
		}); got != want {
			t.Errorf("times in steps of %d ns: %v", round, got)
		}
	}
}

// TestShrunkFileBeforeAnother: the sums past a file's new end are skipped,
// so the next file is compared with its own.
func TestShrunkFileBeforeAnother(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	base := noise(1, 4<<20)
	old := time.Now().Add(-time.Hour)
	for _, name := range []string{"a", "b"} {
		write(t, filepath.Join(dst, name), string(base), old)
	}
	copy(base, "changed")
	write(t, filepath.Join(src, "a"), string(base[:1<<20]), old.Add(time.Minute))
	write(t, filepath.Join(src, "b"), string(base), old.Add(time.Minute))
	sent, serr, rerr := joined(t, src, dst, Final, flushing(noFlush), func(w io.Writer) io.Writer { return w })
	if serr != nil || rerr != nil || sent.Bytes != 2*blockSize {
		t.Fatalf("%+v, %v, %v, want a block of each", sent, serr, rerr)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "b")); !bytes.Equal(b, base) {
		t.Error("b differs")
	}
}

// TestManyFilesGoneFromTheTarget: files that vanish after the target listed
// them are asked for whole, also when the list of them is longer than
// everything between the two sides holds.
func TestManyFilesGoneFromTheTarget(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	deep := filepath.Join(strings.Repeat("a", 250), strings.Repeat("b", 250), strings.Repeat("c", 250))
	old := time.Now().Add(-time.Hour)
	data := string(noise(1, minPatch))
	const files = 600 // 450 KB of names; each side buffers 256 KB
	for i := range files {
		name := filepath.Join(deep, fmt.Sprint(i))
		write(t, filepath.Join(src, name), data, old)
		write(t, filepath.Join(dst, name), "", old)
		if err := os.Truncate(filepath.Join(dst, name), minPatch); err != nil {
			t.Fatal(err)
		}
	}
	sent, serr, rerr := joined(t, src, dst, Final, flushing(noFlush), func(w io.Writer) io.Writer {
		return &onFirstWrite{w: w, do: func() {
			for i := range files {
				_ = os.Remove(filepath.Join(dst, deep, fmt.Sprint(i)))
			}
		}}
	})
	if serr != nil || rerr != nil || sent.Bytes != 2*files*minPatch {
		t.Fatalf("%+v, %v, %v", sent, serr, rerr)
	}
	for i := range files {
		if b, _ := os.ReadFile(filepath.Join(dst, deep, fmt.Sprint(i))); string(b) != data {
			t.Fatalf("file %d differs", i)
		}
	}
}

// TestSendToATargetWithoutBlocks: a target whose list doesn't offer sums
// (an older dock-sync) is never asked for any.
func TestSendToATargetWithoutBlocks(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	old := time.Now().Add(-time.Hour)
	write(t, filepath.Join(src, "f"), string(noise(1, 1<<20)), old)
	write(t, filepath.Join(dst, "f"), string(noise(2, 1<<20)), old)
	var list, ops bytes.Buffer
	w := newWriter(&list)
	if err := walk(dst, func(e entry) error { e.mtime--; w.entry(e); return nil }); err != nil {
		t.Fatal(err)
	}
	w.byte(tagEnd)
	w.uint(2)
	if err := w.flush(); err != nil {
		t.Fatal(err)
	}
	sent, err := Send(src, &list, &ops, Final)
	if err != nil || sent.Bytes != 1<<20 || !strings.HasPrefix(ops.String(), "m\x00") {
		t.Fatalf("%+v, %v", sent, err)
	}
}

// TestCutPatchFails: a source that stops inside a patch fails the pass, and
// the half patched file differs for the next one, which repairs it.
func TestCutPatchFails(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	old := time.Now().Add(-time.Hour)
	now := noise(2, 4<<20)
	write(t, filepath.Join(src, "f"), string(now), old)
	write(t, filepath.Join(dst, "f"), string(noise(1, 4<<20)), old.Add(-time.Minute))
	manR, manW := io.Pipe()
	opsR, opsW := io.Pipe()
	errs := make(chan error, 1)
	go func() {
		_, err := Recv(dst, opsR, manW)
		_ = manW.Close()
		errs <- err
	}()
	go func() {
		_, _ = Send(src, manR, &cutWriter{w: opsW, left: 2 << 20}, Final)
		_ = opsW.Close()
	}()
	if err := <-errs; err == nil || !strings.Contains(err.Error(), "ended before the pass did") {
		t.Fatalf("got %v", err)
	}
	if st, err := lstat(filepath.Join(dst, "f")); err != nil || st.Mtim.Nano() != unfinished {
		t.Errorf("the half patched file has the time %d, %v", st.Mtim.Nano(), err)
	}
	if sent, _ := pass(t, src, dst, Check); !slices.Contains(sent.Differences, "/f") {
		t.Fatalf("the half patched file passes for the source's: %+v", sent)
	}
	// What arrived before the cut doesn't cross again.
	if sent, _ := pass(t, src, dst, Final); sent.Bytes > 3<<20 {
		t.Errorf("the pass after the cut sent %d bytes", sent.Bytes)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "f")); !bytes.Equal(b, now) {
		t.Fatal("the target differs")
	}
}

// TestLivePatchOfAFileThatIsGone: a file removed after the source asked for
// its sums, or whose directory became a file, is deleted on the target, and
// the files after it still arrive.
func TestLivePatchOfAFileThatIsGone(t *testing.T) {
	for name, dirToFile := range map[string]bool{"removed": false, "its directory is a file": true} {
		t.Run(name, func(t *testing.T) { livePatchOfAFileThatIsGone(t, dirToFile) })
	}
}

func livePatchOfAFileThatIsGone(t *testing.T, dirToFile bool) {
	src, dst := t.TempDir(), t.TempDir()
	old := time.Now().Add(-time.Hour)
	for i, name := range []string{"a/f", "b"} {
		write(t, filepath.Join(src, name), string(noise(uint64(i), 1<<20)), old)
		write(t, filepath.Join(dst, name), string(noise(9, 1<<20)), old.Add(-time.Minute))
	}
	sent, serr, rerr := joined(t, src, dst, Live, flushing(noFlush), func(w io.Writer) io.Writer {
		return &onFirstWrite{w: w, do: func() {
			_ = os.RemoveAll(filepath.Join(src, "a"))
			if dirToFile {
				write(t, filepath.Join(src, "a"), "file", old)
			}
		}}
	})
	if serr != nil || rerr != nil || sent.Deleted != 1 {
		t.Fatalf("%+v, %v, %v", sent, serr, rerr)
	}
	if _, err := os.Stat(filepath.Join(dst, "a/f")); !os.IsNotExist(err) {
		t.Fatalf("a/f is still there: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "b")); !bytes.Equal(b, noise(1, 1<<20)) {
		t.Fatal("b differs")
	}
}

// onFirstWrite calls do before the first write: the walk is over then, as
// its questions fit the buffer.
type onFirstWrite struct {
	w  io.Writer
	do func()
}

func (o *onFirstWrite) Write(p []byte) (int, error) {
	if o.do != nil {
		o.do()
		o.do = nil
	}
	return o.w.Write(p)
}
