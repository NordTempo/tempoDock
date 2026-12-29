//go:build integration

package restic

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A row PostgreSQL refuses as a backup is restored stays out of the
// server's log, whoever the database belongs to, and the restore says why
// it failed.
func TestIntegrationRefusedPostgresRestore(t *testing.T) {
	t.Parallel()
	script, err := RestoreScript(apitypes.BackupPostgres, "")
	if err != nil {
		t.Fatal(err)
	}
	body, ok := strings.CutPrefix(script, prelude)
	if !ok {
		t.Fatal("the script doesn't start with the prelude")
	}
	for _, tc := range []struct {
		name, snapshot string
		refused        int
	}{
		{"a database", `mv source.dump .` + PostgresFile, 1},
		{"a shared server", `cp source.dump own.dump; mv source.dump theirs.dump
printf 'own|postgres\ntheirs|plain\n' > ` + pgAllOwners + `; echo 'CREATE ROLE plain;' > ` + pgAllRoles, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			server, inPostgres := startPostgres(t)
			// Its rows are refused in any database but the one it is of.
			if out, err := inPostgres(ctx, `set -e
psql -Xqc "CREATE DATABASE source"
psql -Xq source <<'SQL'
CREATE TABLE people (name text CHECK (current_database() = 'source'));
INSERT INTO people VALUES ('kept-out');
SQL
mkdir /tmp/snapshot && cd /tmp/snapshot
pg_dump -Fc source > source.dump
`+tc.snapshot); err != nil {
				t.Fatalf("seed: %v: %s", err, out)
			}
			out, err := inPostgres(ctx, `set -eu
restic() {
  case "$1" in
  ls) ls -d /tmp/snapshot/* ;;
  dump) cat /tmp/snapshot/`+PostgresFile+` ;;
  restore) cp /tmp/snapshot/* "`+pgAllDir+`" ;;
  esac
}
R=restic DOCK_SNAPSHOT=aaaa
`+body)
			if err == nil || strings.Count(out, "violates check constraint") != tc.refused {
				t.Errorf("restore: %v: %s", err, out)
			}
			if out, err := inPostgres(ctx, `psql -XqAtc "DO \$\$ BEGIN RAISE LOG 'all logged'; END \$\$"`); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			for {
				logged, err := exec.CommandContext(ctx, "docker", "logs", server).CombinedOutput()
				if err != nil {
					t.Fatalf("read the server's log: %v: %s", err, logged)
				}
				if !strings.Contains(string(logged), "all logged") {
					time.Sleep(50 * time.Millisecond)
					continue
				}
				for line := range strings.Lines(string(logged)) {
					if strings.Contains(line, "kept-out") {
						t.Errorf("the server's log has a refused row: %s", line)
					}
				}
				return
			}
		})
	}
}
