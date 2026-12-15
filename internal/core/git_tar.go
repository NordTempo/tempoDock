package core

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"strings"
)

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
		return invalid("directory %s/ is not in the commit; fix the connection's directory with `dock git connect ... --dir`", dir)
	}
	return invalid("the commit has no files")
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
