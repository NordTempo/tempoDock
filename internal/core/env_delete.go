package core

import (
	"context"
	"fmt"
	"slices"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// DeleteEnvironment deletes an environment for good (ADR 0103): its
// services are archived (routes removed, containers stopped), then on
// its server its containers, network, volumes and volume snapshots go,
// in the analytics store its sites' events, and in Dock every row of it
// (store.DeleteEnvironments), which frees its name and its domains'
// hostnames. Closed previews cloned from it go with it. The audit log
// keeps its events; backups stay in their restic repositories, and the
// answer's notes say where.
//
// It takes what deleting a project takes (ADR 0078): an org admin with
// an unlimited scope, a recent sign-in for sessions, the environment's
// name typed again (req.Confirm) and every server it has something on
// online. A token is refused in a locked environment. It refuses the
// project's only environment (archive the project instead), a preview
// (close it instead) and an environment with open previews.
func (c *Core) DeleteEnvironment(ctx context.Context, a Actor, ref EnvRef, req apitypes.DeleteEnvironmentRequest) (apitypes.EnvironmentDeleted, error) {
	const action = "deleting an environment"
	if err := a.requireUnlimited(apitypes.ScopeAdmin, action); err != nil {
		return apitypes.EnvironmentDeleted{}, err
	}
	if err := a.requireRecent(action); err != nil {
		return apitypes.EnvironmentDeleted{}, err
	}
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeAdmin, action)
	if err != nil {
		return apitypes.EnvironmentDeleted{}, err
	}
	p, e := es.project, es.env

	if err := c.holdEnvDelete(ctx, es); err != nil {
		return apitypes.EnvironmentDeleted{}, err
	}
	defer c.envDeletes.Delete(p.ID)
	if req.ID != 0 && req.ID != e.ID {
		return apitypes.EnvironmentDeleted{}, conflict("environment %s is another environment now; refresh it before deleting", es)
	}
	if p.ArchivedAt != nil {
		return apitypes.EnvironmentDeleted{}, invalid("project %s is archived; delete the whole project instead (`dock project delete %s`)", p.Name, p.Name)
	}
	if req.Confirm != e.Name {
		return apitypes.EnvironmentDeleted{}, invalid("type the environment's name, %s, to confirm deleting it and everything in it", e.Name)
	}
	what := "environment " + es.String()
	d, err := c.loadDeletion(ctx, p)
	if err != nil {
		return apitypes.EnvironmentDeleted{}, c.deleteFailed(what, "reading what it has", err, "")
	}
	pvs, err := c.store.ListProjectPreviewEnvironments(ctx, p.ID)
	if err != nil {
		return apitypes.EnvironmentDeleted{}, c.deleteFailed(what, "reading its previews", err, "")
	}
	ids, open := []int64{e.ID}, 0
	for _, pv := range pvs {
		switch {
		case pv.EnvironmentID == e.ID:
			return apitypes.EnvironmentDeleted{}, invalid("%s is a preview environment; close it instead (`dock environment previews close %s -p %s`)", es, e.Name, p.Name)
		case pv.BaseEnvironmentID != e.ID:
		case pv.ClosedAt == nil:
			open++
		default:

			if err := a.checkLock(envScope{p, d.env(pv.EnvironmentID)}, action); err != nil {
				return apitypes.EnvironmentDeleted{}, err
			}
			ids = append(ids, pv.EnvironmentID)
		}
	}
	if open > 0 {
		return apitypes.EnvironmentDeleted{}, conflict("%s has %s cloned from it; close them first (`dock environment previews -p %s` lists them)", es, count(open, "open preview"), p.Name)
	}
	if left := remainingEnvs(d.envs, pvs, e.ID); left == 0 {
		return apitypes.EnvironmentDeleted{}, onlyEnvironment(es)
	}
	d = d.of(what, ids)
	for _, x := range d.envs {
		if err := c.notMoving(ctx, envScope{p, x}, "delete the environment"); err != nil {
			return apitypes.EnvironmentDeleted{}, c.deleteFailed(what, "checking for moves", err, "")
		}
	}

	var claimed []int64
	defer func() {
		for _, id := range claimed {
			c.claims.Release(id)
		}
	}()
	for _, s := range d.svcs {
		if !c.claims.Claim(s.ID) {
			return apitypes.EnvironmentDeleted{}, conflict("a backup, snapshot or restore of %s/%s is running; delete the environment once it finishes", d.scope(s), s.Name)
		}
		claimed = append(claimed, s.ID)
	}

	if err := c.reloadSnapshots(ctx, &d); err != nil {
		return apitypes.EnvironmentDeleted{}, c.deleteFailed(what, "reading its volume snapshots", err, "")
	}
	if err := c.serversOnline(ctx, a, d); err != nil {
		return apitypes.EnvironmentDeleted{}, err
	}

	notes, err := c.archiveForDelete(ctx, d)
	if err != nil {

		return apitypes.EnvironmentDeleted{}, c.deleteFailed(what, "archiving its services", err, "")
	}

	for _, x := range d.envs {
		if err := c.sleepSettled(ctx, x.ID); err != nil {
			return apitypes.EnvironmentDeleted{}, c.deleteFailed(what, "waiting for a wake or sleep to end", err, leftArchived+", but nothing was removed yet; deleting again picks up where this stopped")
		}
	}
	if err := c.removeProjectResources(ctx, a, d); err != nil {
		return apitypes.EnvironmentDeleted{}, c.deleteFailed(what, "removing what it has on its servers", err, leftArchived+"; "+leftRemoving)
	}

	for _, sid := range d.servers() {
		if err := c.applyRoutes(ctx, sid); err != nil {
			return apitypes.EnvironmentDeleted{}, c.deleteFailed(what, "removing its routes", err, leftArchived+"; "+leftRemoved)
		}
	}
	notes = append(notes, c.deleteProjectAnalytics(ctx, d.sites)...)
	gone, err := c.readDeletedAccess(ctx, d)
	if err != nil {
		return apitypes.EnvironmentDeleted{}, c.deleteFailed(what, "reading its tokens and grants", err, leftArchived+"; "+leftRemoved)
	}
	paths, err := c.deleteEnvironmentRows(ctx, es, d)
	if err != nil {
		return apitypes.EnvironmentDeleted{}, c.deleteFailed(what, "deleting its rows", err, leftArchived+"; "+leftRemoved)
	}
	c.endedPaths(ctx, a, paths, d)
	c.afterDelete(ctx, d, gone)
	notes = append(notes, keptBackupNotes(d.backups)...)
	for _, s := range d.svcs {
		c.kickGit(s.ID, true)
	}
	c.reloadSleep(ctx)
	c.kickCloudflare()
	c.dnsConns.Kick()
	c.uptime.Kick()
	c.kickJobs()
	c.backupSched.Kick()
	c.regUpkeep.MaybePrune()
	out := apitypes.EnvironmentDeleted{Project: p.Name, Environment: e.Name, Services: len(d.svcs), Volumes: d.volumes(), Previews: len(ids) - 1, Notes: notes}
	summary := fmt.Sprintf("deleted environment %s for good: %s, %s and their history", e.Name, count(out.Services, "service"), count(out.Volumes, "volume"))
	if out.Previews > 0 {
		summary += ", with " + count(out.Previews, "closed preview")
	}
	c.audit(ctx, a, "environment.delete", &p, &e, es.String(), archiveSummary(summary+"; its activity stays", notes))
	return out, nil
}

const leftArchived = "its services are archived and stopped"

func (c *Core) holdEnvDelete(ctx context.Context, es envScope) error {
	held := false
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		if _, busy := c.envDeletes.LoadOrStore(es.project.ID, true); busy {
			return conflict("another environment of project %s is being deleted; delete %s once that finishes", es.project.Name, es.env.Name)
		}
		held = true
		if err := stillNamed(ctx, q, es); err != nil {
			return err
		}

		moves, err := q.ListOpenEnvironmentMoves(ctx)
		if err != nil || len(moves) == 0 {
			return err
		}
		envs, err := q.ListAllProjectEnvironments(ctx, es.project.ID)
		if err != nil {
			return err
		}
		for _, m := range moves {
			i := slices.IndexFunc(envs, func(e store.Environment) bool {
				return e.ID == m.EnvironmentID || m.ToEnvironmentID != nil && e.ID == *m.ToEnvironmentID
			})
			if i < 0 {
				continue
			}
			return conflict("%s/%s is moving, or services move out of it or into it; delete %s once the move ends", es.project.Name, envs[i].Name, es.env.Name)
		}
		return nil
	})
	if err != nil && held {
		c.envDeletes.Delete(es.project.ID)
	}
	return err
}

func onlyEnvironment(es envScope) error {
	return invalid("%s is the only environment of project %s; create another first, or archive the project (`dock project archive %s`)", es.env.Name, es.project.Name, es.project.Name)
}

func remainingEnvs(envs []store.Environment, pvs []store.ListProjectPreviewEnvironmentsRow, gone int64) int {
	preview := map[int64]bool{}
	for _, pv := range pvs {
		preview[pv.EnvironmentID] = true
	}
	n := 0
	for _, e := range envs {
		if e.ArchivedAt == nil && e.ID != gone && !preview[e.ID] {
			n++
		}
	}
	return n
}

func (c *Core) reloadSnapshots(ctx context.Context, d *deletion) error {
	snaps, err := c.store.ListProjectSnapshots(ctx, d.project.ID)
	if err != nil {
		return err
	}
	svcs := map[int64]bool{}
	for _, s := range d.svcs {
		svcs[s.ID] = true
	}
	d.snaps = slices.DeleteFunc(snaps, func(s store.VolumeSnapshot) bool { return !svcs[s.ServiceID] })
	return nil
}

func (c *Core) archiveForDelete(ctx context.Context, d deletion) ([]string, error) {
	var done []archivedService
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		for _, s := range d.svcs {
			if s.ArchivedAt != nil {
				continue
			}
			as, ok, err := archiveTx(ctx, q, svcScope{d.scope(s), s})
			if err != nil {
				return err
			}
			if ok {
				done = append(done, as)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.dropConnections(ctx, d.envs)
	notes, stopped := c.finishArchive(ctx, done)
	stopped.Wait()
	return notes, nil
}

func (c *Core) deleteEnvironmentRows(ctx context.Context, es envScope, d deletion) (paths []store.ListProjectDomainPathsRow, err error) {
	defer c.alerting.Exclusive()()
	ids := make([]int64, 0, len(d.envs))
	for _, e := range d.envs {
		ids = append(ids, e.ID)
	}
	err = c.store.DeleteEnvironments(ctx, ids, func(q *store.Queries) error {
		now, err := q.GetEnvironment(ctx, es.env.ID)
		if store.IsNotFound(err) {
			return notFound("environment %s not found", es)
		}
		if err != nil {
			return err
		}
		if now.Name != es.env.Name {
			return conflict("environment %s changed meanwhile; refresh it before deleting", es)
		}

		if now.ServerID != d.env(es.env.ID).ServerID {
			return conflict("environment %s moved to another server meanwhile; delete it again", es)
		}
		if _, err := q.GetOpenEnvironmentMove(ctx, es.env.ID); err == nil {
			return conflict("environment %s started moving meanwhile; delete it once the move ends", es)
		} else if !store.IsNotFound(err) {
			return err
		}

		knownSvcs, knownVols := map[int64]bool{}, map[int64]bool{}
		for _, s := range d.svcs {
			knownSvcs[s.ID] = true
		}
		for _, v := range d.vols {
			knownVols[v.ID] = true
		}
		svcs, err := q.ListProjectServices(ctx, es.project.ID)
		if err != nil {
			return err
		}
		inSet := map[int64]bool{}
		for _, s := range svcs {
			if !slices.Contains(ids, s.EnvironmentID) {
				continue
			}
			if !knownSvcs[s.ID] {
				return conflict("service %s was added to %s meanwhile; delete the environment again", s.Name, es)
			}
			inSet[s.ID] = true
		}
		vols, err := q.ListProjectVolumes(ctx, es.project.ID)
		if err != nil {
			return err
		}
		for _, v := range vols {
			if inSet[v.ServiceID] && !v.Pending && !knownVols[v.ID] {
				return conflict("volume %s was added in %s meanwhile; delete the environment again", v.Name, es)
			}
		}
		envs, err := q.ListEnvironments(ctx, es.project.ID)
		if err != nil {
			return err
		}
		pvs, err := q.ListProjectPreviewEnvironments(ctx, es.project.ID)
		if err != nil {
			return err
		}

		for _, pv := range pvs {
			switch {
			case pv.BaseEnvironmentID != es.env.ID || slices.Contains(ids, pv.EnvironmentID):
			case pv.ClosedAt == nil:
				return conflict("a preview of %s opened meanwhile; close it, then delete again", es)
			default:
				return conflict("a preview of %s was made meanwhile; delete the environment again", es)
			}
		}
		if remainingEnvs(envs, pvs, es.env.ID) == 0 {
			return onlyEnvironment(es)
		}
		if paths, err = q.ListProjectDomainPaths(ctx, es.project.ID); err != nil {
			return err
		}
		return d.leaveImages(ctx, q)
	})
	if err != nil {
		return nil, err
	}
	c.forgetDeleted(d)
	c.purgeServiceCounts()
	return paths, nil
}

func (d deletion) leaveImages(ctx context.Context, q *store.Queries) error {
	for _, e := range d.envs {
		if err := q.LeaveEnvironmentImages(ctx, e.ID); err != nil {
			return err
		}
	}
	return nil
}

func switchServer(ctx context.Context, q *store.Queries, envID, to int64) error {
	if err := q.LeaveEnvironmentImages(ctx, envID); err != nil {
		return err
	}
	return q.SetEnvironmentServer(ctx, store.SetEnvironmentServerParams{ServerID: to, ID: envID})
}
