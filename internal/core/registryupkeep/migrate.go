package registryupkeep

import (
	"context"
	"fmt"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Migrate starts moving the registry's images to storage to, for by,
// calls started (with where they come from) once it has the registry,
// and copies in the background: the registry serves the images
// read-only meanwhile, and builds and pulls wait for it. It audits
// registry.migrated or registry.migrate_failed when it ends, and drops
// the old copy once the registry runs on the new one. It is refused
// while a migration, a prune, builds or pulls use the registry, and
// when the images are in to already.
func (s *Service) Migrate(ctx context.Context, to End, by string, started func(from End)) error {
	s.mu.Lock()
	switch {
	case s.migrating():
		s.mu.Unlock()
		return datapanel.Errorf(apitypes.CodeConflict, "the registry's images are moving already; wait for that to finish")
	case s.pruning:
		s.mu.Unlock()
		return datapanel.Errorf(apitypes.CodeConflict, "the registry is being pruned; migrate once that finishes")
	case !s.gate.tryHold(nil):
		s.mu.Unlock()
		return datapanel.Errorf(apitypes.CodeConflict, "builds or pulls are using the registry; migrate once they finish")
	}
	from, err := s.d.Host.Storage(ctx)
	if err == nil && to.Name == from.Name {
		err = datapanel.Errorf(apitypes.CodeValidation, "the registry keeps its images in %s already", from.Name)
	}
	if err != nil {
		s.gate.release()
		s.mu.Unlock()
		return err
	}
	s.migration = &apitypes.RegistryMigration{From: from.Name, To: to.Name, Running: true, StartedAt: time.Now().UTC().Truncate(time.Second)}
	s.migrateIDs = [2]*int64{from.ID, to.ID}
	s.mu.Unlock()
	started(from)
	s.d.Go("moving the registry's images", func() { s.migrate(s.d.Ctx, from, to, by) })
	return nil
}

func (s *Service) migrate(ctx context.Context, from, to End, by string) {
	committed := false
	objects, size, err := s.d.Reg.Migrate(ctx, to.Bucket, s.d.Install, func() error {
		err := s.d.Store.SetRegistryStorage(ctx, store.SetRegistryStorageParams{RegistryStorageID: to.ID, UpdatedBy: by, UpdatedAt: time.Now().UTC()})
		committed = err == nil
		return err
	})
	summary := fmt.Sprintf("moved the registry's images from %s to %s: %d objects, %s", from.Name, to.Name, objects, humanBytes(size))
	if err == nil {
		if derr := s.d.Reg.Drop(ctx, from.Bucket); derr != nil {
			s.d.Log.Warn("registry: remove the old copy", "from", from.Name, "err", derr)
			summary += fmt.Sprintf("; the old copy in %s couldn't be removed (%v), delete it by hand", from.Name, derr)
		}
	}
	s.gate.release()
	s.mu.Lock()
	m := s.migration
	m.Running, m.Objects, m.Bytes = false, objects, size
	t := time.Now().UTC().Truncate(time.Second)
	m.FinishedAt = &t
	if err != nil {
		m.Error = err.Error()
	}
	s.migrateIDs = [2]*int64{}
	s.mu.Unlock()
	switch {
	case err == nil:
		s.d.Log.Info("registry: images moved", "from", from.Name, "to", to.Name, "objects", objects, "bytes", size)
		s.d.Host.Audit(ctx, "registry.migrated", summary)
	case committed:
		s.d.Log.Error("registry: images moved, the registry didn't switch", "to", to.Name, "err", err)
		s.d.Host.Audit(ctx, "registry.migrate_failed", fmt.Sprintf("moved the images to %s, but %v; the copy in %s is kept", to.Name, err, from.Name))
	default:
		s.d.Log.Warn("registry: migration failed", "to", to.Name, "err", err)
		s.d.Host.Audit(ctx, "registry.migrate_failed", fmt.Sprintf("moving the registry's images to %s failed, they stay in %s: %v", to.Name, from.Name, err))
	}
}

// BucketTrouble says what is wrong with the registry's bucket or spool
// (ADR 0084) and what to do, for a push that failed; "" when nothing is.
func BucketTrouble(b *apitypes.RegistryBucket) string {
	switch {
	case b == nil:
		return ""
	case b.Refusing == "spool":
		return fmt.Sprintf("the bucket is too slow, and the %s of pushes waiting on the control plane's disk filled the spool; deploys work again as uploads free it, see `dock registry`", humanBytes(b.WaitingBytes))
	case b.Refusing == "disk":
		return "the control plane's disk is nearly full, so the registry takes no more pushes; free space on it, see `dock registry`"
	case b.State != "healthy":
		return fmt.Sprintf("the bucket is %s: %d of its last %d calls failed or took over 10 s; check the storage provider's status, see `dock registry`", b.State, b.Bad, b.Calls)
	}
	return ""
}

// BucketAlertKey is the key of the platform alert about the registry's
// bucket.
const BucketAlertKey = "registry:bucket"

// BucketChanged raises, updates or resolves the alert about the
// registry's bucket when the storage gateway's view of it changes (ADR
// 0084): degraded or failing from the calls it makes anyway, or refusing
// pushes because the spool or the disk is full.
func (s *Service) BucketChanged(ctx context.Context, b *apitypes.RegistryBucket) {
	if b == nil || b.State == "healthy" && b.Refusing == "" {
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: BucketAlertKey, Resolve: true})
		return
	}
	sev, title := apitypes.SeverityWarning, "The registry's bucket is "+b.State
	msg := fmt.Sprintf("%d of the last %d calls to the bucket failed or took over 10 s. Pushes land on the control plane's disk and upload when the bucket answers, so deploys keep working; %d objects (%s) wait to upload. If it lasts, check the storage provider's status.",
		b.Bad, b.Calls, b.Waiting, humanBytes(b.WaitingBytes))
	switch b.Refusing {
	case "spool":
		sev, title = apitypes.SeverityCritical, "The registry refuses pushes: its spool is full"
		msg = fmt.Sprintf("The bucket is too slow to take what was pushed: %s waits on the control plane's disk, the spool's limit. Builds fail at the push until uploads free space. Check the storage provider's status, or move the images to this server with `dock registry migrate --to local` once the bucket answers.", humanBytes(b.WaitingBytes))
	case "disk":
		sev, title = apitypes.SeverityCritical, "The registry refuses pushes: the disk is nearly full"
		msg = fmt.Sprintf("Less than %d%% of the control plane's disk would stay free, so the registry takes no more pushes; %s of them wait to upload to the bucket. Free space on the disk.", b.DiskMinFreePercent, humanBytes(b.WaitingBytes))
	}
	s.d.Alerts.Signal(ctx, alerts.Signal{
		Key: BucketAlertKey, Kind: apitypes.AlertConnection, Severity: sev,
		Title: title, Message: msg, Command: "dock registry", Target: &apitypes.AlertTarget{Connection: BucketAlertKey},
	})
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
