package repohost

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
)

type archiver struct{ d Deps }

// open fetches a host's gzipped archive of a commit (get) and
// reads it as the build context at dir (rerootTar), streaming; closing
// the reader it returns closes the response.
func (a archiver) open(get func() (*http.Response, error), sha, dir, host string) (io.ReadCloser, error) {
	resp, err := get()
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%s's archive of %s is not gzip: %w", host, ShortSHA(sha), err)
	}
	pr, pw := io.Pipe()
	a.d.Go("reading a repository's archive", func() {
		// What the reader gets if reading panics.
		err := errors.New("reading a repository's archive failed on a bug in Dock")
		defer func() {
			_ = resp.Body.Close()
			_ = pw.CloseWithError(err)
		}()
		err = rerootTar(tar.NewReader(gz), pw, dir)
	})
	return &tarballReader{PipeReader: pr, body: resp.Body}, nil
}

type tarballReader struct {
	*io.PipeReader
	body io.Closer
}

func (t *tarballReader) Close() error {
	_ = t.body.Close()
	return t.PipeReader.Close()
}

// rerootTar copies a repository's archive, whose entries all sit in one
// top-level directory ("owner-repo-sha/" on GitHub), to w as a plain tar rooted at
// dir inside that directory ("" for the repository root): the build
// context `dock deploy` would upload from there, dock.toml included.
// Entries outside dir are skipped. It streams entry by entry.
func rerootTar(tr *tar.Reader, w io.Writer, dir string) error {
	tw := tar.NewWriter(w)
	top, found := "", false
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the repository's archive: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		first, rest, _ := strings.Cut(h.Name, "/")
		if top == "" {
			top = first
		} else if first != top {
			return fmt.Errorf("the repository's archive has %q outside its top directory %s/", h.Name, top)
		}
		name, ok := within(rest, dir)
		if !ok || name == "" {
			continue
		}
		if h.Typeflag == tar.TypeLink {

			_, target, _ := strings.Cut(h.Linkname, "/")
			if h.Linkname, ok = within(target, dir); !ok || h.Linkname == "" {
				continue
			}
		}
		h.Name = name
		h.Format = tar.FormatUnknown
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return fmt.Errorf("read the repository's archive: %w", err)
		}
		found = true
	}
	switch {
	case found:
		return tw.Close()
	case dir != "":
		return datapanel.Errorf(apitypes.CodeValidation, "directory %s/ is not in the commit; fix the connection's directory with `dock git connect ... --dir`", dir)
	}
	return datapanel.Errorf(apitypes.CodeValidation, "the commit has no files")
}

// within returns p relative to dir when p is dir or inside it.
func within(p, dir string) (string, bool) {
	if dir == "" {
		return p, true
	}
	if p == dir || p == dir+"/" {
		return "", true
	}
	return strings.CutPrefix(p, dir+"/")
}
