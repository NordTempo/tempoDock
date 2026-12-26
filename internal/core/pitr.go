package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/pitr"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/s3"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Point-in-time restore for Postgres template databases (ADR 0093). While
// it is on, the database's container archives each finished WAL segment
// with archive_command (dock-probe wal-push) to its archiver, a sidecar in
// the template's image that holds the storage keys and uploads it next to
// the backups (dock __wal serve). internal/core/pitr runs the archivers
// and base backups; restores to a time are pitr_restore.go.

// SetPITR turns a Postgres database's point-in-time restore on or off, or
// changes its window (ADR 0093, pitr.Service.Set). Operators, like
// schedules: it costs storage. Turning it on or off restarts the database
// once.
func (c *Core) SetPITR(ctx context.Context, a Actor, ref ServiceRef, req apitypes.SetPITRRequest) (apitypes.ServiceBackups, error) {
	if err := a.requirePlatform(BackupsManage, "changing point-in-time restore"); err != nil {
		return apitypes.ServiceBackups{}, err
	}
	ss, err := c.loadService(ctx, a.OrgID, ref)
	if err != nil {
		return apitypes.ServiceBackups{}, err
	}
	if err := a.checkLock(ss.envScope, "changing point-in-time restore"); err != nil {
		return apitypes.ServiceBackups{}, err
	}
	if ss.svc.ArchivedAt != nil {
		return apitypes.ServiceBackups{}, invalid("service %s is archived", ss)
	}
	if err := notShared(ss.project, "turn on point-in-time restore for"); err != nil {
		return apitypes.ServiceBackups{}, err
	}
	did, err := c.pitr.Set(ctx, ss.public(), req, pitr.Turn{
		By:    a.Name,
		Ready: func(ctx context.Context) error { return c.pitrMayTurn(ctx, ss) },
		Restart: func(ctx context.Context, off bool, turn func(), failed func(context.Context, store.Release, bool)) (bool, error) {
			return c.restartForPITR(ctx, a, ss, off, turn, failed)
		},
	})
	if err != nil {
		return apitypes.ServiceBackups{}, err
	}
	if did != "" {
		c.audit(ctx, a, "backup.pitr", &ss.project, &ss.env, ss.String(), did)
	}
	return c.serviceBackups(ctx, ss)
}

// pitrMayTurn refuses turning a database's archiving on or off while it
// deploys or its environment moves.
func (c *Core) pitrMayTurn(ctx context.Context, ss svcScope) error {
	if r, err := c.store.GetInFlightRelease(ctx, ss.svc.ID); err == nil {
		return deployInProgress(ss, r)
	} else if !store.IsNotFound(err) {
		return err
	}
	if _, err := c.store.GetOpenEnvironmentMove(ctx, ss.env.ID); err == nil {
		return conflict("%s's environment is moving, or services move out of it or into it; turn point-in-time restore on or off once the move finishes", ss)
	} else if !store.IsNotFound(err) {
		return err
	}
	return nil
}

// restartForPITR restarts a database for a turn on or off, calling turn
// once nothing else can start its container first: when its restart
// release exists, or at once when it isn't running. Nothing turns when it
// fails. onFailed, for a turn-on, settles it when the restart release
// fails once it deploys.
func (c *Core) restartForPITR(ctx context.Context, a Actor, ss svcScope, off bool, turn func(), onFailed func(context.Context, store.Release, bool)) (restarting bool, err error) {
	active, err := c.restartable(ctx, ss)
	if err != nil {
		return false, err
	}
	if ss.svc.StoppedAt != nil || ss.env.AsleepAt != nil {
		turn()
		return false, nil
	}
	queued := func() {
		if !off {
			c.pitr.SetArriving(ss.svc.ID)
		}
		turn()
	}
	if _, err := c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourceRestart, from: &active, pitrOff: off, pitrOnFailed: onFailed, queued: queued}); err != nil {
		return false, fmt.Errorf("restart %s with the new archive settings: %w", ss.svc.Name, err)
	}
	return true, nil
}

func (c *Core) addArchiving(spec *node.ContainerSpec, ss svcScope) {
	t, ok := dbtemplates.Of(ss.svc)
	if !ok || t.Database != apitypes.DatabasePostgres || !c.pitr.On(ss.svc.ID) {
		return
	}
	flags := pitr.ArchiveFlags(ss.svc.ID)
	switch {
	case len(spec.Args) > 0:
		spec.Args = append(slices.Clone(spec.Args), flags...)
	case pitr.RunsPostgres(spec.Cmd):
		var b strings.Builder
		b.WriteString(strings.TrimSpace(spec.Cmd))
		for _, f := range flags {
			b.WriteString(" '" + f + "'")
		}
		spec.Cmd = b.String()
	default:
		c.log.Warn("point-in-time restore: the start command doesn't run docker-entrypoint.sh postgres, so the database doesn't archive", "service", ss.String())
		return
	}
	if spec.Health == nil {
		spec.Health = relconfig.Config{HealthPort: t.Port, HealthKind: t.Health}.Liveness()
	}
}

// pitrNeedsBucket refuses moving the backups to storage name of kind
// (SFTP, WebDAV) while point-in-time restore is on anywhere: its WAL
// archive is written to a bucket.
func (c *Core) pitrNeedsBucket(ctx context.Context, name string, kind apitypes.StorageKind) error {
	rows, err := c.store.ListPITR(ctx)
	if err != nil {
		return err
	}
	on := 0
	for _, r := range rows {
		if r.Enabled {
			on++
		}
	}
	if on > 0 {
		return conflict("point-in-time restore is on for %d databases and keeps their WAL in an S3 bucket, and %s is a %s connection; turn it off first, or move to a bucket", on, name, storageKindName(string(kind)))
	}
	return nil
}

const maxPITRDeploys = 50

func (c *Core) dbUsers(ctx context.Context, ss svcScope, since time.Time) ([]string, []apitypes.PITRDeploy, error) {
	svcs, err := c.store.ListServices(ctx, ss.env.ID)
	if err != nil {
		return nil, nil, err
	}
	vars, err := c.store.ListVariables(ctx, ss.env.ID)
	if err != nil {
		return nil, nil, err
	}
	names := map[int64]string{}
	for _, s := range svcs {
		if s.ArchivedAt == nil && s.ID != ss.svc.ID {
			names[s.ID] = s.Name
		}
	}
	users := map[string]bool{}
	for _, v := range vars {
		if v.Value == nil || (v.ServiceID != nil && names[*v.ServiceID] == "") {
			continue
		}
		val, err := c.openValue(v.Value, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
		if err != nil || val == nil {
			continue
		}
		hit := false
		for _, m := range refRe.FindAllStringSubmatch(*val, -1) {
			hit = hit || m[1] == ss.svc.Name
		}
		switch {
		case !hit:
		case v.ServiceID == nil:
			for _, n := range names {
				users[n] = true
			}
		default:
			users[names[*v.ServiceID]] = true
		}
	}
	out := slices.AppendSeq([]string{}, maps.Keys(users))
	slices.Sort(out)
	deploys := []apitypes.PITRDeploy{}
	if len(out) == 0 {
		return out, deploys, nil
	}
	rows, err := c.store.ListEnvironmentDeploysSince(ctx, store.ListEnvironmentDeploysSinceParams{EnvironmentID: ss.env.ID, Since: &since, Lim: 4 * maxPITRDeploys})
	if err != nil {
		return nil, nil, err
	}
	for _, r := range rows {
		if users[r.Service] && r.FinishedAt != nil && len(deploys) < maxPITRDeploys {
			deploys = append(deploys, apitypes.PITRDeploy{Service: r.Service, Number: r.Number, At: *r.FinishedAt})
		}
	}
	return out, deploys, nil
}

// pitrHost is core as point-in-time restore's pitr.Host.
type pitrHost struct{ c *Core }

var _ pitr.Host = pitrHost{}

func (h pitrHost) Runtime(serverID int64) (node.Runtime, error) { return h.c.runtimeFor(serverID) }

func (h pitrHost) NodeErr(serverID int64, err error) error { return h.c.nodeErr(serverID, err) }

func (h pitrHost) Settings(ctx context.Context) (store.BackupSetting, error) {
	return h.c.backupSettings(ctx)
}

func (h pitrHost) Repo(ctx context.Context, set store.BackupSetting) (restic.Repo, error) {
	return h.c.repoOf(ctx, set)
}

func (h pitrHost) Bucket(ctx context.Context, storageID int64) (s3.Bucket, error) {
	conn, err := h.c.storageByID(ctx, storageID)
	if err != nil {
		return s3.Bucket{}, err
	}
	return h.c.bucketOf(conn)
}

func (h pitrHost) Service(ctx context.Context, id int64) (scope.Service, error) {
	ss, err := h.c.scopeOf(ctx, id)
	return ss.public(), err
}

func (h pitrHost) Claim(ctx context.Context, svc scope.Service) error {
	return h.c.claimBackup(ctx, privateScope(svc))
}

func (h pitrHost) Postgres(ctx context.Context, svc scope.Service) (restic.Source, error) {
	return h.c.postgresSource(ctx, privateScope(svc))
}

func (h pitrHost) Users(ctx context.Context, svc scope.Service, since time.Time) ([]string, []apitypes.PITRDeploy, error) {
	return h.c.dbUsers(ctx, privateScope(svc), since)
}

func (h pitrHost) BackupAlert(ctx context.Context, svc scope.Service, id int64, failure error) {
	h.c.backupAlert(ctx, privateScope(svc), id, failure)
}

func (h pitrHost) Audit(ctx context.Context, action string, svc scope.Service, summary string) {
	h.c.audit(ctx, System, action, &svc.Project, &svc.Env, svc.String(), summary)
}
