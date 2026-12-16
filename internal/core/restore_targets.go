package core

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Restore targets (ADR 0095, part 3). A restore into a new service makes
// the service at once and loads it in the background, so until its
// restore succeeded the service doesn't hold the data: nothing may switch
// to it. Whether a service is such a target is read from the restore row
// that names it (a backup's or to a time's restored_to, a snapshot
// restore's to_service_id), never stored on the service. A failed restore
// archives its target under another name, so the name is free for the
// next try, and raises an alert on the service restored from.

type restoreInto struct {
	id     int64
	status apitypes.BackupStatus

	snapshot bool
}

// String names the restore as its list does.
func (r restoreInto) String() string {
	if r.snapshot {
		return fmt.Sprintf("snapshot restore %d", r.id)
	}
	return fmt.Sprintf("restore %d", r.id)
}

func (r restoreInto) watch() string {
	if r.snapshot {
		return "`dock volume snapshot list`"
	}
	return "`dock backup list`"
}

func (c *Core) restoreInto(ctx context.Context, serviceID int64) (r restoreInto, ok bool, err error) {
	b, berr := c.store.GetRestoreInto(ctx, &serviceID)
	if berr != nil && !store.IsNotFound(berr) {
		return restoreInto{}, false, berr
	}
	s, serr := c.store.GetSnapshotRestoreInto(ctx, serviceID)
	if serr != nil && !store.IsNotFound(serr) {
		return restoreInto{}, false, serr
	}
	switch {
	case berr != nil && serr != nil:
		return restoreInto{}, false, nil
	case serr != nil || (berr == nil && !b.StartedAt.Before(s.StartedAt)):
		return restoreInto{id: b.ID, status: apitypes.BackupStatus(b.Status)}, true, nil
	}
	return restoreInto{id: s.ID, status: apitypes.BackupStatus(s.Status), snapshot: true}, true, nil
}

func (c *Core) restoredTarget(ctx context.Context, to svcScope) error {
	r, ok, err := c.restoreInto(ctx, to.svc.ID)
	if err != nil || !ok {
		return err
	}
	switch r.status {
	case apitypes.BackupRunning:
		return conflict("%s is still being restored (%s); switch once it finishes (%s shows it)", to, r, r.watch())
	case apitypes.BackupFailed:
		return invalid("%s's restore failed (%s), so it doesn't hold the data; restore again and switch to that one", to, r)
	default:
		return nil
	}
}

func failedTargetName(name string, r restoreInto) string {
	suffix := fmt.Sprintf("-failed-%d", r.id)
	if r.snapshot {
		suffix = fmt.Sprintf("-failed-s%d", r.id)
	}
	const maxName = 32
	if len(name)+len(suffix) > maxName {
		name = strings.TrimRight(name[:maxName-len(suffix)], "-")
	}
	return name + suffix
}

func (c *Core) restoreTargetFailed(ctx context.Context, from svcScope, toID int64, r restoreInto, cause error) string {
	to, err := c.scopeOf(ctx, toID)
	if err != nil {
		c.log.Error("load a failed restore's target", "service", toID, "err", err)
		return ""
	}
	// A restore drill's throwaway service is the drill's (ADR 0096): it
	// removes it for good and raises its own alert.
	if !r.snapshot && to.svc.Name == from.svc.Name+drillSuffix {
		if run, err := c.store.GetDrillRestore(ctx, store.GetDrillRestoreParams{ServiceID: from.svc.ID, RestoredTo: &toID}); err == nil && run.CreatedBy == System.Name {
			return to.svc.Name
		}
	}
	was, name := to.svc.Name, failedTargetName(to.svc.Name, r)
	var done []archivedService
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if err := q.RenameService(ctx, store.RenameServiceParams{Name: name, ID: toID}); err != nil {
			return err
		}
		as, ok, err := archiveTx(ctx, q, to)
		if CodeOf(err) == apitypes.CodeDeployInProgress {

			c.log.Warn("a failed restore's target is deploying and stays unarchived", "service", to.String())
			return nil
		}
		if ok {
			done = append(done, as)
		}
		return err
	})
	if err != nil {
		c.log.Error("archive a failed restore's target", "service", to.String(), "err", err)
		name = was
	} else if len(done) > 0 {
		c.finishArchive(ctx, done)
	}
	s := restoreFailed(from, r, was, name, cause.Error())
	c.alerting.Signal(ctx, s)
	return name
}

type cutRestore struct {
	from, to int64
	r        restoreInto
}

func (c *Core) restoreCut(from, to int64, r restoreInto) {
	c.backups.mu.Lock()
	c.backups.cut = append(c.backups.cut, cutRestore{from: from, to: to, r: r})
	c.backups.mu.Unlock()
}

func (c *Core) finishCutRestores(ctx context.Context) {
	c.backups.mu.Lock()
	cut := c.backups.cut
	c.backups.cut = nil
	c.backups.mu.Unlock()
	cause := errors.New("the daemon restarted while it was running")
	for _, cr := range cut {
		if ctx.Err() != nil {
			return
		}
		from, err := c.scopeOf(ctx, cr.from)
		if err != nil {
			c.log.Error("load the service a cut-short restore read", "service", cr.from, "err", err)
			continue
		}
		to, err := c.store.GetService(ctx, cr.to)
		if err != nil {
			c.log.Error("load a cut-short restore's target", "service", cr.to, "err", err)
			continue
		}
		kept := c.restoreTargetFailed(ctx, from, cr.to, cr.r, cause)
		if kept == "" || kept == to.Name {
			continue
		}
		action := "backup.restore_failed"
		if cr.r.snapshot {
			action = "snapshot.restore_failed"
		}
		c.audit(ctx, System, action, &from.project, &from.env, from.String(),
			fmt.Sprintf("%s into %s was cut short by a daemon restart; %s is archived as %s for a look, and its name is free to restore again", upperFirst(cr.r.String()), to.Name, to.Name, kept))
	}
}

func keptText(was, kept string) string {
	if kept == "" || kept == was {
		return ""
	}
	return fmt.Sprintf("; it is archived as %s for a look, and its name is free to restore again", kept)
}

func restoreAlertKey(from svcScope) string {
	return "restore:" + alertServiceKey(from.svc.ID, from.project.Name, from.env.Name, from.svc.Name)
}

func restoreFailed(from svcScope, r restoreInto, was, kept, reason string) alerts.Signal {
	p, e, s := from.project.Name, from.env.Name, from.svc.Name
	out := alerts.Signal{
		Key: restoreAlertKey(from), ServiceID: from.svc.ID, ProjectID: from.project.ID,
		Kind: apitypes.AlertBackupFailed, Severity: apitypes.SeverityWarning,
		Title: "Restore of " + serviceKey(p, e, s) + " failed",
		Message: fmt.Sprintf("%s into %s failed: %s. %s doesn't hold the data and is archived as %s; restore again.",
			upperFirst(r.String()), was, strings.TrimRight(strings.TrimSpace(reason), ".:; "), was, kept),
		Command: "dock volume snapshot list " + svcFlags(p, e, s),
		Project: p, Environment: e, Service: s,
	}
	if !r.snapshot {
		out.Command = fmt.Sprintf("dock backup log %d %s", r.id, svcFlags(p, e, s))
		out.Target = &apitypes.AlertTarget{Backup: r.id}
	}
	return out
}

func (c *Core) restoreSucceeded(ctx context.Context, from svcScope) {
	c.alerting.Signal(ctx, alerts.Signal{Key: restoreAlertKey(from), Resolve: true})
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (c *Core) dataAccessAfterRestore(ctx context.Context, serviceID int64) {
	if to, err := c.scopeOf(ctx, serviceID); err == nil {
		_ = c.ensureDataAccess(ctx, to)
	}
}
