package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestFindChangeKeepsNames: names reach the selection as they are, and a
// name with a line break, even a leading one, is refused.
func TestFindChangeKeepsNames(t *testing.T) {
	root := t.TempDir()
	// findChange classifies the files with changes.sh, committed in base.
	sh, err := os.ReadFile("../ci/changes.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "scripts/ci"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "scripts/ci/changes.sh"), sh, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "."},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "base"},
	} {
		if _, err := git(root, args...); err != nil {
			t.Fatal(err)
		}
	}
	add := func(name string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	add(" lead.go")
	add("café.go")
	ch, err := findChange(root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{" lead.go", "café.go"}; !slices.Equal(ch.files, want) {
		t.Errorf("files %q, want %q", ch.files, want)
	}
	add("\nbreak.go")
	if _, err := findChange(root, "HEAD"); err == nil || !strings.Contains(err.Error(), "line break") {
		t.Errorf("a name starting with a line break: %v, want a refusal", err)
	}
}
