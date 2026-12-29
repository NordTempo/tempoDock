package core

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/restore"
	"github.com/NordTempo/tempoDock/internal/store"
)

// restoreVolumeBackup restores a volume backup of ss, a service that
// isn't a template database (ADR 0095). With req.As it goes into a copy,
// a new service (restoreVolumeCopy). Otherwise in place: the service stops, a
// safety snapshot keeps what its volumes hold (restoring that one undoes
// this), the job fills the volumes the backup holds, and the active
// release starts again. A failed fill puts the safety snapshot back. It
// runs in the background; the answer is the restore, running, a row in
// the service's backup list with the service itself as its target.
func (c *Core) restoreVolumeBackup(ctx context.Context, a Actor, ss svcScope, req apitypes.RestoreBackupRequest) (apitypes.RestoreResult, error) {
	if req.ToTime != nil {
		return apitypes.RestoreResult{}, invalid("only a Postgres database with point-in-time restore restores to a time; restore one of %s's backups (`dock backup restore --snapshot ID --in-place`)", ss)
	}
	if !req.InPlace && req.As != "" {
		return c.restoreVolumeCopy(ctx, a, ss, req)
	}
	if !req.InPlace {
		return apitypes.RestoreResult{}, invalid("%s isn't a template database, so say how its backup restores: --in-place (in_place: true) replaces its volumes, after a snapshot of what they hold now, or --as NAME for a copy (as: a new service with the backup's data, next to this one)", ss)
	}
	if req.As != "" {
		return apitypes.RestoreResult{}, invalid("an in-place restore keeps the service; leave out the new service's name")
	}
	from, err := c.restores.Backup(ctx, ss.public(), req.Snapshot)
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	if from.Kind != string(apitypes.BackupVolume) {
		return apitypes.RestoreResult{}, invalid("snapshot %s is a %s backup, not one of %s's volumes", from.SnapshotID[:8], from.Kind, ss)
	}
	if _, err := c.runtimeFor(ss.env.ServerID); err != nil {
		return apitypes.RestoreResult{}, err
	}
	if c.claims.Moving() {
		return apitypes.RestoreResult{}, conflict("the backups are moving to other storage; restore once the move finishes")
	}
	if err := c.notMoving(ctx, ss.envScope, "restore"); err != nil {
		return apitypes.RestoreResult{}, err
	}
	safety, safetyVols, err := c.startSnapshot(ctx, a, ss, apitypes.SnapshotBeforeRestore, safetyNote(from), 0)
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	fail := func(why string, err error) (apitypes.RestoreResult, error) {
		c.failSafety(ctx, safety, why)
		c.claims.Release(ss.svc.ID)
		return apitypes.RestoreResult{}, err
	}
	mounts, err := snapshotMounts(safety, safetyVols, ss.String())
	if err != nil {
		return fail("nothing was restored", err)
	}
	if err := c.volumes.LockForRestore(ctx, ss.public(), restore.Lock(from)); err != nil {
		return fail("something else writes the volumes, so nothing was restored", err)
	}

	svc, err := c.store.GetService(ctx, ss.svc.ID)
	if err != nil {
		c.volumes.Unlock(ss.svc.ID)
		return fail("the service couldn't be read", err)
	}
	ss.svc = svc
	run, err := c.restores.Start(ctx, ss.public(), ss.public(), from, a.Name)
	if err != nil {
		c.failSafety(ctx, safety, "nothing was restored")
		return apitypes.RestoreResult{}, err
	}
	c.audit(ctx, a, "backup.restore", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("restoring backup %s in place; %s stops, and snapshot %d keeps the data it holds now", short(from.SnapshotID), ss.svc.Name, safety.ID))
	run.InPlace(safety.ID, func(ctx context.Context, fill func(context.Context) ([]string, error)) error {
		defer func() {
			if ctx.Err() == nil {
				c.pruneSnapshots(ctx, ss, 0)
			}
		}()
		return c.restoreInPlaceWith(ctx, ss, safety, safetyVols, mounts, "restore backup "+short(from.SnapshotID), fill)
	}, nil)
	out, err := c.toService(ctx, a, ss, apitypes.PendingChanges{})
	return apitypes.RestoreResult{Service: out, Restore: backuprun.ToRun(run.Row, ss.svc.Name, map[int64]string{ss.svc.ID: ss.svc.Name})}, err
}

// safetyNote is the note of the snapshot taken before restore row, or a
// restore of backup row, replaces a service's data in place.
func safetyNote(row store.Backup) string {
	if row.RestoreToTime != nil {
		return "before restoring to " + row.RestoreToTime.UTC().Format(time.RFC3339)
	}
	return "before restoring backup " + short(row.SnapshotID)
}

func (c *Core) safetySnapshots(ctx context.Context, ss svcScope, rows []store.Backup) (map[int64]int64, error) {
	inPlace := func(r store.Backup) bool {
		return r.Operation == "restore" && r.Status == string(apitypes.BackupSucceeded) && r.RestoredTo != nil && *r.RestoredTo == r.ServiceID
	}
	if !slices.ContainsFunc(rows, inPlace) {
		return nil, nil
	}
	snaps, err := c.store.ListSafetySnapshots(ctx, store.ListSafetySnapshotsParams{ServiceID: ss.svc.ID, Limit: snapshotListLimit})
	if err != nil {
		return nil, err
	}
	out := map[int64]int64{}
	for i, r := range rows {
		if !inPlace(r) {
			continue
		}
		var after time.Time
		if i+1 < len(rows) {
			after = rows[i+1].StartedAt
		}
		note := safetyNote(r)
		for _, s := range snaps {
			if s.StartedAt.After(r.StartedAt) {
				continue
			}
			if s.StartedAt.Before(after) {
				break
			}
			if s.Note == note {
				out[r.ID] = s.ID
				break
			}
		}
	}
	return out, nil
}

// keepToRestore makes retention leave safety, the snapshot of data that was
// replaced and couldn't be put back, until releaseKept, and settles the
// replacement. waits says that the service stays stopped until a restore.
// It returns the snapshot to restore and a sentence on what is kept: that
// is safety, or the one awaited, as safety then holds half-replaced data.
func (c *Core) keepToRestore(ctx context.Context, ss svcScope, safety int64, waits bool) (whole int64, kept string) {
	var snaps []store.ListKeptSnapshotsRow
	err := c.store.Tx(ctx, func(q *store.Queries) (err error) {
		whole = safety
		if snaps, err = q.ListKeptSnapshots(ctx, ss.svc.ID); err != nil {
			return err
		}
		if id := awaitedOf(snaps); waits && id != 0 {
			whole = id
		} else {
			snaps = append(snaps, store.ListKeptSnapshotsRow{ID: safety})
			if err := q.KeepSnapshot(ctx, store.KeepSnapshotParams{Awaited: waits, ID: safety}); err != nil {
				return err
			}
		}
		return q.EndVolumeReplacement(ctx, ss.svc.ID)
	})
	if err != nil {
		return whole, fmt.Sprintf("Dock couldn't record that it must be kept (%v), so do it before snapshots are cleaned up", err)
	}
	return whole, keptUntil(snaps)
}

// awaited is the snapshot that holds what ss had before a failed restore
// left its volumes half replaced, when nothing wrote them since, and a
// sentence on what is kept. 0 is none.
func (c *Core) awaited(ctx context.Context, ss svcScope) (whole int64, kept string) {
	snaps, err := c.store.ListKeptSnapshots(ctx, ss.svc.ID)
	if err != nil {
		c.log.Error("read a service's kept snapshots", "service", ss.String(), "err", err)
	}
	return awaitedOf(snaps), keptUntil(snaps)
}

func awaitedOf(snaps []store.ListKeptSnapshotsRow) int64 {
	for _, s := range snaps {
		if s.Awaited {
			return s.ID
		}
	}
	return 0
}

func keptUntil(snaps []store.ListKeptSnapshotsRow) string {
	if len(snaps) == 1 {
		return "it is kept until a restore in place succeeds or you delete it"
	}
	return "snapshots " + snapshotNumbers(snaps) + " are kept until a restore in place succeeds or you delete them"
}

func snapshotNumbers(snaps []store.ListKeptSnapshotsRow) string {
	ids := make([]string, len(snaps))
	for i, s := range snaps {
		ids[i] = strconv.FormatInt(s.ID, 10)
	}
	return strings.Join(ids, ", ")
}

// releaseKept gives the snapshots keepToRestore kept back to retention, once
// volumes hold restored data and the service is as it was. They stay for
// snapshot_days more, as what was restored may be the wrong one, and so
// does safety, the snapshot of what it replaced. One that holds another
// volume too stays: that volume may still be half replaced.
func (c *Core) releaseKept(ctx context.Context, ss svcScope, safety int64, volumes []string) {
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		if _, err := q.UseVolumes(ctx, ss.svc.ID); err != nil {
			return err
		}
		snaps, err := q.ListKeptSnapshots(ctx, ss.svc.ID)
		if err != nil {
			return err
		}
		snaps = slices.DeleteFunc(snaps, func(s store.ListKeptSnapshotsRow) bool {
			return slices.ContainsFunc(strings.Fields(s.Volumes), func(v string) bool { return !slices.Contains(volumes, v) })
		})
		if len(snaps) == 0 {
			return nil
		}
		for _, s := range append(snaps, store.ListKeptSnapshotsRow{ID: safety}) {
			if err := q.ReleaseKeptSnapshot(ctx, store.ReleaseKeptSnapshotParams{ReleasedAt: new(now()), ID: s.ID}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		c.log.Warn("give kept snapshots back to retention", "service", ss.String(), "err", err)
	}
}
