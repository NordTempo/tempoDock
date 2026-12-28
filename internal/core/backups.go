package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/restore"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Backups (ADR 0019): every stateful service is backed up daily with
// restic, template databases with their own tool. A backup is a job
// container on the service's server (node.Containers.RunJob); its row in
// the backups table is the record. internal/core/backupsched decides
// when, backups_restore.go restores into new services, backups_restore_volume.go
// volume backups in place.

const volumeBackupWarning = "File-level backup of a running service's volumes: files a database is writing can be inconsistent. Database templates back up with the database's own tool. A backup restores in place: the service stops, a snapshot keeps what its volumes hold, and they are replaced."

const serviceBackupRuns = 50

type backupState struct {
	started time.Time
}

func newBackupState() backupState {
	return backupState{started: now()}
}

func (c *Core) claimWhere(ctx context.Context, ss svcScope, wait time.Duration, busy error, what string) error {
	if !c.claims.Within(ctx, ss.svc.ID, wait) {
		return busy
	}
	err := c.notMoving(ctx, ss.envScope, what)
	if err == nil {
		var env store.Environment
		if env, err = c.store.GetEnvironment(ctx, ss.env.ID); err == nil && env.ServerID != ss.env.ServerID {
			err = conflict("%s moved to another server meanwhile; %s again", ss.envScope, what)
		}
	}
	if err == nil {
		var svc store.Service
		if svc, err = c.store.GetService(ctx, ss.svc.ID); err == nil && svc.EnvironmentID != ss.env.ID {
			err = conflict("%s moved to another project meanwhile; %s again", ss, what)
		} else if err == nil && svc.Name != ss.svc.Name {
			err = conflict("%s was renamed to %s meanwhile; %s again", ss, svc.Name, what)
		}
	}
	if err != nil {
		c.claims.Release(ss.svc.ID)
		return err
	}
	return nil
}

func (c *Core) backupSettings(ctx context.Context) (store.BackupSetting, error) {
	s, err := c.store.GetBackupSettings(ctx)
	if store.IsNotFound(err) {
		return store.BackupSetting{ID: 1, KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6, Hour: 3, Verify: true}, nil
	}
	if err != nil || s.StorageID == nil {
		return s, err
	}
	conn, err := c.storageByID(ctx, *s.StorageID)
	if err != nil {
		return s, err
	}
	s.Repository = storageSpec{Kind: apitypes.StorageKind(conn.Kind), Endpoint: conn.Endpoint, Bucket: conn.Bucket, User: conn.Username}.repoURL(s.StoragePath)
	return s, nil
}

type s3Credentials struct {
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	Region          string `json:"region,omitempty"`
}

func (c *Core) repoOf(ctx context.Context, s store.BackupSetting) (restic.Repo, error) {
	if s.Password == nil {
		sealed, err := c.box.Seal([]byte(newPassword()), backupPasswordAAD)
		if err != nil {
			return restic.Repo{}, err
		}
		if err := c.store.CreateBackupPassword(ctx, store.CreateBackupPasswordParams{Password: sealed, UpdatedAt: now()}); err != nil {
			return restic.Repo{}, err
		}
		stored, err := c.store.GetBackupSettings(ctx)
		if err != nil {
			return restic.Repo{}, err
		}
		s.Password = stored.Password
	}
	pw, err := c.box.Open(s.Password, backupPasswordAAD)
	if err != nil {
		return restic.Repo{}, fmt.Errorf("open the backup password: %w", err)
	}
	repo := restic.Repo{URL: s.Repository, Password: string(pw)}
	if s.StorageID != nil {
		conn, err := c.storageByID(ctx, *s.StorageID)
		if err != nil {
			return restic.Repo{}, err
		}
		spec, err := c.specOf(conn)
		if err != nil {
			return restic.Repo{}, err
		}
		return spec.repo(s.StoragePath, repo.Password), nil
	}
	if s.Credentials != nil {
		b, err := c.box.Open(s.Credentials, backupKeysAAD)
		if err != nil {
			return restic.Repo{}, fmt.Errorf("open the backup credentials: %w", err)
		}
		var cr s3Credentials
		if err := json.Unmarshal(b, &cr); err != nil {
			return restic.Repo{}, err
		}
		repo.AccessKeyID, repo.SecretAccessKey, repo.Region = cr.AccessKeyID, cr.SecretAccessKey, cr.Region
	}
	return repo, nil
}

func upsertParams(s store.BackupSetting) store.UpsertBackupSettingsParams {
	if s.StorageID != nil {
		s.Repository, s.Credentials = "", nil
	}
	return store.UpsertBackupSettingsParams{
		Repository: s.Repository, Credentials: s.Credentials, Password: s.Password,
		KeepDaily: s.KeepDaily, KeepWeekly: s.KeepWeekly, KeepMonthly: s.KeepMonthly, Hour: s.Hour,
		UpdatedAt: s.UpdatedAt, UpdatedBy: s.UpdatedBy, StorageID: s.StorageID, StoragePath: s.StoragePath,
	}
}

// GetBackupSettings returns the platform's backup settings, to operators
// and to anyone who can read in an org. reveal adds the repository
// password (operators only).
func (c *Core) GetBackupSettings(ctx context.Context, a Actor, reveal bool) (apitypes.BackupSettings, error) {
	if err := a.require(apitypes.ScopeRead, "reading backup settings"); err != nil && !a.Operator {
		return apitypes.BackupSettings{}, err
	}
	if reveal {
		if err := a.requirePlatform(BackupsManage, "revealing the backup password"); err != nil {
			return apitypes.BackupSettings{}, err
		}
		if err := a.requireRecent("revealing the backup password"); err != nil {
			return apitypes.BackupSettings{}, err
		}
	}
	move := c.backupMove.Status()
	s, err := c.backupSettings(ctx)
	if err != nil {
		return apitypes.BackupSettings{}, err
	}
	out := c.toBackupSettings(s)
	if out.ControlPlane, err = c.controlPlaneBackups(ctx); err != nil {
		return out, err
	}
	if err := c.withBackupStorage(ctx, a, &out, s, move); err != nil {
		return out, err
	}
	if err := c.withBackupChecks(ctx, a, &out, s); err != nil {
		return out, err
	}
	if reveal {
		repo, err := c.repoOf(ctx, s)
		if err != nil {
			return out, err
		}
		out.Password = repo.Password
		if s.Password == nil {
			c.audit(ctx, a.platform(), "backup.configure", nil, nil, "backups", "generated the backup repository password")
		}
	}
	return out, nil
}

func localZone() string {
	if name := time.Local.String(); name != "Local" {
		return name
	}
	name, _ := time.Now().Zone()
	return name
}

func (c *Core) toBackupSettings(s store.BackupSetting) apitypes.BackupSettings {
	out := apitypes.BackupSettings{
		Repository: s.Repository, OffBox: s.Repository != "", HasCredentials: s.Credentials != nil || s.StorageID != nil,
		Repositories: []apitypes.BackupRepository{}, Verify: s.Verify, Checks: []apitypes.BackupCheck{},
		KeepDaily: int(s.KeepDaily), KeepWeekly: int(s.KeepWeekly), KeepMonthly: int(s.KeepMonthly),
		Hour: int(s.Hour), TimeZone: localZone(), ResticImage: c.cfg.Backup.ResticImage, UpdatedBy: s.UpdatedBy,
	}
	if !s.UpdatedAt.IsZero() {
		out.UpdatedAt = &s.UpdatedAt
	}
	return out
}

func (c *Core) withBackupStorage(ctx context.Context, a Actor, out *apitypes.BackupSettings, s store.BackupSetting, move *apitypes.BackupMove) error {
	if s.StorageID != nil {
		conn, err := c.storageByID(ctx, *s.StorageID)
		if err != nil {
			return err
		}
		out.Storage, out.Path = conn.Name, s.StoragePath
	}
	if !a.Operator {
		return nil
	}
	repos, err := c.backupRepositories(ctx, s.Repository)
	if err != nil {
		return err
	}
	out.Repositories, out.Move = repos, move
	return nil
}

// ConfigureBackups changes the platform's backup settings (operators). The
// answer carries the repository password when this call generated it:
// without it, an off-box repository can't be read after losing the server.
func (c *Core) ConfigureBackups(ctx context.Context, a Actor, req apitypes.ConfigureBackupRequest) (apitypes.BackupSettings, error) {
	if err := a.requirePlatform(BackupsManage, "configuring backups"); err != nil {
		return apitypes.BackupSettings{}, err
	}
	s, err := c.backupSettings(ctx)
	if err != nil {
		return apitypes.BackupSettings{}, err
	}
	var changed []string
	if req.Repository != nil || req.AccessKeyID != nil || req.SecretAccessKey != nil || req.Region != nil {
		return apitypes.BackupSettings{}, invalid("buckets are storage connections now: add one with `dock storage add` (or the Storage page), then move the backups there with `dock backup move --storage <name>`")
	}
	for _, f := range []struct {
		name     string
		v        *int
		dst      *int64
		min, max int
	}{
		{"keep_daily", req.KeepDaily, &s.KeepDaily, 1, 365},
		{"keep_weekly", req.KeepWeekly, &s.KeepWeekly, 0, 520},
		{"keep_monthly", req.KeepMonthly, &s.KeepMonthly, 0, 240},
		{"hour", req.Hour, &s.Hour, 0, 23},
	} {
		if f.v == nil {
			continue
		}
		if *f.v < f.min || *f.v > f.max {
			return apitypes.BackupSettings{}, invalid("%s must be between %d and %d", f.name, f.min, f.max)
		}
		if int64(*f.v) != *f.dst {
			*f.dst = int64(*f.v)
			changed = append(changed, fmt.Sprintf("%s %d", f.name, *f.v))
		}
	}
	generated := s.Password == nil
	var password string
	if generated {
		password = newPassword()
		if s.Password, err = c.box.Seal([]byte(password), backupPasswordAAD); err != nil {
			return apitypes.BackupSettings{}, err
		}
		changed = append(changed, "generated the repository password")
	}
	s.UpdatedAt, s.UpdatedBy = now(), a.Name
	if _, err = c.store.UpsertBackupSettings(ctx, upsertParams(s)); err != nil {
		return apitypes.BackupSettings{}, err
	}

	move := c.backupMove.Status()
	if s, err = c.backupSettings(ctx); err != nil {
		return apitypes.BackupSettings{}, err
	}
	summary := "no changes"
	if len(changed) > 0 {
		summary = "set " + strings.Join(changed, ", ")
	}
	c.audit(ctx, a.platform(), "backup.configure", nil, nil, "backups", summary)
	c.backupSched.Kick()
	out := c.toBackupSettings(s)
	out.Password = password
	if out.ControlPlane, err = c.controlPlaneBackups(ctx); err != nil {
		return out, err
	}
	return out, c.withBackupStorage(ctx, a, &out, s, move)
}

// ServiceBackups returns a stateful service's backup schedule and runs.
func (c *Core) ServiceBackups(ctx context.Context, a Actor, ref ServiceRef) (apitypes.ServiceBackups, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "listing backups")
	if err != nil {
		return apitypes.ServiceBackups{}, err
	}
	return c.serviceBackups(ctx, ss)
}

func (c *Core) serviceBackups(ctx context.Context, ss svcScope) (apitypes.ServiceBackups, error) {
	kind, vols, err := c.backupRun.Kind(ctx, ss.public())
	if err != nil {
		return apitypes.ServiceBackups{}, err
	}
	set, err := c.backupSettings(ctx)
	if err != nil {
		return apitypes.ServiceBackups{}, err
	}
	out := apitypes.ServiceBackups{
		Service: ss.svc.Name, Kind: kind, OffBox: set.Repository != "",
		Restorable: kind != apitypes.BackupVolume, RestoresInPlace: kind == apitypes.BackupVolume, Runs: []apitypes.BackupRun{},
	}
	if kind == apitypes.BackupVolume {
		out.Warning = volumeBackupWarning
		for _, v := range vols {
			out.Volumes = append(out.Volumes, v.Name)
		}
	}
	if out.Schedule, err = c.backupSched.Schedule(ctx, ss.svc, set); err != nil {
		return out, err
	}
	if out.PITR, err = c.pitr.Info(ctx, ss.public(), set); err != nil {
		return out, err
	}
	if err := c.withServiceChecks(ctx, ss, set, &out); err != nil {
		return out, err
	}
	rows, err := c.store.ListServiceBackups(ctx, store.ListServiceBackupsParams{ServiceID: ss.svc.ID, Limit: serviceBackupRuns})
	if err != nil {
		return out, err
	}
	names := map[int64]string{}
	if slices.ContainsFunc(rows, func(r store.Backup) bool { return r.RestoredTo != nil }) {

		svcs, err := c.store.ListServices(ctx, ss.env.ID)
		if err != nil {
			return out, err
		}
		for _, s := range svcs {
			names[s.ID] = s.Name
		}
	}
	safety, err := c.safetySnapshots(ctx, ss, rows)
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		run := backuprun.ToRun(r, ss.svc.Name, names)
		run.SafetySnapshot = safety[r.ID]
		if r.Operation == "backup" && r.Status == string(apitypes.BackupSucceeded) && !r.Pruned && r.SnapshotID != "" {
			run.NotRestorable = restore.Unreachable(r.Repository, set.Repository)
		}
		out.Runs = append(out.Runs, run)
	}
	return out, nil
}

// BackupLog returns what a backup or restore run of a service printed
// (apitypes.BackupLog). Like a one-off command's output it can hold what
// a database printed, so it takes the scope running one does: deploy.
// A run that succeeded and kept no log says so: a restore that works
// prints nothing (pg_restore is silent), which is not a job that never ran.
func (c *Core) BackupLog(ctx context.Context, a Actor, ref ServiceRef, id int64) (apitypes.BackupLog, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "reading a backup's log")
	if err != nil {
		return apitypes.BackupLog{}, err
	}
	row, err := c.store.GetBackup(ctx, id)
	if store.IsNotFound(err) || (err == nil && row.ServiceID != ss.svc.ID) {
		return apitypes.BackupLog{}, notFound("%s has no backup or restore %d; `dock backup list` shows its runs", ss, id)
	}
	if err != nil {
		return apitypes.BackupLog{}, err
	}
	out, err := c.store.GetBackupLog(ctx, store.GetBackupLogParams{BackupID: id, ServiceID: ss.svc.ID})
	if err != nil && !store.IsNotFound(err) {
		return apitypes.BackupLog{}, err
	}
	if out == "" && row.Status == string(apitypes.BackupSucceeded) {
		out = fmt.Sprintf("The %s succeeded and kept no log: its job printed nothing, or it is older than the service's newest %d runs.\n", row.Operation, backuprun.KeptLogs)
	}
	return apitypes.BackupLog{ID: id, Output: out}, nil
}

// RunBackup starts a backup of a stateful service now. It runs in the
// background; the answer is the running backup.
func (c *Core) RunBackup(ctx context.Context, a Actor, ref ServiceRef) (apitypes.BackupRun, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "running a backup")
	if err != nil {
		return apitypes.BackupRun{}, err
	}
	if ss.svc.ArchivedAt != nil {
		return apitypes.BackupRun{}, invalid("service %s is archived", ss)
	}
	if _, err := c.runtimeFor(ss.env.ServerID); err != nil {
		return apitypes.BackupRun{}, err
	}
	row, err := c.backupRun.Start(ctx, ss.public(), a.Name, "manual")
	if err != nil {
		return apitypes.BackupRun{}, err
	}
	c.audit(ctx, a, "backup.run", &ss.project, &ss.env, ss.String(), fmt.Sprintf("started backup %d", row.ID))
	c.wg.Add(1)
	c.goCaught("running a backup", func() {
		defer c.wg.Done()
		c.backupRun.Run(c.ctx, ss.public(), row)
	})
	return backuprun.ToRun(row, ss.svc.Name, nil), nil
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func notRunningErr(ss svcScope, err error) error {
	if errors.Is(err, errNotRunning) {
		return fmt.Errorf("%s isn't running; start it (deploy or restart) and try again", ss.svc.Name)
	}
	return err
}

func (c *Core) activeEnv(ctx context.Context, ss svcScope) (map[string]string, error) {
	rel, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return nil, notRunningErr(ss, errNotRunning)
	}
	if err != nil {
		return nil, err
	}
	cfg, err := c.openConfig(rel)
	if err != nil {
		return nil, err
	}
	return cfg.Env, nil
}

func (c *Core) failInterruptedBackups(ctx context.Context) error {
	const msg = "the daemon restarted while this was running; run it again"
	into, err := c.store.ListRunningRestoresInto(ctx)
	if err != nil {
		return err
	}
	for _, r := range into {
		c.restores.Cut(r.ServiceID, *r.RestoredTo, restore.Into{ID: r.ID})
	}

	const inPlace = "the daemon restarted during the restore. If it was still replacing data, that data is put back, and the service starts again if it ran before: then restore again. If the restore was done, the restored data stays. If the audit log says that putting the data back failed, restore the snapshot it names in place (`dock volume snapshot list`)"
	const inPart = "the daemon restarted during the restore: if what it was to replace is there under a new name, as data no project uses, it is done; if not, nothing changed, and you can run it again"
	if _, err := c.store.FailRunningInPlaceRestores(ctx, store.FailRunningInPlaceRestoresParams{Error: inPlace, DatabaseError: inPart, FinishedAt: new(now())}); err != nil {
		return err
	}
	n, err := c.store.FailRunningBackups(ctx, store.FailRunningBackupsParams{Error: msg, FinishedAt: new(now())})
	if err != nil {
		return err
	}
	cp, err := c.store.FailRunningControlPlaneBackup(ctx, store.FailRunningControlPlaneBackupParams{Error: msg, FinishedAt: new(now())})
	n += cp
	if err == nil {
		// Checks and drills too (ADR 0096): the next day's pass runs them again.
		var checks int64
		checks, err = c.store.FailRunningBackupChecks(ctx, store.FailRunningBackupChecksParams{Error: msg, FinishedAt: new(now())})
		n += checks
	}
	if n > 0 {
		c.log.Warn("backups interrupted by a restart marked failed", "count", n)
	}
	return err
}

func (c *Core) latestBackups(ctx context.Context, projectID int64) (map[int64]store.Backup, error) {
	rows, err := c.store.ListProjectLatestBackups(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]store.Backup, len(rows))
	for _, r := range rows {
		out[r.ServiceID] = r
	}
	return out, nil
}

// jobrunHost is core as the job runner's jobrun.Host.
type jobrunHost struct{ c *Core }

var _ jobrun.Host = jobrunHost{}

func (h jobrunHost) NodeErr(serverID int64, err error) error { return h.c.nodeErr(serverID, err) }

func (h jobrunHost) ConnectionFailed(ctx context.Context, key, conn, title, msg, command string) {
	h.c.connectionFailed(ctx, key, conn, title, msg, command)
}

func (h jobrunHost) ConnectionWorks(ctx context.Context, key string) { h.c.connectionWorks(ctx, key) }

// backupRunHost is core as the backups' backuprun.Host.
type backupRunHost struct{ c *Core }

var _ backuprun.Host = backupRunHost{}

func (h backupRunHost) Runtime(serverID int64) (node.Runtime, error) { return h.c.runtimeFor(serverID) }

func (h backupRunHost) Settings(ctx context.Context) (store.BackupSetting, error) {
	return h.c.backupSettings(ctx)
}

func (h backupRunHost) Repo(ctx context.Context, set store.BackupSetting) (restic.Repo, error) {
	return h.c.repoOf(ctx, set)
}

func (h backupRunHost) Claim(ctx context.Context, svc scope.Service) error {
	return h.c.claimBackup(ctx, privateScope(svc))
}

func (h backupRunHost) Env(ctx context.Context, svc scope.Service) (map[string]string, error) {
	return h.c.activeEnv(ctx, privateScope(svc))
}

func (h backupRunHost) Postgres(ctx context.Context, svc scope.Service) (restic.Source, error) {
	return h.c.postgresSource(ctx, privateScope(svc))
}

func (h backupRunHost) OldBases(ctx context.Context, svc scope.Service) []store.Backup {
	return h.c.pitr.OldBases(ctx, svc)
}

func (h backupRunHost) PruneWAL(ctx context.Context, svc scope.Service) {
	h.c.pitr.PruneWAL(ctx, svc)
}

func (h backupRunHost) Audit(ctx context.Context, action string, svc scope.Service, summary string) {
	h.c.audit(ctx, System, action, &svc.Project, &svc.Env, svc.String(), summary)
}

func (h backupRunHost) Alert(ctx context.Context, svc scope.Service, id int64, failure error) {
	h.c.backupAlert(ctx, privateScope(svc), id, failure)
}

// claimBackup claims ss for a backup unless its environment is moving or
// another backup or restore has it.
func (c *Core) claimBackup(ctx context.Context, ss svcScope) error {
	if err := c.notMoving(ctx, ss.envScope, "back it up"); err != nil {
		return err
	}
	return c.claimWhere(ctx, ss, 0, conflict("a backup or restore of %s is already running; wait for it to finish", ss), "back it up")
}

// postgresSource is how a backup job reaches the Postgres ss runs.
func (c *Core) postgresSource(ctx context.Context, ss svcScope) (restic.Source, error) {
	conn, err := c.dbConnection(ctx, ss)
	if err != nil {
		return restic.Source{}, notRunningErr(ss, err)
	}
	return restic.Source{
		Kind: apitypes.BackupPostgres, ServiceID: ss.svc.ID, Host: ss.svc.Name, Port: conn.port,
		User: conn.owner.User, Password: conn.owner.Password, Database: conn.database,
	}, nil
}

// backupAlert raises the alert that backup id of ss failed, or resolves it
// when failure is nil.
func (c *Core) backupAlert(ctx context.Context, ss svcScope, id int64, failure error) {
	if failure == nil {
		c.alerting.Signal(ctx, alerts.Signal{Key: "backup:" + alertServiceKey(ss.svc.ID, ss.project.Name, ss.env.Name, ss.svc.Name), Resolve: true})
		return
	}
	s := backupFailed(ss.project.Name, ss.env.Name, ss.svc.Name, id, failure.Error(), ss.svc.ID)
	s.ProjectID = ss.project.ID
	c.alerting.Signal(ctx, s)
}
