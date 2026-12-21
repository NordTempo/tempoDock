package jobrun

import (
	"slices"

	"github.com/NordTempo/tempoDock/internal/core/redact"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/walarchive"
)

// secrets are the variables of a job whose values Mask masks, Dock's own
// (DOCK_*) too.
var secrets = slices.Concat([]string{
	"RESTIC_PASSWORD", "RESTIC_FROM_PASSWORD", "AWS_SECRET_ACCESS_KEY", "PGPASSWORD", "REDISCLI_AUTH", "MYSQL_PWD", restic.MongoPassword, "CLICKHOUSE_PASSWORD", restic.LibSQLToken,
}, walarchive.Secrets, restic.RemoteSecrets)

// Mask masks every secret of a job that ran with env in out, what it
// printed. Quote a job's output in an error or a log only masked.
func Mask(env map[string]string, out string) string {
	values := make([]string, 0, len(secrets))
	for _, k := range secrets {
		values = append(values, env[k])
	}
	out, _ = redact.New(values).Line(out)
	return out
}
