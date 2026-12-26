package restore

import (
	"context"
	"fmt"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// FillsVolumes reports whether a backup of kind restores into volumes no
// container uses yet (Fill), rather than into a running database (Load).
func FillsVolumes(kind apitypes.BackupKind) bool {
	return kind == apitypes.BackupVolume || kind == apitypes.BackupRedis
}

// PartialError is Load's when a shared database came back without some of
// the databases in it, which it names.
type PartialError struct{ Missing string }

func (e *PartialError) Error() string {
	return e.Missing + " could not be restored; the log says why, and the other databases are there"
}

func partly(output string) error {
	if missing := restic.Named(output, restic.NotRestored); missing != "" {
		return &PartialError{Missing: missing}
	}
	return nil
}

// Load loads the dump restore row names into the running database
// serviceID, with the login it was created with, and returns the job's log.
// Its error is a PartialError when only some of it loaded.
func (s *Service) Load(ctx context.Context, serviceID int64, row store.Backup) (log string, err error) {
	to, err := s.d.Host.Service(ctx, serviceID)
	if err != nil {
		return "", err
	}
	t, _ := dbtemplates.Of(to.Svc)
	if t.Backup == apitypes.BackupPostgres {
		target, err := s.d.Host.Postgres(ctx, to)
		if err != nil {
			return "", err
		}
		return s.job(ctx, to, row, target, nil)
	}
	env, err := s.d.Host.Env(ctx, to)
	if err != nil {
		return "", err
	}
	target := restic.Source{Kind: t.Backup, Host: to.Svc.Name, Port: t.Port}
	var mounts []node.Mount
	switch t.Backup {
	case apitypes.BackupMySQL:
		target.Password = dbtemplates.MySQLRootPassword(env)
	case apitypes.BackupMongoDB:
		target.User, target.Password = dbtemplates.MongoRoot(env)
	case apitypes.BackupLibSQL:
		target.Password = env["LIBSQL_AUTH_TOKEN"]
	case apitypes.BackupClickHouse:
		// The job puts the backup's files where the server reads them.
		target.User, target.Password = dbtemplates.ClickHouseUser(env)
		vols, err := s.d.Store.ListVolumes(ctx, to.Svc.ID)
		if err != nil {
			return "", err
		}
		for _, v := range vols {
			if v.Name == dbtemplates.Volume {
				mounts = []node.Mount{{Volume: v.DockerName, Path: t.MountPath}}
			}
		}
	default:
		return "", fmt.Errorf("a %s backup can't be loaded into %s", t.Backup, to)
	}
	return s.job(ctx, to, row, target, mounts)
}

// Fill replaces what svc's volumes hold with the backup restore row names,
// and returns the job's log. svc must not run.
func (s *Service) Fill(ctx context.Context, svc scope.Service, row store.Backup) (log string, err error) {
	rt, err := s.d.Host.Runtime(svc.Env.ServerID)
	if err != nil {
		return "", err
	}
	vols, err := s.d.Store.ListVolumes(ctx, svc.Svc.ID)
	if err != nil {
		return "", err
	}
	t, isTemplate := dbtemplates.Of(svc.Svc)
	mounts := make([]node.Mount, 0, len(vols))
	for _, v := range vols {
		m := node.Mount{Volume: v.DockerName, Path: restic.VolumesPath + "/" + v.Name}
		switch {
		case isTemplate && v.Name == dbtemplates.Volume:
			m.Path = t.MountPath
		case isTemplate || v.Pending:
			continue
		}
		if err := rt.EnsureVolume(ctx, v.DockerName, svc.Labels(s.d.Install, 0)); err != nil {
			return "", fmt.Errorf("create volume %s: %w", v.Name, s.d.Host.NodeErr(svc.Env.ServerID, err))
		}
		mounts = append(mounts, m)
	}
	if len(mounts) == 0 {
		return "", fmt.Errorf("%s has no volume to restore into", svc)
	}
	return s.job(ctx, svc, row, restic.Source{}, mounts)
}

// LoadDatabase loads one database of the shared Postgres backup restore
// row names into another of svc's, into, whose tables become owner's.
func (s *Service) LoadDatabase(ctx context.Context, svc scope.Service, row store.Backup, into, owner string) (log string, err error) {
	target, err := s.d.Host.Postgres(ctx, svc)
	if err != nil {
		return "", err
	}
	return s.run(ctx, svc, row, dbtemplates.JobImage(svc.Svc), restic.RestoreDatabaseScript, nil, func(repo restic.Repo) map[string]string {
		return restic.RestoreDatabaseEnv(row.SnapshotID, target, repo, row.Database, into, owner)
	})
}

func (s *Service) job(ctx context.Context, svc scope.Service, row store.Backup, target restic.Source, mounts []node.Mount) (log string, err error) {
	image, script := s.d.ResticImage, restic.VolumeRestoreScript
	if t, ok := dbtemplates.Of(svc.Svc); ok {
		image = dbtemplates.JobImage(svc.Svc)
		if script, err = restic.RestoreScript(t.Backup, t.MountPath); err != nil {
			return "", err
		}
	}
	return s.run(ctx, svc, row, image, script, mounts, func(repo restic.Repo) map[string]string {
		return restic.RestoreEnv(row.SnapshotID, target, repo)
	})
}

func (s *Service) run(ctx context.Context, svc scope.Service, row store.Backup, image, script string, mounts []node.Mount, env func(restic.Repo) map[string]string) (log string, err error) {
	rt, err := s.d.Host.Runtime(svc.Env.ServerID)
	if err != nil {
		return "", err
	}
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return "", err
	}
	repo, err := s.d.Host.Repo(ctx, set)
	if err != nil {
		return "", err
	}
	spec := node.JobSpec{
		Name: svc.DockerName(fmt.Sprintf("restore%d", row.ID)), Image: image, Labels: svc.Labels(s.d.Install, 0),
		Env: env(repo), Script: script, Network: svc.Network(), Mounts: mounts,
	}
	out, err := s.d.Jobs.Restic(ctx, svc.Env.ServerID, rt, repo, spec)
	if err == nil {
		err = partly(out)
	}
	return backuprun.JobLog(spec.Env, out), err
}
