//go:build integration

package restic

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// startPostgres starts a Postgres that takes 10 connections, and returns its
// container and a function that runs a shell script in it with a backup job's environment.
// It has an init, as Postgres restarts when a process it inherits is killed.
func startPostgres(t *testing.T) (container string, run func(ctx context.Context, script string) (string, error)) {
	t.Helper()
	name := fmt.Sprintf("dock-resticpg-%d", time.Now().UnixNano())
	if out, err := exec.Command("docker", "run", "-d", "--rm", "--init", "--name", name, "-e", "POSTGRES_PASSWORD=pw", "postgres:17-alpine", "postgres", "-c", "max_connections=10").CombinedOutput(); err != nil {
		t.Fatalf("start postgres: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", name).Run() })
	run = func(ctx context.Context, script string) (string, error) {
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
			return name, run
		}
		if time.Since(start) > time.Minute {
			t.Fatalf("postgres isn't up: %s", out)
		}
	}
}

// A backup that a transaction left open keeps from a lock stops, and says
// why, also when what else waits for the lock takes every connection. One
// that works for longer than that, or gets its lock in time, is never
// stopped.
func TestIntegrationPostgresBackupStopsAtALock(t *testing.T) {
	t.Parallel()
	_, inPostgres := startPostgres(t)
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
	type result struct {
		out string
		err error
	}
	// backup runs the job with a limit of limit seconds and a restic that
	// takes slow seconds before it reads the dump.
	backup := func(limit, slow int) <-chan result {
		done := make(chan result, 1)
		go func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			out, err := inPostgres(ctx, `set -eu
restic() {
  [ "$1" = backup ] || return 0
  while [ "$1" != -- ]; do shift; done
  shift
  { "$@" || echo failed >/tmp/dumped; } | { sleep `+strconv.Itoa(slow)+`; wc -c; }
  [ ! -f /tmp/dumped ] || { rm /tmp/dumped; return 1; }
}
R=restic DOCK_TAG=dock-s1 DOCK_KEEP_DAILY=1 DOCK_KEEP_WEEKLY=1 DOCK_KEEP_MONTHLY=1
`+strings.NewReplacer("=1800", "="+strconv.Itoa(limit), "sleep 10", "sleep 1").Replace(body))
			done <- result{out, err}
		}()
		return done
	}
	until := func(what, script string) {
		t.Helper()
		for start := time.Now(); ; time.Sleep(100 * time.Millisecond) {
			out, err := inPostgres(t.Context(), script)
			if err == nil {
				return
			}
			if time.Since(start) > 20*time.Second {
				t.Fatalf("%s: %v: %s", what, err, out)
			}
		}
	}
	const idle = `[ "$(psql -XAtqc "SELECT count(*) FROM pg_stat_activity WHERE state = 'idle in transaction'")" = 1 ]`
	// locked starts a backup that waits for what sql locks; letGo ends every
	// session that isn't the backup's.
	locked := func(sql string, limit int) <-chan result {
		t.Helper()
		go func() {
			_, _ = inPostgres(t.Context(), `{ echo "BEGIN; `+sql+`;"; sleep 60; } | psql -q -v held=1`)
		}()
		until(sql, idle)
		done := backup(limit, 0)
		until("the backup to wait", `[ "$(psql -XAtqc "SELECT count(*) FROM pg_stat_activity WHERE application_name = 'dock-backup' AND wait_event_type = 'Lock'")" = 1 ]`)
		return done
	}
	letGo := func() {
		t.Helper()
		_, _ = inPostgres(t.Context(), "pkill -f held=1")
		until("the other sessions to end", `[ "$(psql -XAtqc "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE application_name = 'psql' AND (state = 'idle in transaction' OR query LIKE '%pg_sleep(60)')")" = 0 ]`)
	}

	for _, sql := range []string{"DROP SEQUENCE numbers", "ALTER VIEW seen RENAME TO gone", "LOCK TABLE notes"} {
		limit := 4
		if sql == "LOCK TABLE notes" {
			limit = 10 // time to take every connection
		}
		done := locked(sql, limit)
		if sql == "LOCK TABLE notes" {
			until("every connection to be taken", `for i in 1 2 3 4 5 6 7 8 9 10; do psql -q -v held=1 -c 'SELECT 1 FROM pg_sleep(60)' >/dev/null 2>&1 & done; sleep 0.5; ! psql -qc 'SELECT 1' 2>/dev/null`)
		}
		got := <-done
		if sql != "LOCK TABLE notes" {
			until("the other transaction to be left alone", idle)
		}
		letGo()
		if got.err == nil || !strings.Contains(ErrorText(got.out), "gave up on the backup, which waited for a lock") {
			t.Errorf("%s: %v\n%s", sql, got.err, got.out)
		}
	}
	if got := <-backup(4, 7); got.err != nil {
		t.Errorf("a slow backup was stopped: %v\n%s", got.err, got.out)
	}
	done := locked("LOCK TABLE notes", 10)
	letGo()
	if got := <-done; got.err != nil {
		t.Errorf("a backup that got its lock was stopped: %v\n%s", got.err, got.out)
	}
}
