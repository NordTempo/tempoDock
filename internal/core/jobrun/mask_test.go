package jobrun

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/redact"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/s3"
	"github.com/NordTempo/tempoDock/internal/walarchive"
)

// Every secret a job is given is masked in what it printed, those in Dock's
// own variables too.
func TestMaskMasksEverySecret(t *testing.T) {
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
			} else if got := Mask(map[string]string{k: v}, "login "+v+" failed"); got != "login "+redact.Mask+" failed" {
				t.Errorf("%s isn't masked: %q", k, got)
			}
		}
	}
}
