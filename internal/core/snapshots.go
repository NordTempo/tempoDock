package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/oneline"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/core/restore"
	"github.com/NordTempo/tempoDock/internal/core/volumelocks"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Volume snapshots (ADR 0047): a copy of a service's volumes into the
// server's snapshot volume, taken in one moment. The service's running
// containers are paused (frozen, connections kept) while a job copies the
// volumes with `cp -a`, so the copy is what a crash at that moment would
// have left: databases recover from it as from a power cut. Snapshots stay
// on the server, count against its disk, and are pruned by count and age.
// They restore in place (the service is stopped, its data snapshotted
// first, then replaced) or, for template databases, into a new service.

const (
	snapshotVolumePrefix = "dock_snapshots_"

	snapshotsPath = "/snapshots"

	snapshotVolumesPath = "/volumes"

	snapshotListLimit = 200

	snapshotRestoresShown = 20

	snapshotBeforeWait = 5 * time.Minute

	// replacingMark is a file in a safety snapshot while the volumes it was
	// taken of are being replaced. It is on the server, so it is right even
	// when Dock's database is an older copy.
	replacingMark = ".replacing"
)

const snapshotScript = `set -eu
dir="` + snapshotsPath + `/$SNAPSHOT"
rm -rf "$dir" "$dir.part"
trap 'rm -rf "$dir.part"' EXIT
need=$(du -sk ` + snapshotVolumesPath + ` | cut -f1)
set -- $(df -Pk ` + snapshotsPath + ` | tail -n 1)
total=$2
avail=$4
if [ "$need" -gt $((avail - total / 10)) ]; then
	echo "dock-snapshot: no-room $need $avail $total"
	exit 3
fi
mkdir -p "$dir.part"
for v in $VOLUMES; do cp -a "` + snapshotVolumesPath + `/$v" "$dir.part/$v"; done
if [ -n "${REPLACING:-}" ]; then touch "$dir.part/` + replacingMark + `"; fi
mv "$dir.part" "$dir"
echo "dock-snapshot: size $need"
`

const snapshotRestoreScript = `set -eu
src="` + snapshotsPath + `/$SNAPSHOT"
if [ -n "${REPLACING:-}" ] && [ -d "$src" ] && [ ! -e "$src/` + replacingMark + `" ]; then echo "` + replacedLine + `"; exit 0; fi
for v in $VOLUMES; do
	if [ ! -d "$src/$v" ]; then echo "dock-snapshot: missing $v"; exit 4; fi
done
for v in $VOLUMES; do
	dst="` + snapshotVolumesPath + `/$v"
	rm -rf "$dst"/* "$dst"/.[!.]* "$dst"/..?*
	cp -a "$src/$v/." "$dst/"
	chown "$(stat -c %u:%g "$src/$v")" "$dst"
	chmod "$(stat -c %a "$src/$v")" "$dst"
done
echo "dock-snapshot: restored"
`

// replacedLine is what a copy with $REPLACING says instead of copying, once
// the snapshot's volumes are no longer being replaced.
const replacedLine = "dock-snapshot: replaced"

const snapshotReplacedScript = `set -eu
for s in $SNAPSHOTS; do rm -f "` + snapshotsPath + `/$s/` + replacingMark + `"; done
`

const snapshotDeleteScript = `set -eu
for s in $SNAPSHOTS; do rm -rf "` + snapshotsPath + `/$s" "` + snapshotsPath + `/$s.part"; done
`

func (c *Core) snapshotVolume() string {
	sum := sha256.Sum256([]byte(c.install))
	return snapshotVolumePrefix + hex.EncodeToString(sum[:4])
}

func (c *Core) snapshotKeep() (int, int) {
	return cmp.Or(c.cfg.Backup.SnapshotKeep, 5), cmp.Or(c.cfg.Backup.SnapshotDays, 7)
}

// ServiceSnapshots lists a stateful service's snapshots and restores.
func (c *Core) ServiceSnapshots(ctx context.Context, a Actor, ref ServiceRef) (apitypes.ServiceSnapshots, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "listing snapshots")
	if err != nil {
		return apitypes.ServiceSnapshots{}, err
	}
	keep, days := c.snapshotKeep()
	_, isTemplate := dbtemplates.Of(ss.svc)
	out := apitypes.ServiceSnapshots{
		Service: ss.svc.Name, IntoNew: isTemplate, Keep: keep, KeepDays: days,
		Snapshots: []apitypes.Snapshot{}, Restores: []apitypes.SnapshotRestore{},
	}
	rows, err := c.store.ListServiceSnapshots(ctx, store.ListServiceSnapshotsParams{ServiceID: ss.svc.ID, Limit: snapshotListLimit})
	if err != nil {
		return out, err
	}
	names, err := c.serverNamesFor(ctx, a)
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		out.Snapshots = append(out.Snapshots, toSnapshot(r, ss.svc.Name, names))
	}
	restores, err := c.store.ListServiceSnapshotRestores(ctx, store.ListServiceSnapshotRestoresParams{ServiceID: ss.svc.ID, Limit: snapshotRestoresShown})
	if err != nil {
		return out, err
	}
	svcNames := map[int64]string{ss.svc.ID: ss.svc.Name}
	if slices.ContainsFunc(restores, func(r store.VolumeSnapshotRestore) bool { return r.ToServiceID != ss.svc.ID }) {

		svcs, err := c.store.ListServices(ctx, ss.env.ID)
		if err != nil {
			return out, err
		}
		for _, s := range svcs {
			svcNames[s.ID] = s.Name
		}
	}
	for _, r := range restores {
		out.Restores = append(out.Restores, toSnapshotRestore(r, svcNames))
	}
	return out, nil
}

func toSnapshot(r store.VolumeSnapshot, service string, servers map[int64]string) apitypes.Snapshot {
	return apitypes.Snapshot{
		ID: r.ID, Service: service, Trigger: apitypes.SnapshotTrigger(r.Trigger), Status: apitypes.SnapshotStatus(r.Status),
		Server: servers[r.ServerID], Volumes: strings.Fields(r.Volumes), SizeBytes: r.SizeBytes, PausedMS: r.PausedMs,
		Note: r.Note, Error: r.Error, CreatedBy: r.CreatedBy, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
	}
}

func toSnapshotRestore(r store.VolumeSnapshotRestore, names map[int64]string) apitypes.SnapshotRestore {
	return apitypes.SnapshotRestore{
		ID: r.ID, Snapshot: deref(r.SnapshotID), Service: names[r.ServiceID], To: names[r.ToServiceID], InPlace: r.InPlace,
		Safety: deref(r.SafetyID), Status: apitypes.BackupStatus(r.Status), Error: r.Error, CreatedBy: r.CreatedBy,
		StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
	}
}

// CreateSnapshot takes a snapshot of a service's volumes now, in the
// background; the answer is the snapshot, running. snapshot.created or
// snapshot.failed is audited at the end. Scope: deploy.
func (c *Core) CreateSnapshot(ctx context.Context, a Actor, ref ServiceRef, req apitypes.CreateSnapshotRequest) (apitypes.Snapshot, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "taking a snapshot")
	if err != nil {
		return apitypes.Snapshot{}, err
	}
	note := oneline.Clean(req.Note, 200)
	row, vols, err := c.startSnapshot(ctx, a, ss, apitypes.SnapshotManual, note, 0)
	if err != nil {
		return apitypes.Snapshot{}, err
	}
	c.audit(ctx, a, "snapshot.create", &ss.project, &ss.env, ss.String(), fmt.Sprintf("taking snapshot %d of %s", row.ID, strings.Join(volumeNames(vols), ", ")))
	c.goCounted("taking a snapshot", func() {
		_, _ = c.takeClaimed(c.ctx, ss, row, vols, func() { c.claims.Release(ss.svc.ID) })
	})
	names, err := c.serverNamesFor(ctx, a)
	return toSnapshot(row, ss.svc.Name, names), err
}

// SnapshotBefore takes a snapshot of a stateful service before a risky
// action and waits for it: before the pre-deploy command with
// pre_deploy_snapshot on (trigger before_deploy) and before `dock run`
// with the volumes mounted for writing (before_run). A backup, snapshot
// or restore of the service running is waited for, up to
// snapshotBeforeWait. A service without an applied volume has nothing to
// keep: no snapshot and no error. Any failure is an error, and the
// caller should not go on with the action.
func (c *Core) SnapshotBefore(ctx context.Context, a Actor, ss svcScope, trigger apitypes.SnapshotTrigger, note string) (*apitypes.Snapshot, error) {

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Hour)
	defer cancel()
	vols, err := c.mountedVolumes(ctx, ss)
	if err != nil || len(vols) == 0 {
		return nil, err
	}
	row, vols, err := c.startSnapshot(ctx, a, ss, trigger, note, snapshotBeforeWait)
	if err != nil {
		return nil, err
	}
	row, err = c.takeClaimed(ctx, ss, row, vols, func() { c.claims.Release(ss.svc.ID) })
	if err != nil {
		return nil, err
	}
	names, err := c.serverNamesFor(ctx, a)
	snap := toSnapshot(row, ss.svc.Name, names)
	return &snap, err
}

func (c *Core) appliedVolumes(ctx context.Context, ss svcScope) ([]store.Volume, error) {
	vols, err := c.store.ListVolumes(ctx, ss.svc.ID)
	return slices.DeleteFunc(vols, func(v store.Volume) bool { return v.Pending }), err
}

func (c *Core) mountedVolumes(ctx context.Context, ss svcScope) ([]store.Volume, error) {
	vols, err := c.appliedVolumes(ctx, ss)
	if err != nil || len(vols) == 0 {
		return vols, err
	}
	active, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cfg, err := c.openConfig(active)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(vols, func(v store.Volume) bool {
		return !slices.ContainsFunc(cfg.Mounts, func(m relconfig.Mount) bool { return m.DockerName == v.DockerName })
	}), nil
}

func volumeNames(vols []store.Volume) []string {
	out := make([]string, len(vols))
	for i, v := range vols {
		out[i] = v.Name
	}
	return out
}

func (c *Core) startSnapshot(ctx context.Context, a Actor, ss svcScope, trigger apitypes.SnapshotTrigger, note string, wait time.Duration) (store.VolumeSnapshot, []store.Volume, error) {
	if err := notArchived(ss.project); err != nil {
		return store.VolumeSnapshot{}, nil, err
	}
	if ss.svc.ArchivedAt != nil {
		return store.VolumeSnapshot{}, nil, invalid("service %s is archived", ss)
	}
	vols, err := c.mountedVolumes(ctx, ss)
	if err != nil {
		return store.VolumeSnapshot{}, nil, err
	}
	if len(vols) == 0 {
		return store.VolumeSnapshot{}, nil, invalid("%s has no volume its running release uses, so there is nothing to snapshot", ss)
	}
	if _, err := c.runtimeFor(ss.env.ServerID); err != nil {
		return store.VolumeSnapshot{}, nil, err
	}
	if err := c.notMoving(ctx, ss.envScope, "take a snapshot"); err != nil {
		return store.VolumeSnapshot{}, nil, err
	}
	if err := c.claimWhere(ctx, ss, wait, conflict("a backup, snapshot or restore of %s is running; wait for it to finish", ss), "take a snapshot"); err != nil {
		return store.VolumeSnapshot{}, nil, err
	}
	row, err := c.store.CreateSnapshot(ctx, store.CreateSnapshotParams{
		ServiceID: ss.svc.ID, ServerID: ss.env.ServerID, Trigger: string(trigger), Volumes: strings.Join(volumeNames(vols), " "),
		Note: note, CreatedBy: a.Name, StartedAt: now(),
	})
	if err != nil {
		c.claims.Release(ss.svc.ID)
		return store.VolumeSnapshot{}, nil, err
	}
	return row, vols, nil
}

func (c *Core) takeClaimed(ctx context.Context, ss svcScope, row store.VolumeSnapshot, vols []store.Volume, end func()) (store.VolumeSnapshot, error) {
	var (
		size   int64
		paused time.Duration
		out    string
	)

	err := caughtErr(c.log, "taking a snapshot", func() (err error) {
		size, paused, out, err = c.snapshotJob(ctx, ss, row, vols)
		return err
	})
	if ctx.Err() != nil {
		if end != nil {
			end()
		}
		return row, ctx.Err()
	}
	if end != nil {
		if err == nil {
			c.pruneSnapshots(ctx, ss, row.ID)
		}
		end()
	}
	fin := store.FinishSnapshotParams{Status: string(apitypes.SnapshotReady), SizeBytes: size, PausedMs: paused.Milliseconds(), FinishedAt: new(now()), ID: row.ID}
	if err != nil {

		fin.Status, fin.Error, fin.Log = string(apitypes.SnapshotFailed), err.Error(), jobrun.Tail(out)
	}

	if ferr := c.store.FinishSnapshot(ctx, fin); ferr != nil {
		c.log.Error("record snapshot", "snapshot", row.ID, "err", ferr)
		err = cmp.Or(err, fmt.Errorf("record the snapshot: %w", ferr))
	}
	if err != nil {
		c.audit(ctx, System, "snapshot.failed", &ss.project, &ss.env, ss.String(), fmt.Sprintf("snapshot %d failed: %v", row.ID, err))
	} else {
		summary := fmt.Sprintf("snapshot %d (%s): %s", row.ID, row.Trigger, humanBytes(size))
		if paused > 0 {
			summary += fmt.Sprintf(", paused %s", paused.Round(time.Millisecond))
		}
		c.audit(ctx, System, "snapshot.created", &ss.project, &ss.env, ss.String(), summary)
	}
	row.Status, row.Error, row.SizeBytes, row.PausedMs, row.FinishedAt = fin.Status, fin.Error, fin.SizeBytes, fin.PausedMs, fin.FinishedAt
	return row, err
}

var noRoom = regexp.MustCompile(`dock-snapshot: no-room (\d+) (\d+) (\d+)`)

var snapshotSize = regexp.MustCompile(`dock-snapshot: size (\d+)`)

func (c *Core) snapshotJob(ctx context.Context, ss svcScope, row store.VolumeSnapshot, vols []store.Volume) (int64, time.Duration, string, error) {
	rt, err := c.runtimeFor(ss.env.ServerID)
	if err != nil {
		return 0, 0, "", err
	}
	pause, err := c.runningContainers(ctx, ss, rt)
	if err != nil {
		return 0, 0, "", c.nodeErr(ss.env.ServerID, err)
	}
	spec := node.JobSpec{
		Name:   ss.public().DockerName(fmt.Sprintf("snapshot%d", row.ID)),
		Labels: c.labels(ss, 0), Script: snapshotScript, Pause: pause,
		Env: map[string]string{"SNAPSHOT": strconv.FormatInt(row.ID, 10), "VOLUMES": row.Volumes},
	}
	if row.Trigger == string(apitypes.SnapshotBeforeRestore) {
		spec.Env["REPLACING"] = "1"
	}
	for _, v := range vols {
		spec.Mounts = append(spec.Mounts, node.Mount{Volume: v.DockerName, Path: snapshotVolumesPath + "/" + v.Name, ReadOnly: true})
	}
	start := now()
	out, err := c.runSnapshotJob(ctx, ss.env.ServerID, rt, spec)
	var paused time.Duration
	if len(pause) > 0 {
		paused = now().Sub(start)
	}
	if m := noRoom.FindStringSubmatch(out); m != nil {
		need, _ := strconv.ParseInt(m[1], 10, 64)
		avail, _ := strconv.ParseInt(m[2], 10, 64)
		return 0, paused, out, fmt.Errorf("not enough disk on the server: the snapshot needs %s and %s is free, of which a tenth of the disk stays free; delete old snapshots (`dock volume snapshot delete`) or free disk first",
			humanBytes(need<<10), humanBytes(avail<<10))
	}
	if err != nil {
		return 0, paused, out, err
	}
	m := snapshotSize.FindStringSubmatch(out)
	if m == nil {
		return 0, paused, out, errors.New("the snapshot didn't finish, so nothing was saved; its log shows why")
	}
	kib, _ := strconv.ParseInt(m[1], 10, 64)
	return kib << 10, paused, out, nil
}

// SnapshotLog returns what a failed snapshot's job printed (its last
// 16 KB), as apitypes.BackupLog; empty for one that succeeded. Scope:
// deploy, like a backup's log.
func (c *Core) SnapshotLog(ctx context.Context, a Actor, ref ServiceRef, id int64) (apitypes.BackupLog, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "reading a snapshot's log")
	if err != nil {
		return apitypes.BackupLog{}, err
	}
	snap, err := c.serviceSnapshot(ctx, ss, id)
	if err != nil {
		return apitypes.BackupLog{}, err
	}
	return apitypes.BackupLog{ID: id, Output: snap.Log}, nil
}

func (c *Core) runningContainers(ctx context.Context, ss svcScope, rt node.Runtime) ([]string, error) {
	active, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ctrs, err := rt.ServiceContainers(ctx, c.labels(ss, active.ID))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, ct := range ctrs {
		if ct.State == node.StateRunning {
			ids = append(ids, ct.ID)
		}
	}
	return ids, nil
}

func (c *Core) runSnapshotJob(ctx context.Context, serverID int64, rt node.Runtime, spec node.JobSpec) (string, error) {
	vol := c.snapshotVolume()
	if err := rt.EnsureVolume(ctx, vol, node.Labels{ControlPlane: c.install}); err != nil {
		return "", fmt.Errorf("create the snapshot volume: %w", c.nodeErr(serverID, err))
	}
	spec.Mounts = append(spec.Mounts, node.Mount{Volume: vol, Path: snapshotsPath})
	return c.runToolJob(ctx, serverID, rt, spec)
}

// snapshotLookScript says of each snapshot in $SNAPSHOTS whether its files
// are there or gone.
const snapshotLookScript = `set -eu
for s in $SNAPSHOTS; do if [ -d "` + snapshotsPath + `/$s" ]; then echo "dock-snapshot: there $s"; else echo "dock-snapshot: gone $s"; fi; done
`

var snapshotLookLine = regexp.MustCompile(`(?m)^dock-snapshot: (there|gone) (\d+)$`)

// syncSnapshots copies an environment's snapshots to the server it moves
// to, those of its archived services too, and notes them in p.snapshots:
// the move points only those there and deletes only their files here. One
// without files stays behind instead of failing the move.
func (c *Core) syncSnapshots(ctx context.Context, p *movePart, src, dst node.Runtime) error {
	es, m := p.es, p.m
	p.snapshots = nil
	snaps, err := c.store.ListEnvironmentSnapshotsOn(ctx, store.ListEnvironmentSnapshotsOnParams{EnvironmentID: es.env.ID, ServerID: m.FromServerID})
	if err != nil || len(snaps) == 0 {
		return err
	}
	snaps, gone, err := c.snapshotFiles(ctx, m.FromServerID, src, snaps)
	if err != nil {
		return err
	}
	if len(gone) > 0 {
		c.log.Warn("snapshots without files stay behind", "snapshots", snapshotIDs(gone), "environment", es)
	}
	vol := c.snapshotVolume()
	if err := c.jobrun.EnsureImage(ctx, m.ToServerID, dst, c.cfg.Backup.ResticImage); err != nil {
		return err
	}
	if err := dst.EnsureVolume(ctx, vol, node.Labels{ControlPlane: c.install}); err != nil {
		return fmt.Errorf("create the snapshot volume on the target: %w", c.nodeErr(m.ToServerID, err))
	}
	for _, sn := range snaps {
		svc, err := c.store.GetService(ctx, sn.ServiceID)
		if err != nil {
			return err
		}
		root := fmt.Sprintf("%s/%d", syncVolRoot, sn.ID)
		if _, err := c.syncVolume(ctx, svcScope{es, svc}, m, src, dst, vol, root, syncFinal); err != nil {
			if _, gone := c.store.GetSnapshot(ctx, sn.ID); store.IsNotFound(gone) {
				continue
			}
			return fmt.Errorf("copy snapshot %d of %s: %w", sn.ID, svc.Name, err)
		}
		p.snapshots = append(p.snapshots, sn.ID)
	}
	return nil
}

// dropMovedSnapshots deletes the old server's files of snapshots that
// moved, once their files are seen on the new one. One without files there
// is the old server's again.
func (c *Core) dropMovedSnapshots(ctx context.Context, es envScope, m store.EnvironmentMove, src node.Runtime, moved []store.VolumeSnapshot) error {
	dst, err := c.runtimeFor(m.ToServerID)
	if err != nil {
		return err
	}
	there, gone, err := c.snapshotFiles(ctx, m.ToServerID, dst, moved)
	if err != nil {
		return err
	}
	if len(gone) > 0 {
		ids := make([]int64, len(gone))
		for i, sn := range gone {
			ids[i] = sn.ID
		}
		if err := c.store.MoveSnapshots(ctx, store.MoveSnapshotsParams{ToServerID: m.FromServerID, Ids: ids, FromServerID: m.ToServerID, EnvironmentID: es.env.ID}); err != nil {
			return err
		}
	}
	if len(there) == 0 {
		return nil
	}
	_, err = c.runSnapshotJob(ctx, m.FromServerID, src, node.JobSpec{
		Name:   node.JobName("dock_snapshot_delete"),
		Labels: node.Labels{ControlPlane: c.install}, Script: snapshotDeleteScript,
		Env: map[string]string{"SNAPSHOTS": snapshotIDs(there)},
	})
	return err
}

// snapshotFiles splits snaps into those with files on a server and those
// without. It fails unless the server answers for every one of them.
func (c *Core) snapshotFiles(ctx context.Context, serverID int64, rt node.Runtime, snaps []store.VolumeSnapshot) (there, gone []store.VolumeSnapshot, err error) {
	out, err := c.runSnapshotJob(ctx, serverID, rt, node.JobSpec{
		Name:   node.JobName("dock_snapshot_look"),
		Labels: node.Labels{ControlPlane: c.install}, Script: snapshotLookScript,
		Env: map[string]string{"SNAPSHOTS": snapshotIDs(snaps)},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("look at the snapshots: %w", err)
	}
	says := map[string]string{}
	for _, l := range snapshotLookLine.FindAllStringSubmatch(out, -1) {
		says[l[2]] = l[1]
	}
	for _, sn := range snaps {
		switch says[strconv.FormatInt(sn.ID, 10)] {
		case "there":
			there = append(there, sn)
		case "gone":
			gone = append(gone, sn)
		default:
			return nil, nil, fmt.Errorf("look at the snapshots: the server didn't say whether it has the files of snapshot %d", sn.ID)
		}
	}
	return there, gone, nil
}

// snapshotIDs is snaps' IDs, as the scripts' $SNAPSHOTS takes them.
func snapshotIDs(snaps []store.VolumeSnapshot) string {
	ids := make([]string, len(snaps))
	for i, sn := range snaps {
		ids[i] = strconv.FormatInt(sn.ID, 10)
	}
	return strings.Join(ids, " ")
}

// runSyncJob runs spec in the restic image with the job memory limit,
// for one side of a volume's copy between servers (ADR 0053). A job that
// exits non-zero is an error with the end of stderr, or of its output.
func (c *Core) runSyncJob(ctx context.Context, serverID int64, rt node.Runtime, spec node.JobSpec, stderr *tail) error {
	spec.Image = c.cfg.Backup.ResticImage
	spec.Resources = node.Resources{MemoryBytes: jobrun.MemoryMB << 20, NanoCPUs: 1e9}
	res, err := rt.RunJob(ctx, spec)
	if err != nil {
		return c.nodeErr(serverID, err)
	}
	if res.ExitCode != 0 {
		out := stderr.String()
		if out == "" {
			out = res.Output
		}
		return fmt.Errorf("exit code %d%s", res.ExitCode, jobrun.WithOutput(out))
	}
	return nil
}

// runToolJob runs spec in the restic image, a small Alpine with busybox's
// cp, du and tar, with the job memory limit: snapshots (ADR 0047) and
// moving volumes (ADR 0053). A job that exits non-zero is an error with
// the end of its output.
func (c *Core) runToolJob(ctx context.Context, serverID int64, rt node.Runtime, spec node.JobSpec) (string, error) {
	spec.Image = c.cfg.Backup.ResticImage
	if err := c.jobrun.EnsureImage(ctx, serverID, rt, spec.Image); err != nil {
		return "", err
	}
	spec.Resources = node.Resources{MemoryBytes: jobrun.MemoryMB << 20, NanoCPUs: 1e9}
	res, err := rt.RunJob(ctx, spec)
	if err != nil {
		return res.Output, c.nodeErr(serverID, err)
	}
	if res.ExitCode != 0 {
		return res.Output, fmt.Errorf("exit code %d%s", res.ExitCode, jobrun.WithOutput(res.Output))
	}
	return res.Output, nil
}

// RestoreSnapshot restores snapshot id of a service. A template database
// restores into a new service by default (req.As, default
// <service>-restored): created with the snapshot's credentials, its
// volume filled from the snapshot before its first deploy, the service
// itself untouched. With req.InPlace the service's own volumes are
// replaced: it is stopped, its current data is snapshotted first (the
// restore's safety snapshot, restore it to undo), the snapshot is copied
// in and the release starts again. Services that aren't template
// databases restore in place only. Both run in the background; the
// answer is the restore, running. Scope: deploy.
func (c *Core) RestoreSnapshot(ctx context.Context, a Actor, ref ServiceRef, id int64, req apitypes.RestoreSnapshotRequest) (apitypes.SnapshotRestoreResult, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "restoring a snapshot")
	if err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}
	if err := c.notMoving(ctx, ss.envScope, "restore a snapshot"); err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}
	if err := notArchived(ss.project); err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}
	snap, err := c.serviceSnapshot(ctx, ss, id)
	if err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}
	if snap.Status != string(apitypes.SnapshotReady) {
		return apitypes.SnapshotRestoreResult{}, invalid("snapshot %d is %s; only a ready snapshot restores", id, snap.Status)
	}
	if snap.ServerID != ss.env.ServerID {
		return apitypes.SnapshotRestoreResult{}, invalid("snapshot %d is on another server than %s now; snapshots stay on the server they were taken on", id, ss)
	}
	if _, err := c.runtimeFor(ss.env.ServerID); err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}
	t, isTemplate := dbtemplates.Of(ss.svc)
	if req.InPlace {
		if req.As != "" {
			return apitypes.SnapshotRestoreResult{}, invalid("an in-place restore keeps the service; leave out the new service's name")
		}
		return c.restoreInPlace(ctx, a, ss, snap)
	}
	if !isTemplate {
		return apitypes.SnapshotRestoreResult{}, invalid("%s isn't a template database, so it restores in place only: its volumes are replaced, after a snapshot of what they hold now. Restore with --in-place (in_place: true)", ss)
	}
	return c.restoreIntoNew(ctx, a, ss, t, snap, req.As)
}

func (c *Core) serviceSnapshot(ctx context.Context, ss svcScope, id int64) (store.VolumeSnapshot, error) {
	snap, err := c.store.GetSnapshot(ctx, id)
	if store.IsNotFound(err) || (err == nil && snap.ServiceID != ss.svc.ID) {
		return snap, notFound("%s has no snapshot %d; `dock volume snapshot list` shows them", ss, id)
	}
	return snap, err
}

func snapshotMounts(snap store.VolumeSnapshot, vols []store.Volume, target string) ([]node.Mount, error) {
	var mounts []node.Mount
	for name := range strings.FieldsSeq(snap.Volumes) {
		i := slices.IndexFunc(vols, func(v store.Volume) bool { return v.Name == name })
		if i < 0 {
			return nil, invalid("%s has no volume %s, which snapshot %d holds; add it back first", target, name, snap.ID)
		}
		mounts = append(mounts, node.Mount{Volume: vols[i].DockerName, Path: snapshotVolumesPath + "/" + name})
	}
	return mounts, nil
}

func snapshotRestore(id int64) volumelocks.Restore {
	return volumelocks.Restore{What: fmt.Sprintf("the restore of snapshot %d", id), Watch: "`dock volume snapshot list`"}
}

func (c *Core) restoreInPlace(ctx context.Context, a Actor, ss svcScope, snap store.VolumeSnapshot) (apitypes.SnapshotRestoreResult, error) {
	vols, err := c.appliedVolumes(ctx, ss)
	if err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}
	mounts, err := snapshotMounts(snap, vols, ss.String())
	if err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}

	safety, safetyVols, err := c.startSnapshot(ctx, a, ss, apitypes.SnapshotBeforeRestore, fmt.Sprintf("before restoring snapshot %d", snap.ID), 0)
	if err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}

	if err := c.volumes.LockForRestore(ctx, ss.public(), snapshotRestore(snap.ID)); err != nil {
		c.failSafety(ctx, safety, "something else writes the volumes, so nothing was restored")
		c.claims.Release(ss.svc.ID)
		return apitypes.SnapshotRestoreResult{}, err
	}

	svc, err := c.store.GetService(ctx, ss.svc.ID)
	if err != nil {
		c.volumes.Unlock(ss.svc.ID)
		c.failSafety(ctx, safety, "the service couldn't be read")
		c.claims.Release(ss.svc.ID)
		return apitypes.SnapshotRestoreResult{}, err
	}
	ss.svc = svc
	row, err := c.store.CreateSnapshotRestore(ctx, store.CreateSnapshotRestoreParams{
		SnapshotID: &snap.ID, ServiceID: ss.svc.ID, ToServiceID: ss.svc.ID, InPlace: true, SafetyID: &safety.ID,
		CreatedBy: a.Name, StartedAt: now(),
	})
	if err != nil {
		c.volumes.Unlock(ss.svc.ID)
		c.claims.Release(ss.svc.ID)
		return apitypes.SnapshotRestoreResult{}, err
	}
	c.audit(ctx, a, "snapshot.restore", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("restoring snapshot %d in place; %s stops, and snapshot %d keeps the data it holds now", snap.ID, ss.svc.Name, safety.ID))
	c.goCounted("restoring a snapshot", func() {

		err := caughtErr(c.log, "restoring a snapshot", func() error {
			return c.runRestoreInPlace(c.ctx, ss, snap, safety, safetyVols, mounts)
		})
		if c.ctx.Err() == nil {
			c.pruneSnapshots(c.ctx, ss, 0)
		}

		c.volumes.Unlock(ss.svc.ID)
		c.claims.Release(ss.svc.ID)
		c.finishSnapshotRestore(c.ctx, ss, row, ss.svc.Name, err)
		c.pitr.Active(c.ctx, ss.public(), false, true)
	})
	return apitypes.SnapshotRestoreResult{Restore: toSnapshotRestore(row, map[int64]string{ss.svc.ID: ss.svc.Name})}, nil
}

func (c *Core) runRestoreInPlace(ctx context.Context, ss svcScope, snap, safety store.VolumeSnapshot, safetyVols []store.Volume, mounts []node.Mount) error {
	return c.restoreInPlaceWith(ctx, ss, safety, safetyVols, mounts, "copy the snapshot in", func(ctx context.Context) ([]string, error) {
		return strings.Fields(snap.Volumes), c.copySnapshot(ctx, ss, snap, mounts)
	})
}

func (c *Core) restoreInPlaceWith(ctx context.Context, ss svcScope, safety store.VolumeSnapshot, safetyVols []store.Volume, mounts []node.Mount,
	what string, fill func(context.Context) ([]string, error)) error {
	active, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if err != nil && !store.IsNotFound(err) {
		c.failSafety(ctx, safety, "the service's release couldn't be read")
		return err
	}
	// A service stopped on purpose (ADR 0050) has no container to stop and
	// stays stopped afterwards: its restored data waits for its start.
	running := err == nil && ss.svc.StoppedAt == nil
	// One that had no container already, such as after a restore that failed,
	// starts only on data that was restored, unless its start is still due.
	ran, err := c.hasContainer(ctx, ss)
	if err == nil && !ran {
		var due []int64
		due, err = c.store.ListEnsureRunning(ctx, ss.env.ServerID)
		ran = slices.Contains(due, ss.svc.ID)
	}
	if err != nil {
		c.failSafety(ctx, safety, "the service's containers couldn't be read")
		return c.nodeErr(ss.env.ServerID, err)
	}
	ran = ran && running
	archive, err := c.store.GetPITR(ctx, ss.svc.ID)
	if err == nil || store.IsNotFound(err) {
		err = c.store.StartVolumeReplacement(ctx, store.StartVolumeReplacementParams{
			ServiceID: ss.svc.ID, SafetyID: safety.ID, Archive: archive.Generation, Ran: ran,
		})
	}
	if err != nil {
		c.failSafety(ctx, safety, "the restore couldn't be recorded")
		return err
	}
	if running {
		// Half-restored data mustn't be started on: the restore starts it.
		if err := c.store.DeleteEnsureRunning(ctx, ss.svc.ID); err != nil {
			c.failSafety(ctx, safety, "the service couldn't be stopped")
			return errors.Join(fmt.Errorf("stop %s: %w", ss.svc.Name, err), c.volumesWhole(ctx, ss.svc.ID, ran))
		}
		if err := c.removeReleaseContainers(ctx, ss, active.ID, keepData); err != nil {
			c.failSafety(ctx, safety, "the service couldn't be stopped")
			return errors.Join(fmt.Errorf("stop %s: %w", ss.svc.Name, c.nodeErr(ss.env.ServerID, err)), c.volumesWhole(ctx, ss.svc.ID, ran))
		}
		c.setStatus(ss, apitypes.ServiceStatus{State: apitypes.ServiceStopped})
	}

	settle := func(start bool) error {
		if err := c.volumesWhole(ctx, ss.svc.ID, start); err != nil || !start {
			return err
		}
		// Archived meanwhile, it has none.
		active, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
		if err == nil {
			err = c.restartRelease(ctx, ss, active)
		}
		if err != nil && !store.IsNotFound(err) {
			return fmt.Errorf("start %s again: %w", ss.svc.Name, c.nodeErr(ss.env.ServerID, err))
		}
		return c.store.DeleteEnsureRunning(ctx, ss.svc.ID)
	}
	if err := c.removeLeftovers(ctx, ss, c.runtime(ss.env.ServerID), active.ID); err != nil {
		c.failSafety(ctx, safety, "a leftover container of the service couldn't be removed")
		return errors.Join(fmt.Errorf("remove the leftover containers of %s, so nothing was restored: %w", ss, c.nodeErr(ss.env.ServerID, err)), settle(ran))
	}

	if _, err := c.takeClaimed(ctx, ss, safety, safetyVols, nil); err != nil {
		return errors.Join(fmt.Errorf("snapshot the data it replaces, so nothing was restored: %w", err), settle(ran))
	}
	settleTaken := func(start bool) error {
		c.markReplaced(ctx, ss)
		return settle(start)
	}
	if err := c.expireProposals(ctx, ss.svc.ID); err != nil {
		return errors.Join(fmt.Errorf("expire the changes proposed against the data it replaces, so nothing was restored: %w", err), settleTaken(ran))
	}
	if err := c.pitr.Renew(ctx, ss.public()); err != nil {
		return errors.Join(fmt.Errorf("nothing was restored: %w", err), settleTaken(ran))
	}
	volumes, err := fill(ctx)
	if err != nil {
		back := c.onceThere(ss.env.ServerID, func() error { return c.copySnapshot(ctx, ss, safety, mounts) })
		if back != nil {
			whole, kept := safety.ID, "Dock puts it back when it starts again"
			if c.ctx.Err() == nil {
				whole, kept = c.keepToRestore(ctx, ss, safety.ID, true)
			}
			return fmt.Errorf("%s: %w; and putting the data back from snapshot %d failed too (%w), so %s stays stopped: restore snapshot %d in place again; %s", what, err, safety.ID, back, ss.svc.Name, whole, kept)
		}
		c.archiveAsBefore(ctx, ss, archive.Generation)
		err = errors.Join(fmt.Errorf("%s: %w; the data was put back from snapshot %d", what, err, safety.ID), settleTaken(ran))
		if whole, kept := c.awaited(ctx, ss); whole != 0 {
			return fmt.Errorf("%w, which is what an earlier failed restore left, so %s stays stopped: restore snapshot %d in place again; %s", err, ss.svc.Name, whole, kept)
		}
		return err
	}
	if err := settleTaken(running); err != nil {
		return err
	}
	c.releaseKept(ctx, ss, safety.ID, volumes)
	return nil
}

// markReplaced takes the replacing mark off a service's snapshots: its
// volumes hold one state again. Call it before the service starts on them.
func (c *Core) markReplaced(ctx context.Context, ss svcScope) {
	snaps, err := c.store.ListServiceSnapshots(ctx, store.ListServiceSnapshotsParams{ServiceID: ss.svc.ID, Limit: snapshotListLimit})
	if err == nil {
		_, err = c.runSnapshotJob(ctx, ss.env.ServerID, c.runtime(ss.env.ServerID), node.JobSpec{
			Name:   ss.public().DockerName(node.JobName("replaced")),
			Labels: c.labels(ss, 0), Script: snapshotReplacedScript, Env: map[string]string{"SNAPSHOTS": snapshotIDs(snaps)},
		})
	}
	if err != nil {
		c.log.Warn("mark a service's volumes as replaced", "service", ss.String(), "err", err)
	}
}

// hasContainer reports whether a release of ss has a container, running or
// not.
func (c *Core) hasContainer(ctx context.Context, ss svcScope) (bool, error) {
	ctrs, err := c.runtime(ss.env.ServerID).ServiceContainers(ctx, c.labels(ss, 0))
	return slices.ContainsFunc(ctrs, func(ct node.Container) bool { return ct.Labels.Release != "" }), err
}

// onceThere runs fn, and again when the server it needs is back after
// being offline. It gives up when Dock stops or the server is removed.
func (c *Core) onceThere(serverID int64, fn func() error) error {
	err := fn()
	for isOffline(err) && c.waitForServer(serverID) {
		err = fn()
	}
	return err
}

func (c *Core) waitForServer(serverID int64) bool {
	for c.ctx.Err() == nil {
		ctx, cancel := context.WithTimeout(c.ctx, time.Minute)
		err := c.nodes.WaitOnline(ctx, serverID)
		cancel()
		if err == nil {
			return true
		}
		if _, err := c.store.GetServer(c.ctx, serverID); store.IsNotFound(err) {
			return false
		}
	}
	return false
}

// cutRestore is a restore in place that Dock was killed during, maybe with
// the data half replaced. Nothing else writes the service's volumes or
// starts it until putBackCut put its data back.
type cutRestore struct {
	ss svcScope
	// safety is the snapshot of the data that was being replaced, archive
	// the point-in-time archive it goes on with, and ran whether the
	// service ran on it.
	safety  store.VolumeSnapshot
	archive string
	ran     bool
}

// volumesWhole records that a service's volumes hold one state again, and
// with start that its release must run on them.
func (c *Core) volumesWhole(ctx context.Context, serviceID int64, start bool) error {
	return c.store.Tx(ctx, func(q *store.Queries) error {
		if err := q.EndVolumeReplacement(ctx, serviceID); err != nil || !start {
			return err
		}
		return q.AddEnsureRunning(ctx, serviceID)
	})
}

// findCutRestores settles the in-place restores that a restart of Dock cut
// off. One that hadn't finished its snapshot replaced nothing, so the
// service just starts again. Any other keeps its service locked for
// putBackCut. Call it once, before anything starts a service.
func (c *Core) findCutRestores(ctx context.Context) error {
	rows, err := c.store.ListVolumeReplacements(ctx)
	if err != nil {
		return err
	}
	c.cut = map[int64]cutRestore{}
	for _, r := range rows {
		safety := r.VolumeSnapshot
		if safety.Status != string(apitypes.SnapshotReady) {
			if err := c.volumesWhole(ctx, safety.ServiceID, r.Ran); err != nil {
				return err
			}
			continue
		}
		ss, err := c.scopeOf(ctx, safety.ServiceID)
		if err != nil {
			return err
		}
		c.claims.Claim(ss.svc.ID)
		// A deploy or move that was under way too began after the restore.
		if err := c.volumes.LockForRestore(ctx, ss.public(), volumelocks.Restore{
			What: fmt.Sprintf("putting back snapshot %d after a restore that was cut off", safety.ID), Watch: "`dock status`",
		}); err != nil {
			c.claims.Release(ss.svc.ID)
			if CodeOf(err) == apitypes.CodeInternal {
				return err
			}
			c.log.Error("lock a service whose restore was cut off", "service", ss.String(), "err", err)
			continue
		}
		c.cut[ss.svc.ID] = cutRestore{ss, safety, r.Archive, r.Ran}
	}
	return nil
}

// putBackCut puts the data back that cut-off restores were replacing, and
// starts the services that ran on it, each once its server is there.
func (c *Core) putBackCut() {
	for _, cut := range c.cut {
		c.goCounted("putting data back after a cut-off restore", func() {
			err := caughtErr(c.log, "putting data back after a cut-off restore", func() error {
				return c.onceThere(cut.ss.env.ServerID, func() error { return c.putBack(c.ctx, cut) })
			})
			if c.ctx.Err() != nil {
				return
			}
			ss, summary := cut.ss, fmt.Sprintf("put back the data that a cut-off restore was replacing (snapshot %d)", cut.safety.ID)
			action := "snapshot.restored"
			switch {
			case errors.Is(err, errRestoreEnded):
				action, summary, err = "", "", nil
			case err != nil:
				c.log.Error("put data back after a cut-off restore", "service", ss.String(), "snapshot", cut.safety.ID, "err", err)
				whole, kept := c.keepToRestore(c.ctx, ss, cut.safety.ID, true)
				action = "snapshot.restore_failed"
				summary = fmt.Sprintf("a cut-off restore may have replaced part of the data, and putting it back failed, so %s stays stopped: restore snapshot %d in place; %s. %v", ss.svc.Name, whole, kept, err)
			case !cut.ran:
				if whole, kept := c.awaited(c.ctx, ss); whole != 0 {
					action = "snapshot.restore_failed"
					summary += fmt.Sprintf(", which is what an earlier failed restore left, so %s stays stopped: restore snapshot %d in place; %s", ss.svc.Name, whole, kept)
				}
			}
			c.volumes.Unlock(ss.svc.ID)
			c.claims.Release(ss.svc.ID)
			if action != "" {
				c.audit(c.ctx, System, action, &ss.project, &ss.env, ss.String(), summary)
			}
			if err == nil && cut.ran {
				if err := c.startInterruptedService(c.ctx, ss.svc.ID); err != nil {
					c.log.Error("start a service after a cut-off restore", "service", ss.String(), "err", err)
				}
			}
		})
	}
}

// errRestoreEnded says a restore that looked cut off had ended.
var errRestoreEnded = errors.New("the restore had ended")

func (c *Core) putBack(ctx context.Context, cut cutRestore) error {
	ended := func() error {
		if err := c.volumesWhole(ctx, cut.ss.svc.ID, cut.ran); err != nil {
			c.log.Error("record a cut-off restore as settled", "service", cut.ss.String(), "err", err)
		}
		return errRestoreEnded
	}
	// The restore removed every container before it replaced data. With one,
	// or without the replacing mark, it had ended: Dock's database is an
	// older copy.
	switch has, err := c.hasContainer(ctx, cut.ss); {
	case err != nil:
		return err
	case has:
		return ended()
	}
	vols, err := c.appliedVolumes(ctx, cut.ss)
	if err != nil {
		return err
	}
	mounts, err := snapshotMounts(cut.safety, vols, cut.ss.String())
	if err != nil {
		return err
	}
	switch out, err := c.copySnapshotJob(ctx, cut.ss, cut.safety, mounts, map[string]string{"REPLACING": "1"}); {
	case err != nil:
		return err
	case strings.Contains(out, replacedLine):
		return ended()
	}
	c.archiveAsBefore(ctx, cut.ss, cut.archive)
	c.markReplaced(ctx, cut.ss)
	return c.volumesWhole(ctx, cut.ss.svc.ID, cut.ran)
}

// archiveAsBefore makes a database whose data was put back go on with the
// point-in-time archive it had. Empty is none.
func (c *Core) archiveAsBefore(ctx context.Context, ss svcScope, archive string) {
	if archive == "" {
		return
	}
	if err := c.pitr.ArchiveInto(ctx, ss.public(), archive); err != nil {
		c.log.Warn("go on with the archive of the data that was put back", "service", ss.String(), "err", err)
	}
}

func (c *Core) failSafety(ctx context.Context, safety store.VolumeSnapshot, why string) {
	if err := c.store.FinishSnapshot(ctx, store.FinishSnapshotParams{Status: string(apitypes.SnapshotFailed), Error: why, FinishedAt: new(now()), ID: safety.ID}); err != nil {
		c.log.Error("record snapshot", "snapshot", safety.ID, "err", err)
	}
}

func (c *Core) copySnapshot(ctx context.Context, ss svcScope, snap store.VolumeSnapshot, mounts []node.Mount) error {
	_, err := c.copySnapshotJob(ctx, ss, snap, mounts, map[string]string{})
	return err
}

func (c *Core) copySnapshotJob(ctx context.Context, ss svcScope, snap store.VolumeSnapshot, mounts []node.Mount, env map[string]string) (string, error) {
	rt, err := c.runtimeFor(ss.env.ServerID)
	if err != nil {
		return "", err
	}
	env["SNAPSHOT"], env["VOLUMES"] = strconv.FormatInt(snap.ID, 10), strings.Join(mountNames(mounts), " ")
	return c.runSnapshotJob(ctx, ss.env.ServerID, rt, node.JobSpec{
		Name:   ss.public().DockerName(node.JobName(fmt.Sprintf("restore_snapshot%d", snap.ID))),
		Labels: c.labels(ss, 0), Script: snapshotRestoreScript, Mounts: mounts, Env: env,
	})
}

func mountNames(mounts []node.Mount) []string {
	out := make([]string, len(mounts))
	for i, m := range mounts {
		out[i] = strings.TrimPrefix(m.Path, snapshotVolumesPath+"/")
	}
	return out
}

func (c *Core) restoreIntoNew(ctx context.Context, a Actor, ss svcScope, t dbtemplates.Template, snap store.VolumeSnapshot, as string) (apitypes.SnapshotRestoreResult, error) {
	name := cmp.Or(as, ss.svc.Name+"-restored")
	if err := validName("service", name); err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}
	if strings.Fields(snap.Volumes)[0] != dbtemplates.Volume || len(strings.Fields(snap.Volumes)) != 1 {
		return apitypes.SnapshotRestoreResult{}, invalid("snapshot %d holds volumes %s, not the template's %s alone; restore it in place", snap.ID, snap.Volumes, dbtemplates.Volume)
	}
	keep, err := c.templateLiterals(ctx, ss, t)
	if err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}
	if err := c.notMoving(ctx, ss.envScope, "restore a snapshot"); err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}
	built, err := c.builtImage(ctx, ss, name)
	if err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}
	if err := c.claimWhere(ctx, ss, 0, conflict("a backup, snapshot or restore of %s is running; wait for it to finish", ss), "restore"); err != nil {
		return apitypes.SnapshotRestoreResult{}, err
	}
	to, err := c.createFromTemplate(ctx, a, ss.envScope, name, t, templateOptions{noDeploy: true, keep: keep, from: &ss.svc, built: built})
	if err != nil {
		c.claims.Release(ss.svc.ID)
		return apitypes.SnapshotRestoreResult{}, err
	}

	if err := c.volumes.LockForRestore(ctx, to.public(), snapshotRestore(snap.ID)); err != nil {
		c.claims.Release(ss.svc.ID)
		return apitypes.SnapshotRestoreResult{}, err
	}
	row, err := c.store.CreateSnapshotRestore(ctx, store.CreateSnapshotRestoreParams{
		SnapshotID: &snap.ID, ServiceID: ss.svc.ID, ToServiceID: to.svc.ID, CreatedBy: a.Name, StartedAt: now(),
	})
	if err != nil {
		c.volumes.Unlock(to.svc.ID)
		c.claims.Release(ss.svc.ID)
		return apitypes.SnapshotRestoreResult{}, err
	}
	c.audit(ctx, a, "snapshot.restore", &ss.project, &ss.env, ss.String(), fmt.Sprintf("restoring snapshot %d into new service %s", snap.ID, name))
	c.goCounted("restoring a snapshot into a new service", func() {

		err := caughtErr(c.log, "restoring a snapshot into a new service", func() error { return c.fillFromSnapshot(c.ctx, to, snap) })

		c.volumes.Unlock(to.svc.ID)
		c.claims.Release(ss.svc.ID)
		if err != nil {
			c.finishSnapshotRestore(c.ctx, ss, row, name, err)
			return
		}
		if err := c.deployTemplate(c.ctx, a, to, built, func(ok bool) {
			var err error
			if !ok {
				err = fmt.Errorf("%s failed to start with the snapshot's data; see its release", name)
			}
			c.finishSnapshotRestore(c.ctx, ss, row, name, err)
		}); err != nil {
			c.finishSnapshotRestore(c.ctx, ss, row, name, err)
		}
	})
	svc, err := c.toService(ctx, a, to, apitypes.PendingChanges{})
	names := map[int64]string{ss.svc.ID: ss.svc.Name, to.svc.ID: name}
	return apitypes.SnapshotRestoreResult{Restore: toSnapshotRestore(row, names), Service: &svc}, err
}

func (c *Core) templateLiterals(ctx context.Context, ss svcScope, t dbtemplates.Template) (map[string]string, error) {
	keep, err := c.ownValues(ctx, ss)
	if err != nil {
		return nil, err
	}
	gen, renamed := t.Vars(ss.svc.Name, ""), t.Vars(ss.svc.Name+"-x", "")
	maps.DeleteFunc(keep, func(key, _ string) bool {
		g, ok := gen[key]
		return !ok || strings.Contains(g, "${{") || g != renamed[key]
	})
	return keep, nil
}

// ownValues returns the live values of ss's own variables, references
// unresolved.
func (c *Core) ownValues(ctx context.Context, ss svcScope) (map[string]string, error) {
	vars, err := c.store.ListVariables(ctx, ss.env.ID)
	if err != nil {
		return nil, err
	}
	own := map[string]string{}
	for _, v := range vars {
		if v.ServiceID == nil || *v.ServiceID != ss.svc.ID || v.Value == nil {
			continue
		}
		val, err := c.openValue(v.Value, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
		if err != nil {
			return nil, err
		}
		own[v.Key] = *val
	}
	return own, nil
}

func (c *Core) fillFromSnapshot(ctx context.Context, to svcScope, snap store.VolumeSnapshot) error {
	rt, err := c.runtimeFor(to.env.ServerID)
	if err != nil {
		return err
	}
	vol := to.public().DockerName(dbtemplates.Volume)
	if err := rt.EnsureVolume(ctx, vol, c.labels(to, 0)); err != nil {
		return fmt.Errorf("create volume: %w", c.nodeErr(to.env.ServerID, err))
	}
	return c.copySnapshot(ctx, to, snap, []node.Mount{{Volume: vol, Path: snapshotVolumesPath + "/" + dbtemplates.Volume}})
}

func (c *Core) finishSnapshotRestore(ctx context.Context, ss svcScope, row store.VolumeSnapshotRestore, to string, err error) {
	if row.InPlace {

		c.panel.Forget(ss.svc.ID)
	}
	if ctx.Err() != nil {
		return
	}
	fin := store.FinishSnapshotRestoreParams{Status: string(apitypes.BackupSucceeded), FinishedAt: new(now()), ID: row.ID}
	kept := ""
	if err != nil {
		fin.Status, fin.Error = string(apitypes.BackupFailed), err.Error()
		if !row.InPlace {
			kept = c.restores.Failed(ctx, ss.public(), row.ToServiceID, restore.Into{ID: row.ID, Snapshot: true}, err)
		}
	} else {
		c.restores.Succeeded(ctx, ss.public())
		if !row.InPlace {
			restoreHost{c}.DataAccess(ctx, row.ToServiceID)
		}
	}

	if ferr := c.store.FinishSnapshotRestore(ctx, fin); ferr != nil {
		c.log.Error("record snapshot restore", "restore", row.ID, "err", ferr)
	}
	snapID := deref(row.SnapshotID)
	if err != nil {
		msg := fmt.Sprintf("restoring snapshot %d into %s failed: %v%s", snapID, to, err, kept)
		c.audit(ctx, System, "snapshot.restore_failed", &ss.project, &ss.env, ss.String(), msg)
	} else if row.InPlace {
		c.audit(ctx, System, "snapshot.restored", &ss.project, &ss.env, ss.String(),
			fmt.Sprintf("restored snapshot %d in place; snapshot %d holds the data it replaced", snapID, deref(row.SafetyID)))
	} else {
		t, _ := dbtemplates.Of(ss.svc)
		c.audit(ctx, System, "snapshot.restored", &ss.project, &ss.env, ss.String(),
			fmt.Sprintf("restored snapshot %d into %s; point references at ${{%s.%s}} when it checks out", snapID, to, to, t.Exports[0]))
	}
}

// DeleteSnapshot deletes a snapshot's files and its record. Refused while
// a backup, snapshot or restore of the service runs, or while the server
// that holds it is offline. Scope: deploy.
func (c *Core) DeleteSnapshot(ctx context.Context, a Actor, ref ServiceRef, id int64) error {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "deleting a snapshot")
	if err != nil {
		return err
	}
	snap, err := c.serviceSnapshot(ctx, ss, id)
	if err != nil {
		return err
	}
	if err := c.notMoving(ctx, ss.envScope, "delete a snapshot"); err != nil {
		return err
	}
	if !c.claims.Claim(ss.svc.ID) {
		return conflict("a backup, snapshot or restore of %s is running; delete the snapshot once it finishes", ss)
	}
	defer c.claims.Release(ss.svc.ID)
	if err := c.deleteSnapshots(ctx, snap.ServerID, []store.VolumeSnapshot{snap}); err != nil {
		return err
	}
	c.audit(ctx, a, "snapshot.delete", &ss.project, &ss.env, ss.String(), fmt.Sprintf("deleted snapshot %d (%s)", id, humanBytes(snap.SizeBytes)))
	return nil
}

func (c *Core) deleteSnapshots(ctx context.Context, serverID int64, snaps []store.VolumeSnapshot) error {
	if len(snaps) == 0 {
		return nil
	}
	rt, err := c.runtimeFor(serverID)
	if err != nil {
		return err
	}
	ids := make([]string, len(snaps))
	for i, s := range snaps {
		ids[i] = strconv.FormatInt(s.ID, 10)
	}
	_, err = c.runSnapshotJob(ctx, serverID, rt, node.JobSpec{
		Name:   node.JobName("dock_snapshot_delete"),
		Labels: node.Labels{ControlPlane: c.install}, Script: snapshotDeleteScript,
		Env: map[string]string{"SNAPSHOTS": strings.Join(ids, " ")},
	})
	if err != nil {
		return fmt.Errorf("delete the snapshot's files: %w", err)
	}
	for _, s := range snaps {
		if err := c.store.DeleteSnapshot(ctx, s.ID); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) pruneSnapshots(ctx context.Context, ss svcScope, taken int64) {
	keep, days := c.snapshotKeep()
	rows, err := c.store.ListServiceSnapshots(ctx, store.ListServiceSnapshotsParams{ServiceID: ss.svc.ID, Limit: snapshotListLimit})
	if err != nil {
		c.log.Warn("list snapshots for retention", "service", ss.String(), "err", err)
		return
	}
	cutoff := now().AddDate(0, 0, -days)
	ready, failed := 0, 0
	byServer := map[int64][]store.VolumeSnapshot{}
	for _, r := range rows {
		if r.Kept || r.ReleasedAt != nil && !r.ReleasedAt.Before(cutoff) {
			continue
		}
		status := r.Status
		if r.ID == taken {
			status = string(apitypes.SnapshotReady)
		}
		switch status {
		case string(apitypes.SnapshotReady):
			ready++
			if ready <= keep && !r.StartedAt.Before(cutoff) {
				continue
			}
		case string(apitypes.SnapshotFailed):
			failed++
			if failed <= 1 && !r.StartedAt.Before(cutoff) {
				continue
			}
		default:
			continue
		}
		byServer[r.ServerID] = append(byServer[r.ServerID], r)
	}
	for _, serverID := range slices.Sorted(maps.Keys(byServer)) {
		snaps := byServer[serverID]
		if err := c.deleteSnapshots(ctx, serverID, snaps); err != nil {
			c.log.Warn("prune snapshots", "service", ss.String(), "err", err)
			continue
		}
		c.audit(ctx, System, "snapshot.pruned", &ss.project, &ss.env, ss.String(), fmt.Sprintf("retention deleted %d snapshots (keeps %d, for %d days)", len(snaps), keep, days))
	}
}

func (c *Core) pruneExpiredSnapshots(ctx context.Context) {
	_, days := c.snapshotKeep()
	rows, err := c.store.ListExpiredSnapshots(ctx, store.ListExpiredSnapshotsParams{Before: now().AddDate(0, 0, -days), Max: snapshotListLimit})
	if err != nil || len(rows) == 0 {
		if err != nil {
			c.log.Warn("list expired snapshots", "err", err)
		}
		return
	}
	bySvc := map[int64]bool{}
	for _, r := range rows {
		if bySvc[r.ServiceID] || !c.online(r.ServerID) {
			continue
		}
		bySvc[r.ServiceID] = true
		ss, err := c.scopeOf(ctx, r.ServiceID)
		if err != nil {
			c.log.Warn("prune snapshots", "service", r.ServiceID, "err", err)
			continue
		}
		if !c.claims.Claim(ss.svc.ID) {
			continue
		}
		c.pruneSnapshots(ctx, ss, 0)
		c.claims.Release(ss.svc.ID)
	}
}

func (c *Core) failInterruptedSnapshots(ctx context.Context) error {
	n, err := c.store.FailRunningSnapshots(ctx, store.FailRunningSnapshotsParams{Error: "the daemon restarted while this was running; take it again", FinishedAt: new(now())})
	if err != nil {
		return err
	}
	if n > 0 {
		c.log.Warn("snapshots interrupted by a restart marked failed", "count", n)
	}
	restores, err := c.store.ListRunningSnapshotRestores(ctx)
	if err != nil {
		return err
	}
	for _, r := range restores {
		msg := "the daemon restarted during the restore; restore the snapshot again"
		if r.InPlace {
			msg = fmt.Sprintf("the daemon restarted before the restore replaced anything, so the data is as it was: restore snapshot %d again", deref(r.SnapshotID))
			if safety, err := c.store.GetSnapshot(ctx, deref(r.SafetyID)); err == nil && safety.Status == string(apitypes.SnapshotReady) {
				msg = fmt.Sprintf("the daemon restarted as the restore ended: check the service's data, and restore snapshot %d again if it isn't what you expect", deref(r.SnapshotID))
			}
			if cut, ok := c.cut[r.ServiceID]; ok && cut.ran {
				msg = fmt.Sprintf("the daemon restarted during the restore, so the data it was replacing is put back and the service starts again: then restore snapshot %d again. If the restore was done already, the service keeps the restored data. If it stays stopped, restore snapshot %d in place", deref(r.SnapshotID), deref(r.SafetyID))
			} else if ok {
				msg = fmt.Sprintf("the daemon restarted during the restore, so the data it was replacing is put back, unless the restore was done already, and the service stays stopped, as it was: restore snapshot %d again", deref(r.SnapshotID))
			}
		}
		if err := c.store.FinishSnapshotRestore(ctx, store.FinishSnapshotRestoreParams{Status: string(apitypes.BackupFailed), Error: msg, FinishedAt: new(now()), ID: r.ID}); err != nil {
			return err
		}
		if ss, err := c.scopeOf(ctx, r.ServiceID); err == nil {
			c.audit(ctx, System, "snapshot.restore_failed", &ss.project, &ss.env, ss.String(), msg)
		}
		if !r.InPlace {

			c.restores.Cut(r.ServiceID, r.ToServiceID, restore.Into{ID: r.ID, Snapshot: true})
		}
	}
	return nil
}
