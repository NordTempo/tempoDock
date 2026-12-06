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
	// The //go:embed patterns, to match a deleted file (EmbedFiles lists
	// only those that exist).
	EmbedPatterns      []string
	TestEmbedPatterns  []string
	XTestEmbedPatterns []string
	TestGoFiles        []string
	XTestGoFiles       []string
	IgnoredGoFiles     []string
}

// graph is the root module's packages, keyed by directory relative to the
// repository root ("internal/core"), with what each package reads besides
// its Go files: embedded files and the paths its tests open relative to
// their directory ("../../web/src/routes").
type graph struct {
	pkgs     map[string]*pkg
	reads    map[string][]string // package dir -> repo-relative paths it reads
	replaced []string            // local directories go.mod replaces a module with
}

// loadGraph runs go list in dir (a module root under root) and returns its
// packages. Paths in the result are relative to root.
func loadGraph(root, dir string) (*graph, error) {
	// -tags integration: integration tests import packages too, and a
	// change to one must reach them (vet compiles them).
	cmd := exec.Command("go", "list", "-e", "-tags", "integration", "-json=ImportPath,Dir,Imports,TestImports,XTestImports,EmbedFiles,TestEmbedFiles,XTestEmbedFiles,EmbedPatterns,TestEmbedPatterns,XTestEmbedPatterns,TestGoFiles,XTestGoFiles,IgnoredGoFiles", "./...")
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list in %s: %w: %s", dir, err, stderr.String())
	}
	g := &graph{pkgs: map[string]*pkg{}, reads: map[string][]string{}}
	if g.replaced, err = localReplacements(root, dir); err != nil {
		return nil, err
	}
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

// localReplacements returns the directories, relative to root, that the
// go.mod in dir replaces modules with.
func localReplacements(root, dir string) ([]string, error) {
	cmd := exec.Command("go", "mod", "edit", "-json")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go mod edit -json in %s: %w", dir, err)
	}
	var mod struct {
		Replace []struct{ New struct{ Path string } }
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		return nil, err
	}
	var dirs []string
	for _, r := range mod.Replace {
		if p := r.New.Path; strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../") {
			rel, err := filepath.Rel(root, filepath.Join(dir, p))
			if err != nil {
				return nil, err
			}
			dirs = append(dirs, filepath.ToSlash(rel))
		}
	}
	return dirs, nil
}

// Relative paths a test opens: "../../web/src/routes" as a string,
// filepath.Join("..", "..", "web", "src") as literal arguments, or
// filepath.Join(root, "web", "src") after root := filepath.Join("..",
// "..") (or "../..") anywhere in the package's tests.
var (
	relString = regexp.MustCompile(`"(\.\./)+[^"]+"`)
	relJoin   = regexp.MustCompile(`"\.\.", ("\.\.", )*"[^"]+"(, "[^"]+")*`)
	relRoot   = regexp.MustCompile(`(\w+)\s*:?=\s*(?:filepath\.Join\(((?:"\.\.",?\s*)+)\)|"((?:\.\./)*\.\.)")`)
	rootJoin  = regexp.MustCompile(`Join\((\w+), ("[^"]+"(?:, "[^"]+")*)\)`)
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
	var srcs [][]byte
	for _, f := range slices.Concat(p.TestGoFiles, p.XTestGoFiles, p.IgnoredGoFiles) {
		if !strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, p.Dir, f))
		if err != nil {
			return nil, err
		}
		srcs = append(srcs, src)
	}
	roots := map[string]string{} // variable -> the relative directory it holds
	for _, src := range srcs {
		for _, m := range relRoot.FindAllSubmatch(src, -1) {
			if len(m[3]) > 0 {
				roots[string(m[1])] = string(m[3])
			} else {
				roots[string(m[1])] = strings.Repeat("../", strings.Count(string(m[2]), `".."`))
			}
		}
	}
	for _, src := range srcs {
		var rels []string
		for _, m := range relString.FindAll(src, -1) {
			rels = append(rels, strings.Trim(string(m), `"`))
		}
		for _, m := range relJoin.FindAll(src, -1) {
			rels = append(rels, strings.ReplaceAll(strings.Trim(string(m), `"`), `", "`, "/"))
		}
		for _, m := range rootJoin.FindAllSubmatch(src, -1) {
			if dir, ok := roots[string(m[1])]; ok {
				rels = append(rels, path.Join(dir, strings.ReplaceAll(strings.Trim(string(m[2]), `"`), `", "`, "/")))
			}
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
// testdata holds it, and a package whose //go:embed patterns name a
// deleted file. all is true when the change can affect every
// package: go.mod or go.sum, a module go.mod replaces with a local
// directory (third_party/huma), or a package that is gone, whose
// importers no longer build.
func (g *graph) changedPackages(files []string) (dirs []string, all bool) {
	set := map[string]bool{}
	for _, f := range files {
		switch f {
		case "go.mod", "go.sum":
			return nil, true
		}
		for _, r := range g.replaced {
			if strings.HasPrefix(f, r+"/") {
				return nil, true
			}
		}
		testdata := strings.Index(f, "/testdata/")
		if compiled(f) && !strings.HasSuffix(f, ".go") && testdata < 0 {
			if _, ok := g.pkgs[path.Dir(f)]; ok {
				set[path.Dir(f)] = true
			}
		}
		if strings.HasSuffix(f, ".go") && testdata < 0 {
			dir := path.Dir(f)
			if _, ok := g.pkgs[dir]; ok {
				set[dir] = true
			} else if !exists(f) && !inNestedModule(dir) {
				return nil, true
			}
		}
		for dir, reads := range g.reads {
			for _, r := range reads {
				if f == r || strings.HasPrefix(f, r+"/") {
					set[dir] = true
				}
			}
		}
		if !exists(f) {
			for dir, p := range g.pkgs {
				if p.embeds(f) {
					set[dir] = true
				}
			}
		}
		if testdata >= 0 {
			if _, ok := g.pkgs[f[:testdata]]; ok {
				set[f[:testdata]] = true
			}
		}
	}
	return sortedKeys(set), false
}

// embeds reports whether one of p's //go:embed patterns names f (a path
// relative to the repository root), or a directory above it.
func (p *pkg) embeds(f string) bool {
	rel, ok := strings.CutPrefix(f, p.Dir+"/")
	if !ok {
		return false
	}
	for _, pat := range slices.Concat(p.EmbedPatterns, p.TestEmbedPatterns, p.XTestEmbedPatterns) {
		pat = strings.TrimPrefix(pat, "all:")
		for d := rel; d != "."; d = path.Dir(d) {
			if m, _ := path.Match(pat, d); m {
				return true
			}
		}
	}
	return false
}

// compiled reports whether go build compiles f into its directory's
// package besides Go source: assembly, C, C++, Objective-C, Fortran,
// SWIG and .syso objects.
func compiled(f string) bool {
	switch path.Ext(f) {
	case ".s", ".S", ".sx", ".c", ".h", ".cc", ".cpp", ".cxx", ".hh", ".hpp", ".hxx", ".m", ".f", ".F", ".for", ".f90", ".swig", ".swigcxx", ".syso":
		return true
	}
	return false
}

// inNestedModule reports whether dir lies in a module of its own
// (cmd/dock-caddy), which the root's graph doesn't hold.
func inNestedModule(dir string) bool {
	for ; dir != "." && dir != "/"; dir = path.Dir(dir) {
		if exists(path.Join(dir, "go.mod")) {
			return true
		}
	}
	return false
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
