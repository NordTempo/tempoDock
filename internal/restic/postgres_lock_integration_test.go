//go:build integration

package restic

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// lockedPostgres starts a Postgres and returns a function that runs a shell
// script in it, with the backup job's environment and script on stdin.
func lockedPostgres(t *testing.T) func(ctx context.Context, script string) (string, error) {
	t.Helper()
	name := fmt.Sprintf("dock-resticpg-%d", time.Now().UnixNano())
	if out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name, "-e", "POSTGRES_PASSWORD=pw", "postgres:17-alpine").CombinedOutput(); err != nil {
		t.Fatalf("start postgres: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", name).Run() })
	run := func(ctx context.Context, script string) (string, error) {
		args := []string{"exec", "-i"}
		for k, v := range dbEnv(Source{Kind: apitypes.BackupPostgres, Host: "127.0.0.1", Port: 5432, User: "postgres", Password: "pw", Database: "postgres"}) {
			args = append(args, "-e", k+"="+v)
		}
		cmd := exec.CommandContext(ctx, "docker", append(args, name, "sh")...)
		cmd.Stdin = strings.NewReader(script)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		return out.String(), err
	}
	for start := time.Now(); ; time.Sleep(200 * time.Millisecond) {
		out, err := run(t.Context(), "psql -qc 'SELECT 1'")
		if err == nil {
			return run
		}
		if time.Since(start) > time.Minute {
			t.Fatalf("postgres isn't up: %s", out)
		}
	}
}

// A backup that a transaction left open keeps from a lock stops, and says
// why. One that works for longer than that, or gets its lock in time, is
// never stopped.
func TestIntegrationPostgresBackupStopsAtALock(t *testing.T) {
	t.Parallel()
	inPostgres := lockedPostgres(t)
	if out, err := inPostgres(t.Context(), `psql -v ON_ERROR_STOP=1 -q <<'SQL'
CREATE TABLE notes AS SELECT n, md5(n::text) || md5((-n)::text) AS body FROM generate_series(1, 200000) n;
CREATE VIEW seen AS SELECT * FROM notes;
CREATE SEQUENCE numbers;
SQL`); err != nil {
		t.Fatalf("seed: %v: %s", err, out)
	}
	script, err := BackupScript(apitypes.BackupPostgres)
	if err != nil {
		t.Fatal(err)
	}
	body, ok := strings.CutPrefix(script, prelude)
	if !ok {
		t.Fatal("the script doesn't start with the prelude")
	}
	// backup runs the job with a limit of 3 seconds and a restic that takes
	// slow seconds before it reads the dump.
	backup := func(slow int) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		return inPostgres(ctx, `set -eu
rm -f `+pgGaveUpFile+`
restic() {
  [ "$1" = backup ] || return 0
  while [ "$1" != -- ]; do shift; done
  shift
  { "$@" || echo failed >/tmp/dumped; } | { sleep `+fmt.Sprint(slow)+`; wc -c; }
  [ ! -f /tmp/dumped ] || { rm /tmp/dumped; return 1; }
}
R=restic DOCK_TAG=dock-s1 DOCK_KEEP_DAILY=1 DOCK_KEEP_WEEKLY=1 DOCK_KEEP_MONTHLY=1
`+strings.NewReplacer("=1800", "=3", "sleep 10", "sleep 1").Replace(body))
	}
	hold := func(sql string, seconds int) (done func()) {
		t.Helper()
		ended := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			defer close(ended)
			_, _ = inPostgres(ctx, fmt.Sprintf(`{ echo "BEGIN; %s;"; sleep %d; } | psql -q`, sql, seconds))
		}()
		for start := time.Now(); ; time.Sleep(100 * time.Millisecond) {
			if out, _ := inPostgres(t.Context(), `psql -XAtqc "SELECT count(*) FROM pg_stat_activity WHERE state = 'idle in transaction'"`); strings.TrimSpace(out) == "1" {
				break
			}
			if time.Since(start) > 10*time.Second {
				t.Fatalf("no transaction holds %q", sql)
			}
		}
		return func() {
			cancel()
			_, _ = inPostgres(t.Context(), `psql -XAtqc "SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE state = 'idle in transaction'"`)
			<-ended
		}
	}
	for _, sql := range []string{"DROP SEQUENCE numbers", "ALTER VIEW seen RENAME TO gone", "LOCK TABLE notes"} {
		done := hold(sql, 60)
		out, err := backup(0)
		done()
		if err == nil || !strings.Contains(ErrorText(out), "gave up on the backup, which waited for a lock") {
			t.Errorf("%s: %v\n%s", sql, err, out)
		}
	}
	if out, err := backup(8); err != nil {
		t.Errorf("a slow backup was stopped: %v\n%s", err, out)
	}
	done := hold("LOCK TABLE notes", 2)
	out, err := backup(0)
	done()
	if err != nil {
		t.Errorf("a backup that got its lock was stopped: %v\n%s", err, out)
	}
}
