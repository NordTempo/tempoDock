//go:build integration

package restic

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A backup of a database whose server froze, before or during the dump,
// fails and says why, also when a shared server's databases are dumped one
// by one. One that takes longer than the limit finishes, also when the
// server froze for a shorter time.
func TestIntegrationBackupStopsAtAFrozenServer(t *testing.T) {
	t.Parallel()
	const gaveUp = "the database server hasn't answered"
	postgres := Source{Kind: apitypes.BackupPostgres, Host: "db", Port: 5432, User: "postgres", Password: "pw", Database: "postgres"}
	mysql := Source{Kind: apitypes.BackupMySQL, Host: "db", Port: 3306, Password: "pw"}
	for _, tc := range []struct {
		image, env, seed string
		src              Source
	}{
		{"postgres:17-alpine", "POSTGRES_PASSWORD=pw", `psql -v ON_ERROR_STOP=1 -qc "CREATE TABLE notes AS SELECT n, repeat(md5(n::text), 6) AS body FROM generate_series(1, 200000) n"`, postgres},
		{"mysql:8.4", "MYSQL_ROOT_PASSWORD=pw", mysqlTools + `$CLIENT $AT -e "CREATE DATABASE app; CREATE TABLE app.notes (n INT AUTO_INCREMENT PRIMARY KEY, body VARCHAR(200));
INSERT INTO app.notes (body) VALUES (REPEAT('a', 200)), (REPEAT('b', 200)), (REPEAT('c', 200)), (REPEAT('d', 200));
INSERT INTO app.notes (body) SELECT a.body FROM app.notes a, app.notes b, app.notes c, app.notes d, app.notes e, app.notes f, app.notes g, app.notes h;
INSERT INTO app.notes (body) SELECT body FROM app.notes"`, mysql},
	} {
		t.Run(string(tc.src.Kind), func(t *testing.T) {
			t.Parallel()
			docker := func(args ...string) (string, error) {
				out, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput()
				return strings.TrimSpace(string(out)), err
			}
			must := func(args ...string) string {
				t.Helper()
				out, err := docker(args...)
				if err != nil {
					t.Fatalf("docker %s: %v: %s", args[0], err, out)
				}
				return out
			}
			name := fmt.Sprintf("dock-resticfz-%d", time.Now().UnixNano())
			must("network", "create", name)
			t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", name).Run() })
			server := must("run", "-d", "--network", name, "--network-alias", "db", "-e", tc.env, tc.image)
			t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", server).Run() })

			// job starts script in a container of its own, as a backup's
			// runs, and returns its ID.
			job := func(script string) string {
				t.Helper()
				args := []string{"run", "-d", "--network", name, "--entrypoint", "sh"}
				for k, v := range dbEnv(tc.src) {
					args = append(args, "-e", k+"="+v)
				}
				id := must(append(args, tc.image, "-c", script)...)
				t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", id).Run() })
				return id
			}
			// ended waits for a job, and answers its exit code and output.
			ended := func(id string) (string, string) {
				t.Helper()
				for start := time.Now(); must("inspect", "-f", "{{.State.Running}}", id) == "true"; time.Sleep(200 * time.Millisecond) {
					if time.Since(start) > 45*time.Second {
						return "still running", must("logs", id)
					}
				}
				return must("inspect", "-f", "{{.State.ExitCode}}", id), must("logs", id)
			}
			for start := time.Now(); ; time.Sleep(200 * time.Millisecond) {
				code, out := ended(job(tc.seed))
				if code == "0" {
					break
				}
				if time.Since(start) > 2*time.Minute {
					t.Fatalf("seed: %s", out)
				}
			}

			one, err := BackupScript(tc.src.Kind)
			if err != nil {
				t.Fatal(err)
			}
			// backup starts a backup with a limit of 6 seconds and a restic
			// that takes 12 before it reads the dump.
			backup := func(script string) string {
				t.Helper()
				body, ok := strings.CutPrefix(script, prelude)
				if !ok {
					t.Fatal("the script doesn't start with the prelude")
				}
				return job(`set -eu
restic() {
  [ "$1" = backup ] || return 0
  case "$*" in *" -- "*) ;; *) return 0 ;; esac
  while [ "$1" != -- ]; do shift; done
  shift
  { "$@" || echo failed >/tmp/failed; } | { sleep 12; wc -c; }
  [ ! -f /tmp/failed ]
}
R=restic DOCK_TAG=dock-s1 DOCK_KEEP_DAILY=1 DOCK_KEEP_WEEKLY=1 DOCK_KEEP_MONTHLY=1
` + strings.NewReplacer("limit=600", "limit=6", "sleep 30", "sleep 1", "-s KILL 30 ", "-s KILL 2 ").Replace(body))
			}
			stops := func(what, id string) {
				t.Helper()
				if code, out := ended(id); code == "0" || code == "still running" || !strings.Contains(ErrorText(out), gaveUp) {
					t.Errorf("%s: %s\n%s", what, code, out)
				}
			}

			slow := backup(one)
			time.Sleep(4 * time.Second)
			must("pause", server)
			time.Sleep(3 * time.Second)
			must("unpause", server)
			if code, out := ended(slow); code != "0" || strings.Contains(out, gaveUp) {
				t.Errorf("a slow backup, whose server froze for a moment: %s\n%s", code, out)
			}

			during := backup(one)
			time.Sleep(4 * time.Second)
			must("pause", server)
			before, all := backup(one), backup(BackupAllScript(tc.src.Kind))
			stops("frozen during the dump", during)
			stops("frozen before it", before)
			stops("a shared server, frozen", all)
		})
	}
}
