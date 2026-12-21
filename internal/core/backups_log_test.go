package core

import (
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/redact"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/s3"
	"github.com/NordTempo/tempoDock/internal/walarchive"
)

// Every secret a job is given is masked in what it printed, those in Dock's
// own variables too.
func TestMaskJobMasksEverySecret(t *testing.T) {
	s3Repo := restic.Repo{URL: "s3:https://s3.example/b", AccessKeyID: "id", SecretAccessKey: "s3-secret", Password: "repo-password"}
	remote := func(kind apitypes.StorageKind) restic.Repo {
		return restic.Remote{Kind: kind, Address: "nas:22", Password: "remote-password", PrivateKey: "remote-key"}.Repo("remote-repo-password")
	}
	sftp, webdav := remote(apitypes.StorageSFTP), remote(apitypes.StorageWebDAV)
	db := func(kind apitypes.BackupKind) map[string]string {
		return restic.RestoreEnv("", restic.Source{Kind: kind, Password: "db-password"}, restic.Repo{})
	}
	for _, job := range []struct {
		env     map[string]string
		secrets []string
	}{
		{restic.CopyEnv(sftp, s3Repo), []string{"RESTIC_PASSWORD", "RESTIC_FROM_PASSWORD", "AWS_SECRET_ACCESS_KEY", "RCLONE_CONFIG_DOCKFROM_PASS", "RCLONE_CONFIG_DOCKFROM_KEY_PEM"}},
		{sftp.Env(), []string{"RESTIC_PASSWORD", "RCLONE_CONFIG_DOCK_PASS", "RCLONE_CONFIG_DOCK_KEY_PEM"}},
		{webdav.Env(), []string{"RESTIC_PASSWORD", "RCLONE_CONFIG_DOCK_PASS"}},
		{walarchive.Config{Bucket: s3.Bucket{SecretAccessKey: "s3-secret"}, Key: []byte("wal-key")}.Env(nil), []string{"DOCK_WAL_SECRET_ACCESS_KEY", "DOCK_WAL_KEY"}},
		{db(apitypes.BackupPostgres), []string{"PGPASSWORD"}},
		{db(apitypes.BackupRedis), []string{"REDISCLI_AUTH"}},
		{db(apitypes.BackupMySQL), []string{"MYSQL_PWD"}},
		{db(apitypes.BackupMongoDB), []string{restic.MongoPassword}},
		{db(apitypes.BackupClickHouse), []string{"CLICKHOUSE_PASSWORD"}},
		{db(apitypes.BackupLibSQL), []string{restic.LibSQLToken}},
	} {
		for _, k := range job.secrets {
			v := job.env[k]
			if v == "" {
				t.Errorf("the job was given no %s", k)
			} else if got := maskJob(map[string]string{k: v}, "login "+v+" failed"); got != "login "+redact.Mask+" failed" {
				t.Errorf("%s isn't masked: %q", k, got)
			}
		}
	}
}

// A secret cut in half by the end tail keeps isn't shown: what is left of it
// can't be masked.
func TestTailDropsACutLine(t *testing.T) {
	var out tail
	_, _ = out.Write([]byte("password hunter2hunter2\n" + strings.Repeat("x", 4078) + "\nrefused"))
	if got := out.String(); strings.Contains(got, "hunter2") || !strings.HasSuffix(got, "\nrefused") {
		t.Fatalf("tail = %.40q...", got)
	}
}

// A finished run keeps its job's output for View log, with the
// repository's and database's secrets masked, for deploy access only and
// for the service's newest runs.
func TestBackupLog(t *testing.T) {
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	fail := true
	h.rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if !strings.Contains(spec.Name, "_backup") {
			return node.JobResult{}, nil // restic install
		}
		if fail {
			out := "connecting as " + spec.Env["PGPASSWORD"] + "\nrepository password " + spec.Env["RESTIC_PASSWORD"] + "\nFatal: unable to open repository with " + spec.Env["RESTIC_PASSWORD"] + "\n"
			return node.JobResult{ExitCode: 1, Output: out}, nil
		}
		return node.JobResult{Output: resticOutput("eeee5555eeee", 10, "eeee5555eeee")}, nil
	})
	failed := h.runBackup(db)
	if failed.Status != apitypes.BackupFailed {
		t.Fatalf("run = %+v", failed)
	}
	log, err := h.c.BackupLog(h.ctx, testSystem, db, failed.ID)
	if err != nil {
		t.Fatal(err)
	}
	pw := h.revealed(db)["POSTGRES_PASSWORD"]
	if !strings.Contains(log.Output, "Fatal: unable to open repository") || strings.Contains(log.Output, pw) || strings.Count(log.Output, redact.Mask) != 3 {
		t.Fatalf("log = %q; want the output with both secrets masked", log.Output)
	}
	// Read access is enough to see the run's error.
	if !strings.HasSuffix(failed.Error, "unable to open repository with "+redact.Mask) {
		t.Fatalf("error = %q; want its secret masked", failed.Error)
	}
	if _, err := h.c.BackupLog(h.ctx, h.user("viewer@x", apitypes.ScopeRead), db, failed.ID); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("a reader reading a log: %v", err)
	}
	other := h.templateDB("other", apitypes.TemplatePostgres)
	if _, err := h.c.BackupLog(h.ctx, testSystem, other, failed.ID); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("another service's run: %v", err)
	}

	fail = false
	var last apitypes.BackupRun
	for range backupLogRuns {
		last = h.runBackup(db)
	}
	if log, _ := h.c.BackupLog(h.ctx, testSystem, db, last.ID); !strings.Contains(log.Output, "eeee5555eeee") {
		t.Fatalf("newest log = %q", log.Output)
	}
	if log, err := h.c.BackupLog(h.ctx, testSystem, db, failed.ID); err != nil || log.Output != "" {
		t.Fatalf("a log older than the newest %d = %q, %v; want none kept", backupLogRuns, log.Output, err)
	}
}

// A backup in another repository than the current one says so before the
// click (BackupRun.NotRestorable) and in the restore's error, naming both;
// a local one restores however it was recorded.
func TestBackupRestorableHere(t *testing.T) {
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.rt.OnJob(func(node.JobSpec) (node.JobResult, error) {
		return node.JobResult{Output: resticOutput("ffff6666ffff", 10, "ffff6666ffff")}, nil
	})
	run := h.runBackup(db)
	b, _ := h.c.ServiceBackups(h.ctx, testSystem, db)
	if b.Runs[0].NotRestorable != "" {
		t.Fatalf("a local backup is not restorable: %s", b.Runs[0].NotRestorable)
	}
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE backups SET repository = 'local' WHERE id = ?", run.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := h.c.ServiceBackups(h.ctx, testSystem, db); b.Runs[0].NotRestorable != "" {
		t.Fatalf("a backup recorded as local is not restorable: %s", b.Runs[0].NotRestorable)
	}

	const elsewhere = "s3:https://s3.example.com/old-bucket/dock-backups"
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE backups SET repository = ? WHERE id = ?", elsewhere, run.ID); err != nil {
		t.Fatal(err)
	}
	b, _ = h.c.ServiceBackups(h.ctx, testSystem, db)
	if why := b.Runs[0].NotRestorable; !strings.Contains(why, elsewhere) || !strings.Contains(why, "local repository") {
		t.Fatalf("not restorable = %q; want both repositories named", why)
	}
	_, err := h.c.RestoreBackup(h.ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: "ffff6666"})
	if CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), elsewhere) || !strings.Contains(err.Error(), "local repository") {
		t.Fatalf("restoring from another repository: %v", err)
	}
}

// A restore that succeeds prints nothing, so no log is kept: its log
// says it succeeded instead of reading as a job that never ran.
func TestBackupLogOfASilentRestoreSaysItSucceeded(t *testing.T) {
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	snap := "dddd4444dddd4444"
	h.rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if strings.Contains(spec.Name, "_restore") {
			return node.JobResult{}, nil // pg_restore is silent
		}
		return node.JobResult{Output: resticOutput(snap, 100, snap)}, nil
	})
	h.runBackup(db)
	res, err := h.c.RestoreBackup(h.ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if done := h.waitRun(db, res.Restore.ID); done.Status != apitypes.BackupSucceeded {
		t.Fatalf("restore = %+v", done)
	}
	log, err := h.c.BackupLog(h.ctx, testSystem, db, res.Restore.ID)
	if err != nil || !strings.Contains(log.Output, "The restore succeeded") {
		t.Fatalf("log = %q, %v; want it to say the restore succeeded", log.Output, err)
	}
}
