//go:build integration

package restic

import (
	"bytes"
	"context"
	"crypto/rand"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data/mysql/mysqltest"
)

// startMySQL starts a MySQL or MariaDB that takes 10 connections and ends
// one that idles for a second, and returns a function that runs a shell
// script in it with a backup job's environment. $CLIENT there is its
// client, which logs in over the socket.
func startMySQL(t *testing.T, image string) func(ctx context.Context, script string) (string, error) {
	t.Helper()
	name := "dock-resticmy-" + rand.Text()
	if out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name, "-e", "MYSQL_ROOT_PASSWORD=pw", "-e", "MYSQL_DATABASE=app", image, "--max-connections=10", "--wait-timeout=1").CombinedOutput(); err != nil {
		t.Fatalf("start %s: %v: %s", image, err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", name).Run() })
	run := func(ctx context.Context, script string) (string, error) {
		args := []string{"exec", "-i"}
		for k, v := range dbEnv(Source{Kind: apitypes.BackupMySQL, Host: "127.0.0.1", Port: 3306, Password: "pw"}) {
			args = append(args, "-e", k+"="+v)
		}
		cmd := exec.CommandContext(ctx, "docker", append(args, name, "sh")...)
		cmd.Stdin = strings.NewReader(mysqlTools + script)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		return out.String(), err
	}
	for start := time.Now(); ; time.Sleep(200 * time.Millisecond) {
		out, err := run(t.Context(), "$CLIENT $AT -e 'SELECT 1'")
		if err == nil {
			return run
		}
		if time.Since(start) > 2*time.Minute {
			t.Fatalf("%s isn't up: %s", image, out)
		}
	}
}

// A backup that another session keeps from a lock stops, and says why, also
// when what else waits for the lock takes every connection. One that works
// for longer than that, or gets its lock in time, is never stopped, and
// neither is anyone else's session.
func TestIntegrationMySQLBackupStopsAtALock(t *testing.T) {
	t.Parallel()
	for _, image := range mysqltest.Images {
		t.Run(image, func(t *testing.T) {
			t.Parallel()
			testMySQLBackupStopsAtALock(t, startMySQL(t, image))
		})
	}
}

func testMySQLBackupStopsAtALock(t *testing.T, inMySQL func(ctx context.Context, script string) (string, error)) {
	if out, err := inMySQL(t.Context(), `$CLIENT -uroot app <<'SQL'
CREATE TABLE notes (n INT AUTO_INCREMENT PRIMARY KEY, body VARCHAR(200));
INSERT INTO notes (body) VALUES (REPEAT('a', 200)), (REPEAT('b', 200)), (REPEAT('c', 200)), (REPEAT('d', 200));
INSERT INTO notes (body) SELECT a.body FROM notes a, notes b, notes c, notes d, notes e, notes f, notes g, notes h;
SQL`); err != nil {
		t.Fatalf("seed: %v: %s", err, out)
	}
	script, err := BackupScript(apitypes.BackupMySQL)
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
			out, err := inMySQL(ctx, `set -eu
restic() {
  [ "$1" = backup ] || return 0
  while [ "$1" != -- ]; do shift; done
  shift
  { "$@" || echo failed >/tmp/dumped; } | { sleep `+strconv.Itoa(slow)+`; wc -c; }
  [ ! -f /tmp/dumped ] || { rm /tmp/dumped; return 1; }
}
R=restic DOCK_TAG=dock-s1 DOCK_KEEP_DAILY=1 DOCK_KEEP_WEEKLY=1 DOCK_KEEP_MONTHLY=1
`+strings.NewReplacer("=1800", "="+strconv.Itoa(limit), "sleep 10", "sleep 2").Replace(body))
			done <- result{out, err}
		}()
		return done
	}
	until := func(what, script string) {
		t.Helper()
		for start := time.Now(); ; time.Sleep(100 * time.Millisecond) {
			out, err := inMySQL(t.Context(), script)
			if err == nil {
				return
			}
			if time.Since(start) > 20*time.Second {
				t.Fatalf("%s: %v: %s", what, err, out)
			}
		}
	}
	// sessions checks how many there are; those over the socket aren't the
	// backup's, and have no port.
	sessions := func(where, count string) string {
		return `[ "$($CLIENT -uroot -N -e "SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE ID <> CONNECTION_ID() AND ` + where + `")" ` + count + ` ]`
	}
	held := sessions("HOST = 'localhost' AND COMMAND = 'Sleep'", "= 1")
	locked := func() <-chan result {
		t.Helper()
		go func() {
			_, _ = inMySQL(t.Context(), `{ echo "SET SESSION wait_timeout = 100; LOCK TABLES notes WRITE;"; sleep 60; } | $CLIENT -uroot app`)
		}()
		until("the lock", held)
		done := backup(10, 0)
		until("the backup to wait", sessions("HOST LIKE '127.0.0.1:%' AND STATE LIKE 'Waiting for%'", "= 1"))
		return done
	}
	letGo := func() {
		t.Helper()
		until("the other sessions to end", `for id in $($CLIENT -uroot -N -e "SELECT ID FROM information_schema.PROCESSLIST WHERE HOST = 'localhost' AND ID <> CONNECTION_ID()"); do $CLIENT -uroot -e "KILL $id" || true; done
`+sessions("HOST = 'localhost' AND COMMAND <> 'Daemon'", "= 0"))
	}

	done := locked()
	until("every connection to be taken", `for i in 1 2 3 4 5 6 7 8 9 10; do $CLIENT -uroot app -e 'SELECT COUNT(*) FROM notes' >/dev/null 2>&1 & done
sleep 0.5; ! $CLIENT -uroot -e 'SELECT 1' 2>/dev/null`)
	got := <-done
	if got.err == nil || !strings.Contains(ErrorText(got.out), "gave up on the backup, which waited for a lock") {
		t.Fatalf("a backup that waits for a lock: %v\n%s", got.err, got.out)
	}
	until("the session with the lock to be left alone", held)
	letGo()
	if got := <-backup(4, 7); got.err != nil {
		t.Errorf("a slow backup was stopped: %v\n%s", got.err, got.out)
	}
	done = locked()
	letGo()
	if got := <-done; got.err != nil {
		t.Errorf("a backup that got its lock was stopped: %v\n%s", got.err, got.out)
	}
}
