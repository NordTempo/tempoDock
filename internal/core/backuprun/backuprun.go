// Package backuprun backs up a service's data (ADR 0019): one run is a
// job container on the service's server that dumps its database, or reads
// its volumes, into the restic repository, and a row that records it. Run
// also applies the retention the job answers with and keeps its log.
//
// Core authorizes and audits; a Service never sees an Actor.
package backuprun

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/claims"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// KeptLogs is how many of a service's newest runs keep their log.
const KeptLogs = 20

var now = func() time.Time { return time.Now().UTC() }

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Runtime is a server's runtime; an error says it is offline.
	Runtime(serverID int64) (node.Runtime, error)
	// Settings are the platform's backup settings, and Repo the
	// repository they name with its keys.
	Settings(ctx context.Context) (store.BackupSetting, error)
	Repo(ctx context.Context, set store.BackupSetting) (restic.Repo, error)
	// Claim claims svc for a backup, or says what holds it. The run
	// releases it.
	Claim(ctx context.Context, svc scope.Service) error
	// Env are the variables svc runs with, and Postgres the login, port and
	// database of a Postgres; an error says svc isn't running.
	Env(ctx context.Context, svc scope.Service) (map[string]string, error)
	Postgres(ctx context.Context, svc scope.Service) (restic.Source, error)
	// OldBases are svc's base backups to forget once point-in-time restore
	// is off, and PruneWAL deletes the archive none left needs.
	OldBases(ctx context.Context, svc scope.Service) []store.Backup
	PruneWAL(ctx context.Context, svc scope.Service)
	// Audit records what a run did, as the system.
	Audit(ctx context.Context, action string, svc scope.Service, summary string)
	// Alert raises the alert that backup id of svc failed, or resolves it
	// when failure is nil.
	Alert(ctx context.Context, svc scope.Service, id int64, failure error)
}

// Deps is what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Host   Host
	Claims *claims.Set
	Jobs   *jobrun.Runner
	// Install is this control plane's install ID, which labels the jobs.
	Install string
	// ResticImage is the image a volume's backup runs in.
	ResticImage string
	// Kick wakes the backup scheduler once a run ends.
	Kick func()
}

// Service runs backups. Build it with New.
type Service struct{ d Deps }

// New returns a Service.
func New(d Deps) *Service { return &Service{d: d} }

// Kind is how svc is backed up and the volumes that hold its data; an error
// says it has none.
func (s *Service) Kind(ctx context.Context, svc scope.Service) (apitypes.BackupKind, []store.Volume, error) {
	vols, err := s.d.Store.ListVolumes(ctx, svc.Svc.ID)
	if err != nil {
		return "", nil, err
	}
	vols = slices.DeleteFunc(vols, func(v store.Volume) bool { return v.Pending })
	if len(vols) == 0 {
		return "", nil, datapanel.Errorf(apitypes.CodeValidation, "%s has no volume, so there is nothing to back up", svc)
	}
	if t, ok := dbtemplates.Of(svc.Svc); ok {
		return t.Backup, vols, nil
	}
	return apitypes.BackupVolume, vols, nil
}

// Start claims svc and records a backup of it as running; Run runs it. by
// is who asked and trigger why, "manual" or "schedule".
func (s *Service) Start(ctx context.Context, svc scope.Service, by, trigger string) (store.Backup, error) {
	kind, _, err := s.Kind(ctx, svc)
	if err != nil {
		return store.Backup{}, err
	}
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return store.Backup{}, err
	}
	if s.d.Claims.Moving() {
		return store.Backup{}, datapanel.Errorf(apitypes.CodeConflict, "the backups are moving to other storage; back up %s once the move finishes", svc)
	}
	if err := s.d.Host.Claim(ctx, svc); err != nil {
		return store.Backup{}, err
	}
	row, err := s.d.Store.CreateBackup(ctx, store.CreateBackupParams{
		ServiceID: svc.Svc.ID, Operation: "backup", Kind: string(kind), Trigger: trigger,
		Repository: set.Repository, CreatedBy: by, StartedAt: now(),
	})
	if err != nil {
		s.d.Claims.Release(svc.Svc.ID)
		return store.Backup{}, err
	}
	return row, nil
}

// Run runs the backup Start recorded and records how it ended.
func (s *Service) Run(ctx context.Context, svc scope.Service, row store.Backup) {
	defer s.d.Kick()
	// A database whose point-in-time restore is off lets its base
	// backups age out with its dumps (ADR 0093).
	var forget []store.Backup
	if row.Kind == string(apitypes.BackupPostgres) {
		forget = s.d.Host.OldBases(ctx, svc)
	}
	res, log, err := s.job(ctx, svc, row, SnapshotIDs(forget))
	s.d.Claims.Release(svc.Svc.ID)
	if ctx.Err() != nil {
		return
	}
	s.KeepLog(ctx, svc.Svc.ID, row.ID, log)

	fin := store.FinishBackupParams{Status: string(apitypes.BackupSucceeded), FinishedAt: new(now()), ID: row.ID}
	action, summary := "backup.succeeded", ""
	if err != nil {
		fin.Status, fin.Error = string(apitypes.BackupFailed), err.Error()
		action, summary = "backup.failed", fmt.Sprintf("backup %d failed: %v", row.ID, err)
		s.d.Host.Alert(ctx, svc, row.ID, err)
	} else {
		var missing error
		if names := restic.Named(log, restic.NotBackedUp); names != "" {
			missing = fmt.Errorf("%s could not be backed up; the log says why, and the other databases are in the snapshot", names)
			fin.Error = missing.Error()
		}
		s.d.Host.Alert(ctx, svc, row.ID, missing)
		fin.SnapshotID, fin.SizeBytes = res.SnapshotID, res.Bytes
		if res.Kept != nil {
			s.Pruned(ctx, svc.Svc.ID, apitypes.BackupKind(row.Kind), row.Repository, res.Kept)
		}
		if len(forget) > 0 {
			s.Forgotten(ctx, log, forget)
			defer s.d.Host.PruneWAL(ctx, svc)
		}
		short := res.SnapshotID[:min(8, len(res.SnapshotID))]
		summary = fmt.Sprintf("backup %d: snapshot %s, %s, to %s", row.ID, short, HumanBytes(res.Bytes), restic.Label(row.Repository))
		if missing != nil {
			summary += "; " + fin.Error
		}
	}
	if err := s.d.Store.FinishBackup(ctx, fin); err != nil {
		s.d.Log.Error("record backup", "backup", row.ID, "err", err)
	}
	s.d.Host.Audit(ctx, action, svc, summary)
}

// Forgotten marks the base backups a job was told to forget as pruned,
// unless its log says restic couldn't.
func (s *Service) Forgotten(ctx context.Context, log string, forget []store.Backup) {
	if strings.Contains(log, restic.ForgetFailed) {
		return
	}
	for _, b := range forget {
		if err := s.d.Store.PruneBackup(ctx, b.ID); err != nil {
			s.d.Log.Warn("mark base backup pruned", "backup", b.ID, "err", err)
		}
	}
}

// Pruned marks the service's backups that restic no longer keeps in
// repository: base backups when kind is BackupPITR, the others otherwise.
func (s *Service) Pruned(ctx context.Context, serviceID int64, kind apitypes.BackupKind, repository string, kept []string) {
	rows, err := s.d.Store.ListUnprunedBackups(ctx, store.ListUnprunedBackupsParams{ServiceID: serviceID, Repository: repository})
	if err != nil {
		s.d.Log.Warn("list backups for retention", "service", serviceID, "err", err)
		return
	}
	for _, r := range rows {
		if (r.Kind == string(apitypes.BackupPITR)) == (kind == apitypes.BackupPITR) && !slices.Contains(kept, r.SnapshotID) {
			if err := s.d.Store.PruneBackup(ctx, r.ID); err != nil {
				s.d.Log.Warn("mark backup pruned", "backup", r.ID, "err", err)
			}
		}
	}
}

func (s *Service) job(ctx context.Context, svc scope.Service, row store.Backup, forget []string) (res restic.Result, log string, err error) {
	rt, err := s.d.Host.Runtime(svc.Env.ServerID)
	if err != nil {
		return restic.Result{}, "", err
	}
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return restic.Result{}, "", err
	}
	if set.Repository != row.Repository {
		return restic.Result{}, "", errors.New("the backup repository changed after this backup started; run it again")
	}
	repo, err := s.d.Host.Repo(ctx, set)
	if err != nil {
		return restic.Result{}, "", err
	}
	kind, vols, err := s.Kind(ctx, svc)
	if err != nil {
		return restic.Result{}, "", err
	}
	src := restic.Source{Kind: kind, ServiceID: svc.Svc.ID, Host: svc.Svc.Name}
	image := s.d.ResticImage
	var mounts []node.Mount
	switch kind {
	case apitypes.BackupPostgres:
		if src, err = s.d.Host.Postgres(ctx, svc); err != nil {
			return restic.Result{}, "", err
		}
		image = dbtemplates.JobImage(svc.Svc)
	case apitypes.BackupRedis:
		env, err := s.d.Host.Env(ctx, svc)
		if err != nil {
			return restic.Result{}, "", err
		}
		t, _ := dbtemplates.Of(svc.Svc)
		src.Port, src.Password, image = t.Port, env["REDIS_PASSWORD"], dbtemplates.JobImage(svc.Svc)
	case apitypes.BackupMySQL:
		env, err := s.d.Host.Env(ctx, svc)
		if err != nil {
			return restic.Result{}, "", err
		}
		t, _ := dbtemplates.Of(svc.Svc)
		src.Port, src.Password, image = t.Port, dbtemplates.MySQLRootPassword(env), dbtemplates.JobImage(svc.Svc)
	case apitypes.BackupMongoDB:
		env, err := s.d.Host.Env(ctx, svc)
		if err != nil {
			return restic.Result{}, "", err
		}
		t, _ := dbtemplates.Of(svc.Svc)
		src.User, src.Password = dbtemplates.MongoRoot(env)
		src.Port, image = t.Port, dbtemplates.JobImage(svc.Svc)
	case apitypes.BackupClickHouse:
		env, err := s.d.Host.Env(ctx, svc)
		if err != nil {
			return restic.Result{}, "", err
		}
		t, _ := dbtemplates.Of(svc.Svc)
		src.User, src.Password = dbtemplates.ClickHouseUser(env)
		image = dbtemplates.JobImage(svc.Svc)
		// The server writes its BACKUP into its volume, which the job
		// reads at the same path.
		for _, v := range vols {
			if v.Name == dbtemplates.Volume {
				mounts = append(mounts, node.Mount{Volume: v.DockerName, Path: t.MountPath})
			}
		}
	case apitypes.BackupLibSQL:
		env, err := s.d.Host.Env(ctx, svc)
		if err != nil {
			return restic.Result{}, "", err
		}
		t, _ := dbtemplates.Of(svc.Svc)
		src.Port, src.Password, image = t.Port, env["LIBSQL_AUTH_TOKEN"], dbtemplates.JobImage(svc.Svc)
	case apitypes.BackupVolume:
		for _, v := range vols {
			mounts = append(mounts, node.Mount{Volume: v.DockerName, Path: restic.VolumesPath + "/" + v.Name, ReadOnly: true})
		}
	default:
	}
	script, err := restic.BackupScript(kind)
	if err != nil {
		return restic.Result{}, "", err
	}
	if kind == apitypes.BackupPostgres && svc.Project.Kind == string(apitypes.ProjectDatabase) {
		script = restic.BackupAllScript()
	}
	spec := node.JobSpec{
		Name:   svc.DockerName(fmt.Sprintf("backup%d", row.ID)),
		Image:  image,
		Labels: svc.Labels(s.d.Install, 0),
		Env:    restic.BackupEnv(src, repo, restic.Retention{Daily: int(set.KeepDaily), Weekly: int(set.KeepWeekly), Monthly: int(set.KeepMonthly)}, row.Trigger == "manual"),
		Script: script, Network: svc.Network(), Mounts: mounts,
	}
	spec.Env["DOCK_FORGET"] = strings.Join(forget, " ")
	out, err := s.d.Jobs.Backup(ctx, svc.Env.ServerID, rt, repo, spec)
	log = JobLog(spec.Env, out)
	if err != nil {
		return restic.Result{}, log, err
	}
	res, err = restic.ParseBackup(out)
	if err != nil {
		return res, log, fmt.Errorf("%w%s", err, jobrun.WithOutput(log))
	}
	return res, log, nil
}

// KeepLog keeps what a backup or restore printed (JobLog), for the
// service's newest KeptLogs runs.
func (s *Service) KeepLog(ctx context.Context, serviceID, backupID int64, log string) {
	if log == "" {
		return
	}
	err := s.d.Store.Tx(ctx, func(q *store.Queries) error {
		if err := q.SaveBackupLog(ctx, store.SaveBackupLogParams{BackupID: backupID, ServiceID: serviceID, Output: log}); err != nil {
			return err
		}
		return q.TrimBackupLogs(ctx, store.TrimBackupLogsParams{ServiceID: serviceID, Keep: KeptLogs})
	})
	if err != nil {
		s.d.Log.Warn("keep backup log", "backup", backupID, "err", err)
	}
}

// JobLog is the log to keep of a backup, restore or copy job that ran with
// env and printed out: its secrets masked, and only the end of a long one.
func JobLog(env map[string]string, out string) string {
	return jobrun.Tail(jobrun.Mask(env, out))
}

// ToRun is a row as the API gives it; names are the services, by ID, a
// restore may have gone to.
func ToRun(r store.Backup, service string, names map[int64]string) apitypes.BackupRun {
	out := apitypes.BackupRun{
		ID: r.ID, Service: service, Operation: r.Operation, Kind: apitypes.BackupKind(r.Kind), Trigger: r.Trigger,
		Status: apitypes.BackupStatus(r.Status), Snapshot: r.SnapshotID, SizeBytes: r.SizeBytes,
		Repository: restic.Label(r.Repository), OffBox: r.Repository != "", Pruned: r.Pruned, Error: r.Error,
		CreatedBy: r.CreatedBy, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
		ConsistentAt: r.ConsistentAt, ToTime: r.RestoreToTime,
	}
	if r.RestoredTo != nil {
		out.RestoredTo = names[*r.RestoredTo]
	}
	return out
}

// SnapshotIDs are the restic snapshots of rows.
func SnapshotIDs(rows []store.Backup) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		if r.SnapshotID != "" {
			out = append(out, r.SnapshotID)
		}
	}
	return out
}

// HumanBytes is n as a person reads it, such as 1.5 GB.
func HumanBytes(n int64) string {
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
