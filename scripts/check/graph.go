package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// pkg is one Go package of the root module, as go list describes it, with
// its directory relative to the repository root.
type pkg struct {
	ImportPath      string
	Dir             string
	Imports         []string
	TestImports     []string
	XTestImports    []string
	EmbedFiles      []string
	TestEmbedFiles  []string
	XTestEmbedFiles []string
	TestGoFiles     []string
	XTestGoFiles    []string
	IgnoredGoFiles  []string
}

// graph is the root module's packages, keyed by directory relative to the
// repository root ("internal/core"), with what each package reads besides
// its Go files: embedded files and the paths its tests open relative to
// their directory ("../../web/src/routes").
type graph struct {
	pkgs  map[string]*pkg
	reads map[string][]string // package dir -> repo-relative paths it reads
}

// loadGraph runs go list in dir (a module root under root) and returns its
// packages. Paths in the result are relative to root.
func loadGraph(root, dir string) (*graph, error) {
	cmd := exec.Command("go", "list", "-e", "-json=ImportPath,Dir,Imports,TestImports,XTestImports,EmbedFiles,TestEmbedFiles,XTestEmbedFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles", "./...")
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list in %s: %w: %s", dir, err, stderr.String())
	}
	g := &graph{pkgs: map[string]*pkg{}, reads: map[string][]string{}}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p pkg
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		rel, err := filepath.Rel(root, p.Dir)
		if err != nil {
			return nil, err
		}
		p.Dir = filepath.ToSlash(rel)
		g.pkgs[p.Dir] = &p
		reads, err := pkgReads(root, &p)
		if err != nil {
			return nil, err
		}
		g.reads[p.Dir] = reads
	}
	return g, nil
}

// Relative paths a test opens: "../../web/src/routes" as a string, or
// filepath.Join("..", "..", "web", "src") as literal arguments.
var (
	relString = regexp.MustCompile(`"(\.\./)+[^"]+"`)
	relJoin   = regexp.MustCompile(`"\.\.", ("\.\.", )*"[^"]+"(, "[^"]+")*`)
)

// pkgReads returns the repo-relative paths a package reads besides its Go
// files: what it embeds, and what its tests (integration tests too) open
// by a path relative to their directory. A path that leaves the
// repository, or is the root itself (a scan of the whole tree), counts as
// none.
func pkgReads(root string, p *pkg) ([]string, error) {
	var reads []string
	for _, f := range slices.Concat(p.EmbedFiles, p.TestEmbedFiles, p.XTestEmbedFiles) {
		reads = append(reads, path.Join(p.Dir, filepath.ToSlash(f)))
	}
	for _, f := range slices.Concat(p.TestGoFiles, p.XTestGoFiles, p.IgnoredGoFiles) {
		if !strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, p.Dir, f))
		if err != nil {
			return nil, err
		}
		var rels []string
		for _, m := range relString.FindAll(src, -1) {
			rels = append(rels, strings.Trim(string(m), `"`))
		}
		for _, m := range relJoin.FindAll(src, -1) {
			rels = append(rels, strings.ReplaceAll(strings.Trim(string(m), `"`), `", "`, "/"))
		}
		for _, rel := range rels {
			r := path.Join(p.Dir, rel)
			if r == "." || r == ".." || strings.HasPrefix(r, "../") {
				continue
			}
			reads = append(reads, r)
		}
	}
	slices.Sort(reads)
	return slices.Compact(reads), nil
}

// changedPackages returns the directories of the packages a change to
// files touches: a Go file's own package, a package that embeds a file
// or whose tests read it (or a directory above it), and a package whose
// testdata holds it. all is true when the change can affect every
// package (go.mod, go.sum).
func (g *graph) changedPackages(files []string) (dirs []string, all bool) {
	set := map[string]bool{}
	for _, f := range files {
		switch f {
		case "go.mod", "go.sum":
			return nil, true
		}
		if strings.HasSuffix(f, ".go") {
			if _, ok := g.pkgs[path.Dir(f)]; ok {
				set[path.Dir(f)] = true
			}
			continue
		}
		for dir, reads := range g.reads {
			for _, r := range reads {
				if f == r || strings.HasPrefix(f, r+"/") {
					set[dir] = true
				}
			}
		}
		if i := strings.Index(f, "/testdata/"); i >= 0 {
			if _, ok := g.pkgs[f[:i]]; ok {
				set[f[:i]] = true
			}
		}
	}
	return sortedKeys(set), false
}

// affected returns the packages to test for a change to dirs: those
// packages and the packages that import them (directly, tests included).
func (g *graph) affected(dirs []string) []string {
	set := map[string]bool{}
	changed := map[string]bool{}
	for _, d := range dirs {
		set[d] = true
		changed[g.pkgs[d].ImportPath] = true
	}
	for dir, p := range g.pkgs {
		for _, imp := range slices.Concat(p.Imports, p.TestImports, p.XTestImports) {
			if changed[imp] {
				set[dir] = true
				break
			}
		}
	}
	return sortedKeys(set)
}

// deps returns the directories of every package of the module that dir
// links (dir included, tests not).
func (g *graph) deps(dir string) map[string]bool {
	byPath := map[string]string{}
	for d, p := range g.pkgs {
		byPath[p.ImportPath] = d
	}
	seen := map[string]bool{}
	var walk func(d string)
	walk = func(d string) {
		if seen[d] {
			return
		}
		seen[d] = true
		for _, imp := range g.pkgs[d].Imports {
			if dd, ok := byPath[imp]; ok {
				walk(dd)
			}
		}
	}
	if _, ok := g.pkgs[dir]; ok {
		walk(dir)
	}
	return seen
}

// sortedKeys returns a set's members in order.
func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
