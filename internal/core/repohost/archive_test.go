package repohost

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
)

func TestRerootTar(t *testing.T) {
	var src bytes.Buffer
	tw := tar.NewWriter(&src)
	for _, name := range []string{"o-r-1/", "o-r-1/a/", "o-r-1/a/x", "o-r-1/ab/y", "o-r-1/z"} {
		typ := byte(tar.TypeReg)
		if strings.HasSuffix(name, "/") {
			typ = tar.TypeDir
		}
		_ = tw.WriteHeader(&tar.Header{Name: name, Typeflag: typ, Mode: 0o644})
	}
	_ = tw.WriteHeader(&tar.Header{Name: "o-r-1/a/l", Typeflag: tar.TypeLink, Linkname: "o-r-1/a/x"})
	_ = tw.Close()
	names := func(dir string) ([]string, error) {
		var out bytes.Buffer
		if err := rerootTar(tar.NewReader(bytes.NewReader(src.Bytes())), &out, dir); err != nil {
			return nil, err
		}
		var got []string
		tr := tar.NewReader(&out)
		for {
			h, err := tr.Next()
			if err != nil {
				return got, nil
			}
			got = append(got, h.Name+">"+h.Linkname)
		}
	}
	if got, _ := names(""); !slices.Equal(got, []string{"a/>", "a/x>", "ab/y>", "z>", "a/l>a/x"}) {
		t.Fatalf("root: %q", got)
	}
	if got, _ := names("a"); !slices.Equal(got, []string{"x>", "l>x"}) {
		t.Fatalf("dir a: %q", got)
	}
	if _, err := names("nope"); datapanel.CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("missing dir: %v", err)
	}
}

// A panic while an archive is read reaches its reader as an error: the
// deploy fails instead of taking a cut-off archive for the whole commit.
func TestArchivePanicIsAnError(t *testing.T) {
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_ = w.Close()
	d := Deps{Go: func(_ string, fn func()) {
		go func() {
			defer func() { _ = recover() }()
			fn()
		}()
	}}
	body := io.MultiReader(bytes.NewReader(gz.Bytes()[:10]), panicReader{})
	rc, err := archiver{d}.open(func() (*http.Response, error) { return &http.Response{Body: io.NopCloser(body)}, nil }, "abc", "", "GitHub")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	if _, err := io.ReadAll(rc); err == nil || !strings.Contains(err.Error(), "failed on a bug in Dock") {
		t.Fatalf("read after a panic: %v", err)
	}
}

type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("boom") }
