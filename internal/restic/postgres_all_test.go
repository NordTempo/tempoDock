package restic

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A database whose own code never lets its load end is given up on and
// named, and the ones after it load.
func TestSharedPostgresRestoreGoesOnPastAHang(t *testing.T) {
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("no timeout")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"restic": `d=` + filepath.Join(dir, "work") + `
printf 'blog|blog_owner\ndocs|docs_owner\n' > $d/owners; touch $d/roles.sql $d/blog.dump $d/docs.dump`,
		"psql": `case "$*" in *" owner="*-XAtq*|*-XAtq*" owner="*) echo f; exit ;; esac
case "$*" in *-f*) ;; *) cat >> ` + filepath.Join(dir, "sql") + ` ;; esac`,
		"pg_restore": `case "$*" in -l*) echo toc ;; *"-d blog"*) sleep 60 ;; esac`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := strings.NewReplacer(pgAllDir, filepath.Join(dir, "work"), "$(("+pgLoadSeconds, "$((1").Replace(pgAllLoad)
	cmd := exec.Command("sh", "-c", "set -eu\nR=restic\n"+script)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "PGDATABASE=postgres", "DOCK_SNAPSHOT=aaaa"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	if got := Named(string(out), NotRestored); got != "blog" || !strings.Contains(string(out), `gave up on "blog"`) {
		t.Errorf("not restored: %q\n%s", got, out)
	}
	if sql, err := os.ReadFile(filepath.Join(dir, "sql")); err != nil || !strings.Contains(string(sql), "pg_terminate_backend") {
		t.Errorf("its session goes on: %v\n%s", err, sql)
	}
}

func TestNamedReadsTheLastLine(t *testing.T) {
	for output, want := range map[string]string{
		"":                                   "",
		NotBackedUp + " docs my-app\nmore\n": "docs, my-app",
		NotBackedUp + " -\n":                 "",
		NotBackedUp + "\nerror: " + NotBackedUp + " x\n" + NotBackedUp + " docs\n[]\n": "docs",
	} {
		if got := Named(output, NotBackedUp); got != want {
			t.Errorf("Named(%q) = %q, want %q", output, got, want)
		}
	}
}
