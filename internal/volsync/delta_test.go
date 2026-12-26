//go:build linux

package volsync

import (
	"bytes"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
// same pass.
func TestPatchFallsBackToTheWholeFile(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	base := noise(1, 1<<20)
	now := bytes.Clone(base)
	copy(now, "changed")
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
	sent, err := Send(src, &spoilAfterSums{r: manR, sums: 1 << 20 / blockSize * 8, spoil: func() {
		f, err := os.OpenFile(filepath.Join(dst, "f"), os.O_WRONLY, 0)
		if err == nil {
			_, err = f.WriteAt([]byte("spoiled"), 900_000)
			_ = f.Close()
		}
		if err != nil {
			t.Error(err)
		}
	}}, opsW, Final)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-recv; err != nil {
		t.Fatal(err)
	}
	if sent.Bytes != blockSize+1<<20 {
		t.Fatalf("sent %d bytes, want the changed block and then the whole file", sent.Bytes)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "f")); !bytes.Equal(b, now) {
		t.Fatal("the target differs")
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

// TestPatchLeavesOtherNamesAlone: a file with hard links goes whole, so a
// name that no longer belongs to it keeps its bytes.
func TestPatchLeavesOtherNamesAlone(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	old := time.Now().Add(-time.Hour)
	base := string(noise(1, 1<<20))
	write(t, filepath.Join(src, "a"), base, old)
	if err := os.Link(filepath.Join(src, "a"), filepath.Join(src, "b")); err != nil {
		t.Fatal(err)
	}
	pass(t, src, dst, Final)
	if err := os.Remove(filepath.Join(src, "a")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(src, "a"), "changed"+base[7:], old.Add(time.Minute))
	pass(t, src, dst, Final)
	for name, want := range map[string]string{"a": "changed" + base[7:], "b": base} {
		if b, _ := os.ReadFile(filepath.Join(dst, name)); string(b) != want {
			t.Errorf("%s differs", name)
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
	if sent, _ := pass(t, src, dst, Check); !slices.Contains(sent.Differences, "/f") {
		t.Fatalf("the half patched file passes for the source's: %+v", sent)
	}
	pass(t, src, dst, Final)
	if b, _ := os.ReadFile(filepath.Join(dst, "f")); !bytes.Equal(b, now) {
		t.Fatal("the target differs")
	}
}

// TestLivePatchOfAFileThatIsGone: a file removed after the source asked for
// its sums is deleted on the target, and the files after it still arrive.
func TestLivePatchOfAFileThatIsGone(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	old := time.Now().Add(-time.Hour)
	for i, name := range []string{"a", "b"} {
		write(t, filepath.Join(src, name), string(noise(uint64(i), 1<<20)), old)
		write(t, filepath.Join(dst, name), string(noise(9, 1<<20)), old.Add(-time.Minute))
	}
	manR, manW := io.Pipe()
	opsR, opsW := io.Pipe()
	recv := make(chan error, 1)
	go func() {
		_, err := Recv(dst, opsR, manW)
		_ = opsR.CloseWithError(err)
		recv <- err
	}()
	gone := &onFirstWrite{w: opsW, do: func() { _ = os.Remove(filepath.Join(src, "a")) }}
	sent, err := Send(src, manR, gone, Live)
	if err != nil || sent.Deleted != 1 {
		t.Fatalf("%+v, %v", sent, err)
	}
	if err := <-recv; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "a")); !os.IsNotExist(err) {
		t.Fatalf("a is still there: %v", err)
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
