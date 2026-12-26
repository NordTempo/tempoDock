package core

import (
	"context"
	"fmt"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/restore"
	"github.com/NordTempo/tempoDock/internal/store"
)

// restoreVolumeCopy restores a volume backup of ss, a service that isn't
// a template database, into a new service called name (ADR 0095): a copy
// of ss in the same environment (copyVolumeService), its volumes filled
// from the backup before its first deploy, then deployed with the image
// ss's active release runs. ss is never touched: it is the way to look at
// old data without stopping anything. It runs in the background; the
// answer is the copy and the restore, running, a row in ss's backup list
// with the copy as its target.
func (c *Core) restoreVolumeCopy(ctx context.Context, a Actor, ss svcScope, req apitypes.RestoreBackupRequest) (apitypes.RestoreResult, error) {
	name := req.As

	if err := a.checkEnv(apitypes.ScopeDeploy, "creating a service", ss.project, ss.env); err != nil {
		return apitypes.RestoreResult{}, err
	}
	if err := validName("service", name); err != nil {
		return apitypes.RestoreResult{}, err
	}
	if name == sharedScope || name == orgScope {
		return apitypes.RestoreResult{}, invalid("%q is reserved for variable references (${{%s.KEY}}); pick another name for the copy", name, name)
	}
	from, err := c.restores.Backup(ctx, ss.public(), req.Snapshot)
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	if from.Kind != string(apitypes.BackupVolume) {
		return apitypes.RestoreResult{}, invalid("snapshot %s is a %s backup, not one of %s's volumes", short(from.SnapshotID), from.Kind, ss)
	}
	if c.claims.Moving() {
		return apitypes.RestoreResult{}, conflict("the backups are moving to other storage; restore once the move finishes")
	}
	if err := c.notMoving(ctx, ss.envScope, "restore"); err != nil {
		return apitypes.RestoreResult{}, err
	}
	step, err := c.copyImage(ctx, ss, name)
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	if err := c.claimWhere(ctx, ss, 0, conflict("a backup or restore of %s is already running; wait for it to finish", ss), "restore"); err != nil {
		return apitypes.RestoreResult{}, err
	}
	to, err := c.copyVolumeService(ctx, ss, name)
	if err != nil {
		c.claims.Release(ss.svc.ID)
		return apitypes.RestoreResult{}, err
	}
	c.audit(ctx, a, "service.create", &ss.project, &ss.env, to.String(),
		fmt.Sprintf("created service as a copy of %s, for the restore of backup %s", ss.svc.Name, short(from.SnapshotID)))

	if err := c.volumes.LockForRestore(ctx, to.public(), restore.Lock(from)); err != nil {
		c.claims.Release(ss.svc.ID)
		return apitypes.RestoreResult{}, err
	}
	run, err := c.restores.Start(ctx, ss.public(), to.public(), from, a.Name)
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	c.audit(ctx, a, "backup.restore", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("restoring backup %s into new service %s; %s keeps running", short(from.SnapshotID), name, ss.svc.Name))
	run.IntoCopy(func(done func(ok bool)) error {
		rel, err := c.startRelease(c.ctx, a, to, releaseSpec{source: apitypes.SourcePromote, copied: step, done: done})
		if err != nil {
			return err
		}
		c.audit(c.ctx, a, "release.deploy", &to.project, &to.env, to.String(),
			fmt.Sprintf("release %d from image %s, as release %d of %s runs", rel.Number, rel.ImageRef, step.from.Number, ss.svc.Name))
		return nil
	})
	out, err := c.toService(ctx, a, to, apitypes.PendingChanges{})
	return apitypes.RestoreResult{Service: out, Restore: backuprun.ToRun(run.Row, ss.svc.Name, map[int64]string{to.svc.ID: name})}, err
}

func (c *Core) copyImage(ctx context.Context, ss svcScope, name string) (*copyStep, error) {
	rt, err := c.runtimeFor(ss.env.ServerID)
	if err != nil {
		return nil, err
	}
	active, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return nil, invalid("%s has no active release, so there is no image for the copy to run; deploy it first, or restore with --in-place", ss)
	}
	if err != nil {
		return nil, err
	}

	if c.images.DockNamed(active.ImageRef) && (active.ImageDigest == "" || c.reg == nil) {
		ok, err := rt.HasImage(ctx, active.ImageRef)
		if err != nil {
			return nil, c.nodeErr(ss.env.ServerID, err)
		}
		if !ok {
			return nil, invalid("the image release %d of %s runs (%s) is no longer on the server and isn't in the registry; deploy %s again, then restore into a copy",
				active.Number, ss, active.ImageRef, ss.svc.Name)
		}
	}
	ref, id, _ := c.copiedImage(active, true)
	return &copyStep{service: name, from: active, imageRef: ref, imageID: id, done: make(chan struct{})}, nil
}

func (c *Core) copyVolumeService(ctx context.Context, ss svcScope, name string) (svcScope, error) {
	to := svcScope{envScope: ss.envScope}
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		src, err := q.GetService(ctx, ss.svc.ID)
		if err != nil {
			return err
		}
		if err := c.nameFree(ctx, q, ss.env.ID, name); err != nil {
			return err
		}
		to.svc, err = copyService(ctx, q, ss.envScope, src, name)
		if store.IsUnique(err) {
			return conflict("service %q already exists in %s; pick another name for the copy (--as)", name, ss.envScope)
		}
		if err != nil {
			return err
		}
		vols, err := q.ListVolumes(ctx, src.ID)
		if err != nil {
			return err
		}
		for _, v := range vols {
			if v.Pending {
				continue
			}
			if _, err := q.CreateVolume(ctx, store.CreateVolumeParams{
				ServiceID: to.svc.ID, Name: v.Name, MountPath: v.MountPath, DockerName: to.public().DockerName(v.Name),
			}); err != nil {
				return err
			}
		}
		vars, err := q.ListVariables(ctx, ss.env.ID)
		if err != nil {
			return err
		}
		for _, v := range vars {
			if v.ServiceID == nil || *v.ServiceID != src.ID || v.Value == nil {
				continue
			}

			value, how, err := c.clonedValue(v, variableAAD(ss.env.ID, &to.svc.ID, v.Key), nil, true, cloneRules{})
			if err != nil {
				return err
			}
			if how == cloneSkip {
				continue
			}
			if err := q.InsertLiveVariable(ctx, store.InsertLiveVariableParams{
				EnvironmentID: ss.env.ID, ServiceID: &to.svc.ID, Key: v.Key, Value: value, UpdatedAt: now(),
			}); err != nil {
				return err
			}
		}
		marks := store.CopySensitiveMarksParams{ToService: to.svc.ID, FromService: src.ID}
		if err := q.CopySensitiveMarks(ctx, marks); err != nil {
			return err
		}
		return q.CopySensitiveKeys(ctx, store.CopySensitiveKeysParams(marks))
	})
	return to, err
}
