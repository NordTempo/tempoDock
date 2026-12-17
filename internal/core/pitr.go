package core

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/walarchive"
)

// Point-in-time restore for Postgres template databases (ADR 0093). While
// it is on, the database's container archives each finished WAL segment
// with archive_command (dock-probe wal-push) to its archiver, a sidecar in
// the template's image that holds the storage keys and uploads it next to
// the backups (dock __wal serve). Base backups run with the backup
// schedule (pitr_backup.go); restores to a time are pitr_restore.go.

const (
	pitrDefaultDays = 7
	pitrMaxDays     = 35
)

const walArchiveTimeout = 60

const archiverMemoryMB = 128

type pitrState struct {
	mu sync.Mutex
	on map[int64]bool

	// first holds the databases whose first base backups are being
	// taken (holdFirstBase); true when asked to look again.
	first map[int64]bool

	leaving map[int64]bool

	ended map[int64]map[string]time.Time

	archivers map[int64]*sync.Mutex

	turns map[int64]*sync.Mutex
}

func (c *Core) holdArchiver(serviceID int64) (release func()) {
	return c.holdOne(&c.pitr.archivers, serviceID)
}

// holdTurn serializes what turns a database's point-in-time restore on or
// off: its row's enabled and the on and leaving marks change together, so
// a turn-off that finishes never undoes a turn-on that came meanwhile.
func (c *Core) holdTurn(serviceID int64) (release func()) {
	return c.holdOne(&c.pitr.turns, serviceID)
}

func (c *Core) holdOne(locks *map[int64]*sync.Mutex, serviceID int64) (release func()) {
	c.pitr.mu.Lock()
	if *locks == nil {
		*locks = map[int64]*sync.Mutex{}
	}
	mu := (*locks)[serviceID]
	if mu == nil {
		mu = &sync.Mutex{}
		(*locks)[serviceID] = mu
	}
	c.pitr.mu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// holdFirstBase claims taking a database's first base backups. When
// another caller holds it, it asks that one to look again once it is
// done (releaseFirstBase) and returns false.
func (c *Core) holdFirstBase(serviceID int64) bool {
	c.pitr.mu.Lock()
	defer c.pitr.mu.Unlock()
	if _, held := c.pitr.first[serviceID]; held {
		c.pitr.first[serviceID] = true
		return false
	}
	if c.pitr.first == nil {
		c.pitr.first = map[int64]bool{}
	}
	c.pitr.first[serviceID] = false
	return true
}

// releaseFirstBase gives up holdFirstBase's claim, unless another caller
// asked to look again meanwhile: then the caller keeps it, and again is
// true.
func (c *Core) releaseFirstBase(serviceID int64) (again bool) {
	c.pitr.mu.Lock()
	defer c.pitr.mu.Unlock()
	if c.pitr.first[serviceID] {
		c.pitr.first[serviceID] = false
		return true
	}
	delete(c.pitr.first, serviceID)
	return false
}

func (c *Core) pitrOn(serviceID int64) bool {
	c.pitr.mu.Lock()
	defer c.pitr.mu.Unlock()
	return c.pitr.on[serviceID]
}

func (c *Core) setPITROn(serviceID int64, on bool) {
	c.pitr.mu.Lock()
	defer c.pitr.mu.Unlock()
	if c.pitr.on == nil {
		c.pitr.on = map[int64]bool{}
	}
	if on {
		c.pitr.on[serviceID] = true
	} else {
		delete(c.pitr.on, serviceID)
	}
}

func (c *Core) setLeaving(serviceID int64, leaving bool) {
	c.pitr.mu.Lock()
	defer c.pitr.mu.Unlock()
	if c.pitr.leaving == nil {
		c.pitr.leaving = map[int64]bool{}
	}
	if leaving {
		c.pitr.leaving[serviceID] = true
	} else {
		delete(c.pitr.leaving, serviceID)
	}
}

func (c *Core) isLeaving(serviceID int64) bool {
	c.pitr.mu.Lock()
	defer c.pitr.mu.Unlock()
	return c.pitr.leaving[serviceID]
}

func (c *Core) takeLeaving(serviceID int64) bool {
	c.pitr.mu.Lock()
	defer c.pitr.mu.Unlock()
	leaving := c.pitr.leaving[serviceID]
	delete(c.pitr.leaving, serviceID)
	return leaving
}

// pitrOffDone finishes turning a database off, now that nothing archives
// any more: its restart without archiving is live, or its old container
// stopped and the restart failed, or nothing had to restart. Until then
// the old container still archives, and at shutdown Postgres hands over
// its last segment, which holds the commits of the last minute. Only now
// the row says off and the archiver goes (ADR 0093). A no-op for any
// other database, and when it was turned on again since.
func (c *Core) pitrOffDone(ctx context.Context, ss svcScope) {
	defer c.holdTurn(ss.svc.ID)()
	if c.isLeaving(ss.svc.ID) {
		c.recordPITROff(ctx, ss)
		c.setLeaving(ss.svc.ID, false)
	}
}

// pitrRow is the database's point-in-time restore row as the window and
// restores see it: not enabled while a turn-off finishes. A finishing
// turn-off writes the row off before it stops leaving, so leaving is read
// first.
func (c *Core) pitrRow(ctx context.Context, serviceID int64) (store.Pitr, error) {
	leaving := c.isLeaving(serviceID)
	row, err := c.store.GetPITR(ctx, serviceID)
	row.Enabled = row.Enabled && !leaving
	return row, err
}

func (c *Core) recordPITROff(ctx context.Context, ss svcScope) {
	if row, err := c.store.GetPITR(ctx, ss.svc.ID); err == nil && row.Enabled {
		if err := c.store.UpsertPITR(ctx, store.UpsertPITRParams{
			ServiceID: row.ServiceID, Enabled: false, Days: row.Days, Generation: row.Generation, ServerID: row.ServerID,
			UpdatedBy: row.UpdatedBy, UpdatedAt: now(),
		}); err != nil {
			c.log.Warn("turn off point-in-time restore", "service", ss.String(), "err", err)
		}
	}
	c.removeArchiver(ctx, ss)
	c.alerting.Signal(ctx, alerts.Signal{Key: pitrAlertKey(ss), Resolve: true})
}

// pitrRestartFailed settles a turn-off whose restart release failed
// (ADR 0093), before the failed deploy brings the old release back. With
// the old container stopped, the turn-off stands: Postgres handed over
// its last segment as it stopped, and whatever starts next starts without
// archiving. With the old container still running (the release failed
// before stopping it, or couldn't stop it), it still archives, and
// removing its archiver would leave Postgres keeping every WAL file on
// the database's disk: point-in-time restore stays on, unbroken, and the
// audit log says the turn-off failed.
func (c *Core) pitrRestartFailed(ctx context.Context, ss svcScope, rel store.Release, oldStopped bool) {
	if oldStopped {
		c.pitrOffDone(ctx, ss)
		return
	}
	unlock := c.holdTurn(ss.svc.ID)
	if !c.takeLeaving(ss.svc.ID) {
		unlock()
		return
	}
	c.setPITROn(ss.svc.ID, true)
	unlock()
	c.audit(ctx, System, "backup.pitr", &ss.project, &ss.env, ss.String(), fmt.Sprintf(
		"point-in-time restore of %s stays on: release %d, the restart that turns it off, failed before %s stopped, so it still archives; turn it off again once what failed the release is fixed",
		ss.svc.Name, rel.Number, ss.svc.Name))
}

func archiverName(ss svcScope) string {
	return fmt.Sprintf("dock_p%d_e%d_s%d_wal", ss.project.ID, ss.env.ID, ss.svc.ID)
}

func archiverHost(serviceID int64) string {
	return "wal-s" + strconv.FormatInt(serviceID, 10) + ".dock"
}

// archiveFlags are the Postgres settings a container archives with.
// wal_recycle=off: a fresh segment is zero-filled, so the unused tail of
// one archive_timeout ends compresses to nothing (ADR 0093).
func archiveFlags(serviceID int64) []string {
	return []string{
		"-c", "archive_mode=on", "-c", "archive_timeout=" + strconv.Itoa(walArchiveTimeout), "-c", "wal_recycle=off",
		"-c", "archive_command=" + node.ProbePath + " wal-push " + archiverHost(serviceID) + ":" + strconv.Itoa(walarchive.Port) + " %p %f",
	}
}

func runsPostgres(cmd string) bool { return strings.Contains(cmd, "docker-entrypoint.sh postgres") }

func (c *Core) addArchiving(spec *node.ContainerSpec, ss svcScope) {
	t, ok := templateOf(ss.svc)
	if !ok || t.database != apitypes.DatabasePostgres || !c.pitrOn(ss.svc.ID) {
		return
	}
	flags := archiveFlags(ss.svc.ID)
	switch {
	case len(spec.Args) > 0:
		spec.Args = append(slices.Clone(spec.Args), flags...)
	case runsPostgres(spec.Cmd):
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
		spec.Health = liveness(releaseConfig{HealthPort: t.port, HealthKind: t.health})
	}
}

func pitrUnavailable(ss svcScope, set store.BackupSetting) string {
	t, ok := templateOf(ss.svc)
	switch {
	case !ok || t.database != apitypes.DatabasePostgres:
		return "point-in-time restore is for Postgres template databases"
	case set.StorageID == nil:
		return "backups are kept on each server, not off-box; move them to a storage connection first (`dock backup move --storage NAME`)"
	case !runsPostgres(ss.svc.StartCommand):
		return "the start command doesn't run docker-entrypoint.sh postgres, so Dock can't add the archive settings to it"
	}
	return ""
}

func (c *Core) walConfig(ctx context.Context, serviceID int64, generation string) (walarchive.Config, error) {
	set, err := c.backupSettings(ctx)
	if err != nil {
		return walarchive.Config{}, err
	}
	if set.StorageID == nil {
		return walarchive.Config{}, invalid("point-in-time restore needs backups on a storage connection; move them there with `dock backup move --storage NAME`")
	}
	conn, err := c.storageByID(ctx, *set.StorageID)
	if err != nil {
		return walarchive.Config{}, err
	}
	b, err := c.bucketOf(conn)
	if err != nil {
		return walarchive.Config{}, err
	}
	repo, err := c.repoOf(ctx, set)
	if err != nil {
		return walarchive.Config{}, err
	}
	archive, err := walarchive.DeriveKey(repo.Password)
	if err != nil {
		return walarchive.Config{}, err
	}

	key, err := walarchive.ServiceKey(archive, serviceID)
	if err != nil {
		return walarchive.Config{}, err
	}
	return walarchive.Config{Bucket: b, Prefix: walarchive.Prefix(set.StoragePath, serviceID, generation), Key: key}, nil
}

func newGeneration() string { return "g" + strconv.FormatInt(now().UnixMilli(), 10) }

func (c *Core) dataVolume(ctx context.Context, ss svcScope) (store.Volume, error) {
	vols, err := c.appliedVolumes(ctx, ss)
	if err != nil {
		return store.Volume{}, err
	}
	for _, v := range vols {
		if v.Name == templateVolume {
			return v, nil
		}
	}
	return store.Volume{}, invalid("%s has no %s volume yet; deploy it first", ss, templateVolume)
}

func (c *Core) archiverSpec(ctx context.Context, ss svcScope, row store.Pitr) (node.SidecarSpec, error) {
	cfg, err := c.walConfig(ctx, ss.svc.ID, row.Generation)
	if err != nil {
		return node.SidecarSpec{}, err
	}
	vol, err := c.dataVolume(ctx, ss)
	if err != nil {
		return node.SidecarSpec{}, err
	}
	return node.SidecarSpec{
		Name: archiverName(ss), Image: jobImage(ss), Labels: c.labels(ss, 0), Env: cfg.Env(nil),
		Args:    []string{node.DockPath, walarchive.Command, "serve", "/pgdata"},
		Network: networkName(ss.envScope), Aliases: []string{archiverHost(ss.svc.ID)},

		Mounts:    []node.Mount{{Volume: vol.DockerName, Path: "/pgdata", ReadOnly: true}},
		Resources: node.Resources{MemoryBytes: archiverMemoryMB << 20, NanoCPUs: 5e8},
		Health: &node.LivenessCheck{
			Port: walarchive.Port, Path: "/health", Interval: 30 * time.Second, Timeout: 5 * time.Second,
			Retries: 3, StartPeriod: 30 * time.Second, StartInterval: 2 * time.Second,
		},
	}, nil
}

func (c *Core) ensureArchiver(ctx context.Context, ss svcScope, row store.Pitr) error {
	defer c.holdArchiver(ss.svc.ID)()
	return c.startArchiver(ctx, ss, row)
}

func (c *Core) keepArchiver(ctx context.Context, ss svcScope) (row store.Pitr, on bool, err error) {
	defer c.holdArchiver(ss.svc.ID)()
	row, err = c.store.GetPITR(ctx, ss.svc.ID)
	if err != nil || !row.Enabled {
		return row, false, nil
	}
	return row, true, c.startArchiver(ctx, ss, row)
}

func (c *Core) startArchiver(ctx context.Context, ss svcScope, row store.Pitr) error {
	rt, err := c.runtimeFor(ss.env.ServerID)
	if err != nil {
		return err
	}
	spec, err := c.archiverSpec(ctx, ss, row)
	if err != nil {
		return err
	}
	if err := rt.EnsureNetwork(ctx, spec.Network, node.Labels{ControlPlane: c.install, Project: spec.Labels.Project, Environment: spec.Labels.Environment}); err != nil {
		return c.nodeErr(ss.env.ServerID, err)
	}
	if err := c.jobrun.EnsureImage(ctx, ss.env.ServerID, rt, spec.Image); err != nil {
		return err
	}
	if err := rt.EnsureSidecar(ctx, spec); err != nil {
		return fmt.Errorf("start the WAL archiver: %w", c.nodeErr(ss.env.ServerID, err))
	}
	if row.ServerID != nil && *row.ServerID != ss.env.ServerID {
		c.removeArchiverFrom(ctx, ss, *row.ServerID)
	}
	if row.ServerID == nil || *row.ServerID != ss.env.ServerID {
		return c.store.SetPITRServer(ctx, store.SetPITRServerParams{ServerID: &ss.env.ServerID, ServiceID: ss.svc.ID})
	}
	return nil
}

func (c *Core) removeArchiverFrom(ctx context.Context, ss svcScope, serverID int64) {
	rt, err := c.runtimeFor(serverID)
	if err == nil {
		err = rt.RemoveSidecar(ctx, archiverName(ss), c.labels(ss, 0))
	}
	if err != nil {
		c.log.Warn("remove the WAL archiver", "service", ss.String(), "server", serverID, "err", err)
	}
}

func (c *Core) removeArchiver(ctx context.Context, ss svcScope) {
	defer c.holdArchiver(ss.svc.ID)()
	row, err := c.store.GetPITR(ctx, ss.svc.ID)
	if err != nil || row.ServerID == nil {
		return
	}
	c.removeArchiverFrom(ctx, ss, *row.ServerID)
	if err := c.store.SetPITRServer(ctx, store.SetPITRServerParams{ServerID: nil, ServiceID: ss.svc.ID}); err != nil {
		c.log.Warn("record the WAL archiver removed", "service", ss.String(), "err", err)
	}
}

// SetPITR turns a Postgres database's point-in-time restore on or off, or
// changes its window (ADR 0093). Operators, like schedules: it costs
// storage. Turning it on or off restarts the database once (a restart
// release with or without the archive settings); on, it starts the
// archiver first and takes a base backup once the database runs. Off is
// stored, and the archiver removed, once nothing archives any more
// (pitrOffDone); a restart that fails with the old container still
// running leaves it on (pitrRestartFailed). Off when it is off already
// restarts nothing, and changes nothing for a database that never had it.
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
	set, err := c.backupSettings(ctx)
	if err != nil {
		return apitypes.ServiceBackups{}, err
	}
	unlock := sync.OnceFunc(c.holdTurn(ss.svc.ID))
	defer unlock()
	cur, err := c.store.GetPITR(ctx, ss.svc.ID)
	exists := err == nil
	if err != nil && !store.IsNotFound(err) {
		return apitypes.ServiceBackups{}, err
	}
	if !exists {
		cur = store.Pitr{ServiceID: ss.svc.ID, Days: pitrDefaultDays}
	}

	leaving := c.isLeaving(ss.svc.ID)
	cur.Enabled = cur.Enabled && !leaving
	next := cur
	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if req.Days != nil {
		if *req.Days < 1 || *req.Days > pitrMaxDays {
			return apitypes.ServiceBackups{}, invalid("days must be between 1 and %d", pitrMaxDays)
		}
		next.Days = int64(*req.Days)
	}
	turnOn, turnOff := next.Enabled && !cur.Enabled, cur.Enabled && !next.Enabled
	if !exists && !next.Enabled {

		return c.serviceBackups(ctx, ss)
	}
	if turnOn {
		if why := pitrUnavailable(ss, set); why != "" {
			return apitypes.ServiceBackups{}, invalid("%s: %s", ss, why)
		}
		if _, err := c.store.GetActiveRelease(ctx, ss.svc.ID); store.IsNotFound(err) {
			return apitypes.ServiceBackups{}, invalid("%s has no active release; deploy it first", ss)
		} else if err != nil {
			return apitypes.ServiceBackups{}, err
		}

		next.Generation = newGeneration()
	}
	next.UpdatedBy, next.UpdatedAt = a.Name, now()
	if turnOn {

		if err := c.ensureArchiver(ctx, ss, next); err != nil {
			return apitypes.ServiceBackups{}, err
		}

		next.ServerID = &ss.env.ServerID
	}
	if err := c.store.UpsertPITR(ctx, store.UpsertPITRParams{

		ServiceID: ss.svc.ID, Enabled: next.Enabled || turnOff || leaving, Days: next.Days, Generation: next.Generation, ServerID: next.ServerID,
		UpdatedBy: next.UpdatedBy, UpdatedAt: next.UpdatedAt,
	}); err != nil {
		return apitypes.ServiceBackups{}, err
	}
	summary := fmt.Sprintf("kept %d days of point-in-time restore", next.Days)
	switch {
	case turnOn:
		summary = fmt.Sprintf("turned on point-in-time restore, %d days", next.Days)
	case turnOff:
		summary = "turned off point-in-time restore; its window ages out"
	}
	if turnOn || turnOff {

		c.setPITROn(ss.svc.ID, next.Enabled)
		c.setLeaving(ss.svc.ID, turnOff)
		unlock()
		restarting, err := c.restartForPITR(ctx, a, ss, turnOff)
		if err != nil {
			release := c.holdTurn(ss.svc.ID)
			if turnOff && c.takeLeaving(ss.svc.ID) {
				c.setPITROn(ss.svc.ID, true)
			}
			release()
			return apitypes.ServiceBackups{}, err
		}
		if turnOff && !restarting {
			c.pitrOffDone(ctx, ss)
		}
	}
	c.audit(ctx, a, "backup.pitr", &ss.project, &ss.env, ss.String(), summary)
	return c.serviceBackups(ctx, ss)
}

func (c *Core) restartForPITR(ctx context.Context, a Actor, ss svcScope, off bool) (restarting bool, err error) {
	active, err := c.restartable(ctx, ss)
	if err != nil {
		return false, err
	}
	if ss.svc.StoppedAt != nil || ss.env.AsleepAt != nil {
		return false, nil
	}
	if _, err := c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourceRestart, from: &active, pitrOff: off}); err != nil {
		return false, fmt.Errorf("restart %s with the new archive settings: %w", ss.svc.Name, err)
	}
	return true, nil
}

func (c *Core) pitrAfterActive(ctx context.Context, ss svcScope, off bool) {
	if !c.pitrOn(ss.svc.ID) {
		if off {
			c.pitrOffDone(ctx, ss)
		}
		return
	}
	_, on, err := c.keepArchiver(ctx, ss)
	if err != nil {
		c.log.Warn("start the WAL archiver", "service", ss.String(), "err", err)
		c.alerting.Signal(ctx, pitrAlert(ss, "its archiver couldn't start: "+err.Error()))
		return
	}
	if !on {
		return
	}
	if !c.holdFirstBase(ss.svc.ID) {
		return
	}
	c.goCounted("the first base backup", func() {
		for {
			c.safely("the first base backup", func() { c.firstBase(c.ctx, ss.svc.ID) })
			if !c.releaseFirstBase(ss.svc.ID) {
				return
			}
		}
	})
}

// firstBase takes the base backup that opens a database's current
// archive generation, unless it has one or point-in-time restore is off.
func (c *Core) firstBase(ctx context.Context, serviceID int64) {
	ss, err := c.scopeOf(ctx, serviceID)
	if err != nil {
		return
	}
	row, err := c.store.GetPITR(ctx, ss.svc.ID)
	if err != nil || !row.Enabled {
		return
	}
	bases, err := c.store.ListPITRBases(ctx, ss.svc.ID)
	if err != nil || slices.ContainsFunc(bases, func(b store.Backup) bool { return b.WalGeneration == row.Generation && b.WalStart != "" }) {
		return
	}
	base, err := c.startBase(ctx, System, ss, "manual")
	if err != nil {
		c.log.Warn("first base backup", "service", ss.String(), "err", err)
		return
	}
	c.runBase(ctx, ss, base)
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

func (c *Core) pitrAfterMove(ctx context.Context) {
	if err := c.store.DetachBaseBackupsWAL(ctx); err != nil {
		c.log.Warn("detach base backups from their WAL", "err", err)
	}
	rows, err := c.store.ListPITR(ctx)
	if err != nil {
		c.log.Warn("point-in-time restore after a move", "err", err)
		return
	}
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		ss, err := c.scopeOf(ctx, r.ServiceID)
		if err != nil {
			continue
		}
		c.pitrNewGeneration(ctx, ss)
		c.pitrAfterActive(ctx, ss, false)
	}
}

func (c *Core) loadPITR(ctx context.Context) error {
	rows, err := c.store.ListPITR(ctx)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Enabled {
			c.setPITROn(r.ServiceID, true)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	c.goCounted("starting the WAL archivers", func() {
		for _, r := range rows {
			c.safely("starting a WAL archiver", func() {
				ss, err := c.scopeOf(c.ctx, r.ServiceID)
				if err != nil {
					return
				}
				switch {
				case !r.Enabled || ss.svc.ArchivedAt != nil:
					c.removeArchiver(c.ctx, ss)
				case c.online(ss.env.ServerID):
					if _, _, err := c.keepArchiver(c.ctx, ss); err != nil {
						c.log.Warn("start the WAL archiver", "service", ss.String(), "err", err)
					}
				}
			})
		}
	})
	return nil
}

func (c *Core) pitrArchived(ctx context.Context, ss svcScope) {
	c.pitr.mu.Lock()
	delete(c.pitr.ended, ss.svc.ID)
	c.pitr.mu.Unlock()
	defer c.holdTurn(ss.svc.ID)()
	if !c.pitrOn(ss.svc.ID) && !c.isLeaving(ss.svc.ID) {
		return
	}
	c.setPITROn(ss.svc.ID, false)
	c.recordPITROff(ctx, ss)
	c.setLeaving(ss.svc.ID, false)
}

func (c *Core) archiverStatus(ctx context.Context, ss svcScope) (walarchive.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rt, err := c.runtimeFor(ss.env.ServerID)
	if err != nil {
		return walarchive.Status{}, err
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return rt.Dial(ctx, node.DialRequest{ContainerID: archiverName(ss), Port: walarchive.Port})
		},
		DisableKeepAlives: true,
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://archiver/status", nil)
	if err != nil {
		return walarchive.Status{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return walarchive.Status{}, fmt.Errorf("the WAL archiver doesn't answer: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var st walarchive.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return walarchive.Status{}, fmt.Errorf("the WAL archiver's status: %w", err)
	}
	return st, nil
}

func (c *Core) pitrInfo(ctx context.Context, ss svcScope, set store.BackupSetting) (*apitypes.PITR, error) {
	if t, ok := templateOf(ss.svc); !ok || t.database != apitypes.DatabasePostgres {
		return nil, nil
	}
	out := &apitypes.PITR{Days: pitrDefaultDays}
	row, err := c.pitrRow(ctx, ss.svc.ID)
	switch {
	case err == nil:

		out.Enabled, out.Days = row.Enabled, int(row.Days)
	case !store.IsNotFound(err):
		return nil, err
	}
	if !out.Enabled {
		out.Unavailable = pitrUnavailable(ss, set)
	}
	bases, err := c.store.ListPITRBases(ctx, ss.svc.ID)
	if err != nil {
		return nil, err
	}
	gens := pitrGenerations(bases, set.Repository)
	for _, g := range gens {
		out.BaseBackups += g.bases
	}
	if len(gens) > 0 {
		out.From = gens[0].first.ConsistentAt
	}
	out.WALBytes = row.WalBytes
	out.UsedBy, out.Deploys = []string{}, []apitypes.PITRDeploy{}
	if out.From != nil {
		if out.UsedBy, out.Deploys, err = c.dbUsers(ctx, ss, *out.From); err != nil {
			return nil, err
		}
	}
	var live *walarchive.Status
	live, out.Archiver = c.archiverLive(ctx, ss, out.Enabled)
	out.Ranges = c.pitrRanges(ctx, ss, row, gens, live)
	if n := len(out.Ranges); n > 0 {
		out.Through = &out.Ranges[n-1].Through
	}
	return out, nil
}

func (c *Core) archiverLive(ctx context.Context, ss svcScope, enabled bool) (live *walarchive.Status, archiver *apitypes.PITRArchiver) {
	if !enabled {
		return nil, nil
	}
	st, err := c.archiverStatus(ctx, ss)
	switch {
	case err == nil:
		return &st, &apitypes.PITRArchiver{
			Healthy: st.Healthy, Problem: st.Problem, Waiting: st.Waiting, WaitingBytes: st.WaitingBytes, OldestWaiting: st.OldestWaiting,
			DiskBytes: st.DiskBytes, DiskFree: st.DiskFree, LastError: st.LastError, LastErrorAt: st.LastErrorAt,
		}
	case ss.svc.StoppedAt != nil:
		return nil, nil
	}
	return &walarchive.Status{}, &apitypes.PITRArchiver{Problem: err.Error()}
}

// pitrGeneration is one archive generation of a database with base
// backups to restore from: one unbroken history (ADR 0093).
type pitrGeneration struct {
	name string

	first, last store.Backup
	bases       int
}

func pitrGenerations(bases []store.Backup, repository string) []pitrGeneration {
	var out []pitrGeneration
	for _, b := range bases {
		if b.WalStart == "" || b.ConsistentAt == nil || b.Repository != repository {
			continue
		}
		if n := len(out); n > 0 && out[n-1].name == b.WalGeneration {
			out[n-1].last = b
			out[n-1].bases++
			continue
		}
		out = append(out, pitrGeneration{name: b.WalGeneration, first: b, last: b, bases: 1})
	}
	return out
}

func (c *Core) pitrRanges(ctx context.Context, ss svcScope, row store.Pitr, gens []pitrGeneration, live *walarchive.Status) []apitypes.PITRRange {
	out := []apitypes.PITRRange{}
	ended := map[string]time.Time{}
	c.pitr.mu.Lock()
	known := c.pitr.ended[ss.svc.ID]
	c.pitr.mu.Unlock()
	for _, g := range gens {
		var through *time.Time
		switch t, ok := known[g.name]; {
		case ok:
			through, ended[g.name] = &t, t
		case g.name != row.Generation || (!row.Enabled && row.ServerID == nil):
			if through = c.archivedThrough(ctx, ss, &g.last); through != nil {
				ended[g.name] = *through
			}
		case live != nil:
			through = live.Through
		default:
			through = c.archivedThrough(ctx, ss, &g.last)
		}
		if through != nil && through.After(*g.first.ConsistentAt) {
			out = append(out, apitypes.PITRRange{From: g.first.ConsistentAt.UTC(), Through: through.UTC()})
		}
	}

	c.pitr.mu.Lock()
	if c.pitr.ended == nil {
		c.pitr.ended = map[int64]map[string]time.Time{}
	}
	if len(ended) == 0 {
		delete(c.pitr.ended, ss.svc.ID)
	} else {
		c.pitr.ended[ss.svc.ID] = ended
	}
	c.pitr.mu.Unlock()
	return out
}

func (c *Core) archivedThrough(ctx context.Context, ss svcScope, base *store.Backup) *time.Time {
	if base == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cfg, err := c.walConfig(ctx, ss.svc.ID, base.WalGeneration)
	if err != nil {
		return nil
	}
	ix, err := walarchive.List(ctx, cfg)
	if err != nil {
		c.log.Warn("list the WAL archive", "service", ss.String(), "err", err)
		return nil
	}
	cov, err := ix.Cover(base.WalStart, base.WalSegmentBytes)
	if err != nil || cov.Last == "" || !cov.Through.After(*base.ConsistentAt) {
		return nil
	}
	return &cov.Through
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

func pitrAlertKey(ss svcScope) string {
	return "pitr:" + alertServiceKey(ss.svc.ID, ss.project.Name, ss.env.Name, ss.svc.Name)
}

func pitrAlert(ss svcScope, problem string) alerts.Signal {
	svc := serviceKey(ss.project.Name, ss.env.Name, ss.svc.Name)
	return alerts.Signal{
		Key: pitrAlertKey(ss), ServiceID: ss.svc.ID, ProjectID: ss.project.ID, Kind: apitypes.AlertBackupFailed, Severity: apitypes.SeverityWarning,
		Title: "Archiving of " + svc + " is behind",
		Message: fmt.Sprintf("Point-in-time archiving of %s is behind: %s. Postgres keeps every WAL file it couldn't archive, so its disk fills until archiving catches up; "+
			"fix the backup storage, or turn point-in-time restore off (`dock backup pitr off`), which restarts it without archiving and frees the space.",
			ss.svc.Name, strings.TrimRight(problem, ". ")),
		Command: "dock backup list " + svcFlags(ss.project.Name, ss.env.Name, ss.svc.Name),
		Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name,
	}
}

func (c *Core) onArchiverEvent(ctx context.Context, serverID int64, ev node.ContainerEvent) {
	if ev.Action != "health_status" {
		return
	}
	id, err := strconv.ParseInt(ev.Labels.Service, 10, 64)
	if err != nil {
		return
	}
	ss, err := c.scopeOf(ctx, id)
	if err != nil || ss.env.ServerID != serverID {
		return
	}
	if !c.pitrOn(id) && !c.isLeaving(id) {
		return
	}
	switch ev.Health {
	case node.HealthHealthy:
		c.alerting.Signal(ctx, alerts.Signal{Key: pitrAlertKey(ss), Resolve: true})
	case node.HealthUnhealthy:
		problem := "its archiver's health check fails"
		if st, err := c.archiverStatus(ctx, ss); err != nil {
			problem = err.Error()
		} else if st.Problem != "" {
			problem = st.Problem
		}
		c.alerting.Signal(ctx, pitrAlert(ss, problem))
	}
}
