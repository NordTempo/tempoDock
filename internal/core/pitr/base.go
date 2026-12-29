package pitr

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/s3"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/walarchive"
)

// firstBase takes the base backup that opens a database's current
// archive generation, unless it has one, point-in-time restore is off,
// or its live container doesn't archive yet.
func (s *Service) firstBase(ctx context.Context, serviceID int64) {
	if !s.LiveArchives(serviceID) {
		return
	}
	svc, err := s.d.Host.Service(ctx, serviceID)
	if err != nil || svc.Svc.StoppedAt != nil {
		return
	}
	row, err := s.d.Store.GetPITR(ctx, svc.Svc.ID)
	if err != nil || !row.Enabled {
		return
	}
	bases, err := s.d.Store.ListPITRBases(ctx, svc.Svc.ID)
	if err != nil || slices.ContainsFunc(bases, func(b store.Backup) bool { return b.WalGeneration == row.Generation && b.WalStart != "" }) {
		return
	}
	base, err := s.startBase(ctx, svc, "manual")
	if err != nil {
		s.d.Log.Warn("first base backup", "service", svc.String(), "err", err)
		return
	}
	s.runBase(ctx, svc, base)
}

func (s *Service) startBase(ctx context.Context, svc scope.Service, trigger string) (store.Backup, error) {
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return store.Backup{}, err
	}
	if set.StorageID == nil {
		return store.Backup{}, datapanel.Errorf(apitypes.CodeValidation, "point-in-time restore needs backups on a storage connection")
	}
	if s.d.Claims.Moving() {
		return store.Backup{}, datapanel.Errorf(apitypes.CodeConflict, "the backups are moving to other storage; back up %s once the move finishes", svc)
	}
	if err := s.d.Host.Claim(ctx, svc); err != nil {
		return store.Backup{}, err
	}
	row, err := s.d.Store.CreateBackup(ctx, store.CreateBackupParams{
		ServiceID: svc.Svc.ID, Operation: "backup", Kind: string(apitypes.BackupPITR), Trigger: trigger,
		Repository: set.Repository, CreatedBy: s.d.System, StartedAt: now(),
	})
	if err != nil {
		s.d.Claims.Release(svc.Svc.ID)
		return store.Backup{}, err
	}
	return row, nil
}

// ScheduledBase takes a base backup of svc when it has point-in-time
// restore on.
func (s *Service) ScheduledBase(ctx context.Context, svc scope.Service) {
	if !s.On(svc.Svc.ID) {
		return
	}
	row, err := s.startBase(ctx, svc, "schedule")
	if err != nil {
		s.d.Log.Warn("scheduled base backup", "service", svc.String(), "err", err)
		return
	}
	s.runBase(ctx, svc, row)
}

// OldBases are the base backups of svc to forget with its next backup,
// once its point-in-time restore is off.
func (s *Service) OldBases(ctx context.Context, svc scope.Service) []store.Backup {
	if old, row := s.forget(ctx, svc); !row.Enabled {
		return old
	}
	return nil
}

func (s *Service) forget(ctx context.Context, svc scope.Service) ([]store.Backup, store.Pitr) {
	row, err := s.d.Store.GetPITR(ctx, svc.Svc.ID)
	if err != nil {
		return nil, store.Pitr{}
	}
	bases, err := s.d.Store.ListPITRBases(ctx, svc.Svc.ID)
	if err != nil {
		s.d.Log.Warn("list base backups", "service", svc.String(), "err", err)
		return nil, row
	}
	return Forget(bases, now(), row.Days, row.Enabled), row
}

func (s *Service) runBase(ctx context.Context, svc scope.Service, row store.Backup) {
	defer s.d.Kick()
	forget, pr := s.forget(ctx, svc)
	base, res, log, err := s.baseJob(ctx, svc, row, pr, forget)
	if cur, gerr := s.d.Store.GetPITR(ctx, svc.Svc.ID); gerr == nil && cur.Generation != pr.Generation {
		if err == nil {
			err = errors.New("the database's data was replaced while it ran")
		}
		defer s.firstBase(ctx, svc.Svc.ID)
	}
	s.d.Claims.Release(svc.Svc.ID)
	if ctx.Err() != nil {
		return
	}
	s.d.Runs.KeepLog(ctx, svc.Svc.ID, row.ID, log)
	fin := store.FinishBackupParams{Status: string(apitypes.BackupSucceeded), FinishedAt: new(now()), ID: row.ID}
	action, summary := "backup.succeeded", ""
	if err != nil {
		fin.Status, fin.Error = string(apitypes.BackupFailed), err.Error()
		action, summary = "backup.failed", fmt.Sprintf("base backup %d failed: %v", row.ID, err)
		s.d.Host.BackupAlert(ctx, svc, row.ID, err)
	} else {
		s.d.Host.BackupAlert(ctx, svc, row.ID, nil)
		fin.SnapshotID, fin.SizeBytes = res.SnapshotID, res.Bytes
		if err := s.d.Store.SetBackupBase(ctx, store.SetBackupBaseParams{
			WalGeneration: pr.Generation, WalStart: base.Start, WalSegmentBytes: base.SegmentBytes, ConsistentAt: &base.Consistent, ID: row.ID,
		}); err != nil {
			s.d.Log.Error("record base backup", "backup", row.ID, "err", err)
		}
		s.d.Runs.Forgotten(ctx, log, forget)
		if res.Kept != nil {
			s.d.Runs.Pruned(ctx, svc.Svc.ID, apitypes.BackupPITR, row.Repository, res.Kept)
		}
		summary = fmt.Sprintf("base backup %d: snapshot %s, %s, restorable from %s", row.ID, res.SnapshotID[:min(8, len(res.SnapshotID))], backuprun.HumanBytes(res.Bytes), base.Consistent.UTC().Format(time.RFC3339))
	}
	if err := s.d.Store.FinishBackup(ctx, fin); err != nil {
		s.d.Log.Error("record backup", "backup", row.ID, "err", err)
	}
	s.d.Host.Audit(ctx, action, svc, summary)
	if err == nil {
		s.PruneWAL(ctx, svc)
	}
}

func (s *Service) baseJob(ctx context.Context, svc scope.Service, row store.Backup, pr store.Pitr, forget []store.Backup) (walarchive.Base, restic.Result, string, error) {
	rt, err := s.d.Host.Runtime(svc.Env.ServerID)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, "", err
	}
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, "", err
	}
	if set.Repository != row.Repository {
		return walarchive.Base{}, restic.Result{}, "", fmt.Errorf("the backup repository changed after this backup started; run it again")
	}
	if !pr.Enabled {
		return walarchive.Base{}, restic.Result{}, "", datapanel.Errorf(apitypes.CodeValidation, "point-in-time restore is off for %s", svc)
	}
	repo, err := s.d.Host.Repo(ctx, set)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, "", err
	}
	src, err := s.d.Host.Postgres(ctx, svc)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, "", err
	}
	vol, err := s.DataVolume(ctx, svc)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, "", err
	}
	spec := node.JobSpec{
		Name:   svc.DockerName(fmt.Sprintf("base%d", row.ID)),
		Image:  dbtemplates.JobImage(svc.Svc),
		Labels: svc.Labels(s.d.Install, 0),
		Env:    restic.BaseEnv(src, repo, backuprun.SnapshotIDs(forget)),
		Script: restic.BaseScript(), Network: svc.Network(), Dock: true,
		Mounts: []node.Mount{{Volume: vol.DockerName, Path: restic.BaseDir, ReadOnly: true}},
	}
	out, err := s.d.Jobs.Backup(ctx, svc.Env.ServerID, rt, repo, spec)
	log := backuprun.JobLog(spec.Env, out)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, log, err
	}
	res, err := restic.ParseBackup(out)
	if err != nil {
		return walarchive.Base{}, res, log, fmt.Errorf("%w%s", err, jobrun.WithOutput(log))
	}
	base, err := walarchive.ParseBase(out)
	if err != nil {
		return base, res, log, fmt.Errorf("%w%s", err, jobrun.WithOutput(log))
	}
	return base, res, log, nil
}

// PruneWAL deletes the archived WAL that none of svc's base backups needs.
func (s *Service) PruneWAL(ctx context.Context, svc scope.Service) {
	if err := s.prune(ctx, svc); err != nil {
		s.d.Log.Warn("prune the WAL archive", "service", svc.String(), "err", err)
	}
}

func (s *Service) prune(ctx context.Context, svc scope.Service) error {
	pr, err := s.d.Store.GetPITR(ctx, svc.Svc.ID)
	if err != nil {
		return err
	}
	bases, err := s.d.Store.ListPITRBases(ctx, svc.Svc.ID)
	if err != nil {
		return err
	}
	set, err := s.d.Host.Settings(ctx)
	if err != nil || set.StorageID == nil {
		return err
	}
	if !strings.HasPrefix(set.Repository, "s3:") {
		return nil
	}
	b, err := s.d.Host.Bucket(ctx, *set.StorageID)
	if err != nil {
		return err
	}
	from := map[string]string{}
	for _, base := range bases {
		if base.WalGeneration == "" || base.WalStart == "" || base.Repository != set.Repository {
			continue
		}
		if cur, ok := from[base.WalGeneration]; !ok || base.WalStart < cur {
			from[base.WalGeneration] = base.WalStart
		}
	}
	prefix := walarchive.ServicePrefix(set.StoragePath, svc.Svc.ID)
	cl := &s3.Client{Bucket: b}
	current := walarchive.Prefix(set.StoragePath, svc.Svc.ID, pr.Generation)
	// The listing is in order, so a file that is there twice comes twice in
	// a row: one file at a time is enough.
	last, archive := "", walarchive.Index{}
	var twice error
	var drop []string
	var kept int64
	err = cl.List(ctx, prefix, func(objs []s3.Object) error {
		for _, o := range objs {
			if Droppable(prefix, o.Key, from, pr.Enabled, pr.Generation) {
				drop = append(drop, o.Key)
			} else {
				kept += o.Size
				if file, _, ok := walarchive.ParseKey(current, o.Key); ok && file != last {
					last = file
					clear(archive)
				}
				if err := archive.Add(current, o.Key, o.Size); err != nil {
					twice = err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.signalTwice(ctx, svc, pr.Generation, twice)
	if err := s.d.Store.SetPITRWALBytes(ctx, store.SetPITRWALBytesParams{WalBytes: kept, ServiceID: svc.Svc.ID}); err != nil {
		return err
	}
	if len(drop) == 0 {
		return nil
	}
	return cl.Delete(ctx, drop)
}
