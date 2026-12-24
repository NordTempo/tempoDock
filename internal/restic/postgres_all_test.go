package restic

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// runAll runs one of a shared database's scripts with the tools given, each
// a shell script that finds the job's directory in $D, and a second for
// each database. It returns what it printed and the SQL it sent.
func runAll(t *testing.T, script string, tools map[string]string) (output, sql string) {
	t.Helper()
	output, sql, err := tryAll(t, script, tools)
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	return output, sql
}

// tryAll is runAll for a script that may fail.
func tryAll(t *testing.T, script string, tools map[string]string) (output, sql string, err error) {
	t.Helper()
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("no timeout")
	}
	dir := t.TempDir()
	bin, work := filepath.Join(dir, "bin"), filepath.Join(dir, "work")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range tools {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nD="+work+" SQL="+dir+"/sql\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script = strings.NewReplacer(pgAllDir, work, mysqlAllDir, work, "$(("+pgAllSeconds, "$((1", "timeout 30 ", "timeout 1 ",
		"limit=600", "limit=3", "sleep 30", "sleep 1", "-s KILL 30 ", "-s KILL 1 ").Replace(script)
	cmd := exec.Command("sh", "-c", "set -eu\nR=restic\n"+script)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "PGDATABASE=postgres", "DOCK_SNAPSHOT=aaaa", "DOCK_DB_HOST=db", "DOCK_DB_PORT=3306"}
	out, err := cmd.CombinedOutput()
	sent, _ := os.ReadFile(filepath.Join(dir, "sql"))
	return string(out), string(sent), err
}

// noPasswordInArgs fails when a tool that notes its arguments, on a line
// that starts with "args", was given a password it also got as SQL.
func noPasswordInArgs(t *testing.T, sql string) {
	t.Helper()
	made := regexp.MustCompile(`(?:PASSWORD|IDENTIFIED BY) '([0-9a-f]{48})'`).FindAllStringSubmatch(sql, -1)
	if len(made) == 0 {
		t.Errorf("no login is made:\n%s", sql)
	}
	for line := range strings.Lines(sql) {
		for _, m := range made {
			if strings.HasPrefix(line, "args ") && strings.Contains(line, m[1]) {
				t.Errorf("a password in a command's arguments: %s", line)
			}
		}
	}
}

// A database whose own code never lets its load end is given up on and
// named, and the ones after it load.
func TestSharedPostgresRestoreGoesOnPastAHang(t *testing.T) {
	out, sql := runAll(t, pgAllLoad, map[string]string{
		"restic": `printf 'blog|blog_owner\nmy shop|postgres\ndocs|docs_owner\n' > $D/owners; touch $D/roles.sql $D/blog.dump $D/docs.dump`,
		"psql": `case "$*" in *" owner="*-XAtq*|*-XAtq*" owner="*) echo f; exit ;; esac
case "$*" in *-f*) ;; *) echo "args $*" >> $SQL; cat >> $SQL ;; esac`,
		"pg_restore": `case "$*" in -l*) echo toc ;; *"-d blog"*) sleep 60 ;; esac`,
	})
	if got := Named(out, NotRestored); got != "blog, my?shop" || !strings.Contains(out, `gave up on "blog"`) {
		t.Errorf("not restored: %q\n%s", got, out)
	}
	if !strings.Contains(sql, "pg_terminate_backend") {
		t.Errorf("its session goes on:\n%s", sql)
	}
	noPasswordInArgs(t, sql)
}

// So is one that a lock keeps from being dumped.
func TestSharedPostgresBackupGoesOnPastAHang(t *testing.T) {
	out, _ := runAll(t, pgAllDump, map[string]string{
		"pg_dumpall": ``,
		"psql":       `case "$*" in *pg_database_size*) echo 1024 ;; *) printf 'blog|blog_owner\nmy shop|postgres\ndocs|docs_owner\n' ;; esac`,
		"pg_dump":    `case "$*" in *"-d blog"*) sleep 60 ;; esac`,
	})
	if got := Named(out, NotBackedUp); got != "blog, my?shop" || !strings.Contains(out, `gave up on "blog"`) {
		t.Errorf("not backed up: %q\n%s", got, out)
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

// A shared server that freezes once some of its databases are dumped fails
// the backup: what was dumped isn't stored as if it were all of them.
func TestSharedBackupFailsOnceItsServerFreezes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		script string
		tools  map[string]string
	}{
		"postgres": {pgAllDump, map[string]string{
			"pg_dumpall": ``,
			"psql":       `case "$*" in *"SELECT 1") exec sleep 60 ;; *datname,*) printf 'blog|a\ndocs|b\n' ;; *) echo 1024 ;; esac`,
			"pg_dump":    `case "$*" in *"-d docs") exec sleep 60 ;; esac`,
		}},
		"mysql": {mysqlAllDump, map[string]string{
			"mysql":     `case "$*" in *"SELECT 1") exec sleep 60 ;; *DATA_LENGTH*) echo 1024 ;; *) printf 'blog\ndocs\n' ;; esac`,
			"mysqldump": `case "$*" in *"--databases docs") exec sleep 60 ;; esac`,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script := strings.ReplaceAll(tc.script, "$(("+pgAllSeconds, "$((30")
			out, _, err := tryAll(t, script+"echo stored\n", tc.tools)
			if err == nil || strings.Contains(out, "stored") || Named(out, NotBackedUp) != "docs" || !strings.Contains(out, "the database server hasn't answered") {
				t.Errorf("%v\n%s", err, out)
			}
		})
	}
}
