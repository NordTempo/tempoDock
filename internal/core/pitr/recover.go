package pitr

import (
	"context"
	"fmt"
	"slices"

	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Recover replaces the data directory of to, which must not run, with the
// database plan describes, as restore runID, and returns the job's log. user
// and password are the database's own login.
func (s *Service) Recover(ctx context.Context, to scope.Service, plan Plan, user, password string, runID int64) (log string, err error) {
	rt, err := s.d.Host.Runtime(to.Env.ServerID)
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
	// A new database's volume is still pending: its first deploy applies it.
	vols, err := s.d.Store.ListVolumes(ctx, to.Svc.ID)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(vols, func(v store.Volume) bool { return v.Name == dbtemplates.Volume })
	if i < 0 {
		return "", fmt.Errorf("%s has no %s volume to restore into", to, dbtemplates.Volume)
	}
	if err := rt.EnsureVolume(ctx, vols[i].DockerName, to.Labels(s.d.Install, 0)); err != nil {
		return "", s.d.Host.NodeErr(to.Env.ServerID, err)
	}
	t, _ := dbtemplates.Of(to.Svc)
	env := restic.PITRRestoreEnv(repo, plan.Archive.Env(nil), plan.Base.SnapshotID, plan.Base.WalStart, plan.Base.WalSegmentBytes, plan.Target, user)
	env["PGPASSWORD"] = password
	spec := node.JobSpec{
		Name:  to.DockerName(fmt.Sprintf("pitr%d", runID)),
		Image: t.Image, Labels: to.Labels(s.d.Install, 0), Env: env, Script: restic.PITRRestoreScript,
		Network: to.Network(), Dock: true,
		Mounts: []node.Mount{{Volume: vols[i].DockerName, Path: t.MountPath}},
	}
	out, err := s.d.Jobs.Restic(ctx, to.Env.ServerID, rt, repo, spec)
	return backuprun.JobLog(spec.Env, out), err
}
