//go:build integration

package dbimport

import (
	"bytes"
	"crypto/rand"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A dump PostgreSQL refuses says why to who imports it, and its rows stay
// out of the server's log. An owner that isn't a superuser, who can't keep
// them out, imports all the same.
func TestRefusedPostgresDump(t *testing.T) {
	name := "dock-importtest-" + rand.Text()
	docker := func(stdin string, args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "docker", args...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := docker("", "run", "-d", "--rm", "--name", name, "-e", "POSTGRES_PASSWORD=pw", "-e", "POSTGRES_DB=app", "postgres:17-alpine"); err != nil {
		t.Fatalf("start postgres: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", name).Run() })
	for start := time.Now(); ; time.Sleep(200 * time.Millisecond) {
		out, err := docker("", "exec", name, "pg_isready", "-q", "-h", "127.0.0.1", "-d", "app")
		if err == nil {
			break
		}
		if time.Since(start) > time.Minute {
			t.Fatalf("postgres isn't up: %s", out)
		}
	}
	psql := func(sql string) {
		t.Helper()
		if out, err := docker(sql, "exec", "-i", name, "psql", "-XqU", "postgres", "-v", "ON_ERROR_STOP=1", "app"); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	load := func(dump, user string) (string, error) {
		t.Helper()
		d, err := Open(strings.NewReader(dump), apitypes.BackupPostgres)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		var in bytes.Buffer
		if _, err := d.WriteTo(&in); err != nil {
			t.Fatal(err)
		}
		args := []string{"exec", "-i"}
		for k, v := range d.Env(Target{Host: "127.0.0.1", Port: 5432, User: user, Password: "pw", Database: "app", New: user != "postgres"}) {
			args = append(args, "-e", k+"="+v)
		}
		return docker(in.String(), append(args, name, "sh", "-c", d.Script())...)
	}

	// The custom dump's rows are refused in any database but the one it is of.
	psql(`CREATE DATABASE source; CREATE ROLE plain LOGIN PASSWORD 'pw'; ALTER DATABASE app OWNER TO plain;
\connect source
CREATE TABLE people (name text CHECK (current_database() = 'source'));
INSERT INTO people VALUES ('kept-out');`)
	custom, err := exec.CommandContext(t.Context(), "docker", "exec", name, "pg_dump", "-U", "postgres", "-Fc", "source").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, dump, want string }{
		{"COPY", "CREATE TABLE people (age int);\nCOPY people (age) FROM stdin;\nkept-out\n\\.\n", "invalid input syntax for type integer"},
		{"INSERT", "CREATE TABLE people (name text, age int NOT NULL);\nINSERT INTO people VALUES ('kept-out', NULL);\n", "violates not-null constraint"},
		{"custom", string(custom), "violates check constraint"},
		{"ended", `CREATE TABLE people (name text);
CREATE FUNCTION stop() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN PERFORM pg_terminate_backend(pg_backend_pid()); RETURN NEW; END';
CREATE TRIGGER stop BEFORE INSERT ON people FOR EACH ROW EXECUTE FUNCTION stop();
COPY people (name) FROM stdin;
kept-out
\.
`, "terminating connection"},
	} {
		if out, err := load(tc.dump, "postgres"); err == nil || !strings.Contains(out, tc.want) {
			t.Errorf("%s: %v: %s, want %q", tc.name, err, out, tc.want)
		}
	}
	psql(`DO $$ BEGIN RAISE LOG 'all logged'; END $$`)
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		logged, err := docker("", "logs", name)
		if err != nil || time.Since(start) > 20*time.Second {
			t.Fatalf("read the server's log: %v: %s", err, logged)
		}
		if !strings.Contains(logged, "all logged") {
			continue
		}
		for line := range strings.Lines(logged) {
			if strings.Contains(line, "kept-out") {
				t.Errorf("the server's log has a refused row: %s", line)
			}
		}
		break
	}

	if out, err := load("CREATE TABLE people (name text);\nCOPY people (name) FROM stdin;\nada\n\\.\n", "plain"); err != nil {
		t.Errorf("import as an owner that isn't a superuser: %v: %s", err, out)
	}
}
