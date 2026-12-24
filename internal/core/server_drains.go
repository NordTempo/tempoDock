package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Draining a server (ADR 0063): every environment on it, or every one of
// a kind, moves to other servers without downtime, one at a time, so the
// server can take a kind off, go into maintenance or be removed. A drain
// is a list in server_drain_items that a goroutine works through: each
// item's move is an ordinary environment move (env_move.go) with the
// drain's ID. A failed move leaves its environment where it was and
// pauses the drain until an operator retries or skips it; a restart, or
// a server coming back, picks a running drain up again.

type serverDrainState struct {
	mu      sync.Mutex
	driving map[int64]bool
}

func newServerDrainState() serverDrainState { return serverDrainState{driving: map[int64]bool{}} }

var drainBusyWait = 15 * time.Second

// DrainServer drains a server, or with req.DryRun answers with the plan:
// each environment, the server it goes to and its data, and the
// problems that keep it from starting. Nothing starts while the plan has
// a problem. Starting stops the server taking new environments (of the
// kind, for a kind drain). Operators only.
func (c *Core) DrainServer(ctx context.Context, a Actor, name string, req apitypes.DrainServerRequest) (apitypes.ServerDrain, error) {
	if err := a.requirePlatform(ServersManage, "draining a server"); err != nil {
		return apitypes.ServerDrain{}, err
	}
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	switch req.Kind {
	case "", apitypes.KindProduction, apitypes.KindNonProduction:
	default:
		return apitypes.ServerDrain{}, invalid("kind must be production or non_production, or empty for every environment")
	}
	hold, err := maxHold(req.MaxHold)
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	if d, err := c.store.GetOpenServerDrain(ctx, srv.ID); err == nil {
		return apitypes.ServerDrain{}, conflict("server %s is draining already (drain %d); follow it with `dock server drain %s --status`", srv.Name, d.ID, srv.Name)
	} else if !store.IsNotFound(err) {
		return apitypes.ServerDrain{}, err
	}
	plan, err := c.planDrain(ctx, srv, req)
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	plan.MaxHold = hold
	if req.DryRun {
		return plan.ServerDrain, nil
	}
	if len(plan.Problems) > 0 {
		return plan.ServerDrain, invalid("server %s can't drain as planned: %s", srv.Name, strings.Join(plan.Problems, "; "))
	}
	var row store.ServerDrain
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		row, err = q.CreateServerDrain(ctx, store.CreateServerDrainParams{
			ServerID: srv.ID, Kind: string(req.Kind), MaxHoldS: int64(hold), CreatedBy: a.Name, StartedAt: now(),
		})
		if store.IsUnique(err) {
			return conflict("server %s is draining already", srv.Name)
		}
		if err != nil {
			return err
		}
		for i, it := range plan.Items {
			if err := q.AddServerDrainItem(ctx, store.AddServerDrainItemParams{
				DrainID: row.ID, EnvironmentID: it.envID, ToServerID: it.toID, Position: int64(i),
			}); err != nil {
				return err
			}
		}
		current, err := q.GetServer(ctx, srv.ID)
		if err != nil {
			return err
		}
		p := serverPlacement(current)
		switch req.Kind {
		case apitypes.KindProduction:
			p.AcceptsProduction = false
		case apitypes.KindNonProduction:
			p.AcceptsNonProduction = false
		default:
			p.DisabledForPlacement = true
		}
		_, err = q.UpdateServerPlacement(ctx, p)
		return err
	})
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	what := "every environment"
	if req.Kind != "" {
		what = "its " + kindWords(req.Kind) + " environments"
	}
	c.audit(ctx, a.platform(), "server.drain", nil, nil, "server "+srv.Name,
		fmt.Sprintf("draining server %s: %s (%d) move to other servers", srv.Name, what, len(plan.Items)))
	c.publishServer(ctx, srv.ID)
	c.startServerDrain(row.ID)
	return c.serverDrain(ctx, row)
}

type plannedItem struct {
	apitypes.DrainItem
	envID, toID int64
}

type drainPlan struct {
	apitypes.ServerDrain
	Items []plannedItem
}

func (c *Core) planDrain(ctx context.Context, srv store.Server, req apitypes.DrainServerRequest) (drainPlan, error) {
	plan := drainPlan{ServerDrain: apitypes.ServerDrain{Server: srv.Name, Kind: req.Kind, Items: []apitypes.DrainItem{}, Problems: []string{}, Forwards: []apitypes.ServerForward{}}}
	envs, err := c.store.ListDrainableEnvironments(ctx, srv.ID)
	if err != nil {
		return plan, err
	}
	loads, needs, err := c.weighedServers(ctx)
	if err != nil {
		return plan, err
	}
	for i := range loads {
		if loads[i].server.ID == srv.ID {
			loads[i].server.DisabledForPlacement = true
		} else if _, err := c.store.GetOpenServerDrain(ctx, loads[i].server.ID); err == nil {
			loads[i].server.DisabledForPlacement = true
		}
	}
	projects := map[int64][]store.Environment{}
	for _, e := range envs {
		kind := apitypes.EnvironmentKind(e.Kind)
		if req.Kind != "" && kind != req.Kind {
			continue
		}
		es, err := c.envByID(ctx, e.ID)
		if err != nil {
			return plan, err
		}
		it := plannedItem{envID: e.ID,
			Project: e.ProjectName, Org: e.OrgSlug, Environment: e.Name, Kind: kind, Status: apitypes.DrainWaiting}
		mem, stateful, err := c.envNeeds(ctx, e.ID, needs)
		if err != nil {
			return plan, err
		}
		it.Stateful = stateful
		if _, ok := projects[e.ProjectID]; !ok {
			if projects[e.ProjectID], err = c.store.ListEnvironments(ctx, e.ProjectID); err != nil {
				return plan, err
			}
		}
		on, open, err := c.drainServers(ctx, e, loads)
		if err != nil {
			return plan, err
		}
		it.Servers = []string{}
		for _, l := range open {
			if l.server.ID != srv.ID && l.server.RevokedAt == nil {
				it.Servers = append(it.Servers, l.server.Name)
			}
		}
		to, err := c.drainTarget(ctx, req, e, on, mem, open, projects[e.ProjectID])
		if err != nil {
			it.Problem = err.Error()
		} else {
			// The project's next ones go along if they can.
			for i, other := range projects[e.ProjectID] {
				if other.ID == e.ID {
					projects[e.ProjectID][i].ServerID = to.ID
				}
			}
			it.To, it.toID = to.Name, to.ID
			if err = takeIn(loads, to, es, mem); err == nil {
				it.DataBytes, err = c.checkDrainItem(ctx, es, srv, to)
			}
			if err != nil {
				it.Problem = err.Error()
			}
		}
		if it.Problem != "" {
			plan.Problems = append(plan.Problems, fmt.Sprintf("%s/%s: %s", e.ProjectName, e.Name, it.Problem))
		}
		plan.Items = append(plan.Items, it)
		plan.ServerDrain.Items = append(plan.ServerDrain.Items, it.DrainItem)
	}
	return plan, nil
}

// envNeeds is the memory an environment's services need (weighServers), and
// whether it has volumes.
func (c *Core) envNeeds(ctx context.Context, envID int64, needs map[int64]int64) (int64, bool, error) {
	svcs, err := c.store.ListServices(ctx, envID)
	if err != nil {
		return 0, false, err
	}
	vols, err := c.store.ListEnvironmentVolumes(ctx, envID)
	if err != nil {
		return 0, false, err
	}
	var need int64
	for _, s := range svcs {
		need += needs[s.ID]
	}
	return need, len(vols) > 0, nil
}

// drainServers returns where the org runs an environment, and those of
// loads it may go to.
func (c *Core) drainServers(ctx context.Context, e store.ListDrainableEnvironmentsRow, loads []serverLoad) (runsOn, []serverLoad, error) {
	on, err := environmentRunsOn(ctx, c.store.Queries, e.OrgID, e.Name, e.Preview)
	if err != nil {
		return on, nil, err
	}
	open, err := openToOrg(ctx, c.store.Queries, e.OrgID, loads)
	return on, on.among(open), err
}

// drainTarget is the server the request names for an environment, the
// environment's own before its project's, or else one of open that keeps
// a fifth of its memory free with it, near what else its project runs.
func (c *Core) drainTarget(ctx context.Context, req apitypes.DrainServerRequest, e store.ListDrainableEnvironmentsRow, on runsOn, mem int64, open []serverLoad, envs []store.Environment) (store.Server, error) {
	project := e.OrgSlug + "/" + e.ProjectName
	for _, names := range [][]string{{project + "/" + e.Name, e.ProjectName + "/" + e.Name}, {project, e.ProjectName}} {
		for _, t := range req.Targets {
			if slices.Contains(names, strings.TrimSpace(t.Project)) {
				return c.loadServer(ctx, strings.TrimSpace(t.To))
			}
		}
	}
	kind := apitypes.EnvironmentKind(e.Kind)
	l, err := pickNear(envs, kind, withRoom(open, mem))
	if err != nil {
		return store.Server{}, noDrainTarget(e, on, mem)
	}
	return l.server, nil
}

func noDrainTarget(e store.ListDrainableEnvironmentsRow, on runsOn, mem int64) error {
	kind := kindWords(apitypes.EnvironmentKind(e.Kind))
	if on.any {
		return conflict("no other online server takes %s environments of organization %s and keeps a fifth of its memory free with the %s this one needs; let one take them (`dock server update <name> --%s`, and `--allow-org %s` if it is limited to others) or add a server",
			kind, e.OrgSlug, humanBytes(mem), kind, e.OrgSlug)
	}
	return conflict("no other server organization %s runs %s on can take it now: one that is online, takes %s environments and keeps a fifth of its memory free with the %s this one needs; an admin of the organization can add one (`dock org environment set %s --server <name>`, with a --server for each other one to keep)",
		e.OrgSlug, on.name, kind, humanBytes(mem), on.name)
}

// checkDrainItem checks everything about a drain's move but the memory it
// needs, which planDrain adds up over the whole drain.
func (c *Core) checkDrainItem(ctx context.Context, es envScope, from, to store.Server) (int64, error) {
	svcs, src, dst, err := c.preflightMove(ctx, es, from, to)
	if CodeOf(err) == apitypes.CodeDeployInProgress || isBusy(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return c.checkMove(ctx, es, from, to, src, dst, svcs, true)
}

var errWaitable = errors.New("waits")

type busyErr struct{ error }

// Unwrap gives the conflict (its code, CodeOf) and the mark (errors.Is).
func (e busyErr) Unwrap() []error { return []error{e.error, errWaitable} }

func busy(format string, args ...any) error { return busyErr{conflict(format, args...)} }

func isBusy(err error) bool { return errors.Is(err, errWaitable) }

// ServerDrainStatus returns a server's running or latest drain, with the
// ports it forwards. A server that never drained has a drain with ID 0
// and no status, items or forwards: its console page asks for it on
// every visit, so that is an answer, not a not found. Operators only.
func (c *Core) ServerDrainStatus(ctx context.Context, a Actor, name string) (apitypes.ServerDrain, error) {
	if err := a.requirePlatform(PlatformView, "reading a server's drain"); err != nil {
		return apitypes.ServerDrain{}, err
	}
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	d, err := c.store.GetLatestServerDrain(ctx, srv.ID)
	if store.IsNotFound(err) {
		out := apitypes.ServerDrain{Server: srv.Name, Items: []apitypes.DrainItem{}, Problems: []string{}}
		if out.Forwards, err = c.serverForwards(ctx, srv.ID); err != nil {
			return out, err
		}
		if out.Forwards == nil {
			out.Forwards = []apitypes.ServerForward{}
		}
		return out, nil
	}
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	return c.serverDrain(ctx, d)
}

// ResumeServerDrain goes on with a paused drain: the environment that
// failed is tried again, or with req.Skip left where it is. Operators
// only.
func (c *Core) ResumeServerDrain(ctx context.Context, a Actor, name string, req apitypes.ResumeDrainRequest) (apitypes.ServerDrain, error) {
	if err := a.requirePlatform(ServersManage, "draining a server"); err != nil {
		return apitypes.ServerDrain{}, err
	}
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	d, err := c.store.GetOpenServerDrain(ctx, srv.ID)
	if store.IsNotFound(err) {
		return apitypes.ServerDrain{}, notFound("server %s isn't draining", srv.Name)
	}
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	if d.Status != string(apitypes.DrainPaused) {
		return apitypes.ServerDrain{}, conflict("server %s's drain runs already", srv.Name)
	}
	items, err := c.store.ListServerDrainItems(ctx, d.ID)
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		for _, it := range items {
			if it.ServerDrainItem.Status != string(apitypes.DrainFailed) {
				continue
			}
			if !req.Skip && it.ServerDrainItem.ToServerID == d.ServerID {
				// It had nowhere to go: the drain picks a server again.
				if err := q.DeleteServerDrainItem(ctx, store.DeleteServerDrainItemParams{DrainID: d.ID, EnvironmentID: it.ServerDrainItem.EnvironmentID}); err != nil {
					return err
				}
				continue
			}
			st, why := apitypes.DrainWaiting, ""
			if req.Skip {
				st, why = apitypes.DrainSkipped, it.ServerDrainItem.Error
			}
			if err := q.SetServerDrainItem(ctx, store.SetServerDrainItemParams{
				Status: string(st), MoveID: it.ServerDrainItem.MoveID, Error: why, DrainID: d.ID, EnvironmentID: it.ServerDrainItem.EnvironmentID,
			}); err != nil {
				return err
			}
		}
		return q.SetServerDrainStatus(ctx, store.SetServerDrainStatusParams{Status: string(apitypes.DrainRunning), ID: d.ID})
	})
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	verb := "resumed"
	if req.Skip {
		verb = "resumed, skipping the environment that failed,"
	}
	c.audit(ctx, a.platform(), "server.drain", nil, nil, "server "+srv.Name, fmt.Sprintf("draining server %s %s", srv.Name, verb))
	c.startServerDrain(d.ID)
	if d, err = c.store.GetServerDrain(ctx, d.ID); err != nil {
		return apitypes.ServerDrain{}, err
	}
	c.publishServerDrain(ctx, d)
	c.publishServer(ctx, srv.ID)
	return c.serverDrain(ctx, d)
}

// CancelServerDrain stops a drain after the move that runs, which isn't
// cut short: environments not moved yet stay where they are. The server
// keeps not taking new environments until an operator says otherwise.
// Operators only.
func (c *Core) CancelServerDrain(ctx context.Context, a Actor, name string) (apitypes.ServerDrain, error) {
	if err := a.requirePlatform(ServersManage, "draining a server"); err != nil {
		return apitypes.ServerDrain{}, err
	}
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	d, err := c.store.GetOpenServerDrain(ctx, srv.ID)
	if store.IsNotFound(err) {
		return apitypes.ServerDrain{}, notFound("server %s isn't draining", srv.Name)
	}
	if err != nil {
		return apitypes.ServerDrain{}, err
	}
	if err := c.store.SetServerDrainStatus(ctx, store.SetServerDrainStatusParams{
		Status: string(apitypes.DrainCancelled), Error: d.Error, FinishedAt: new(now()), ID: d.ID,
	}); err != nil {
		return apitypes.ServerDrain{}, err
	}
	c.audit(ctx, a.platform(), "server.drain_cancelled", nil, nil, "server "+srv.Name,
		fmt.Sprintf("cancelled the drain of server %s; a move that runs finishes, the rest stay", srv.Name))
	if d, err = c.store.GetServerDrain(ctx, d.ID); err != nil {
		return apitypes.ServerDrain{}, err
	}
	c.publishServerDrain(ctx, d)
	c.publishServer(ctx, srv.ID)
	return c.serverDrain(ctx, d)
}

func (c *Core) resumeServerDrains(ctx context.Context) {
	rows, err := c.store.ListRunningServerDrains(ctx)
	if err != nil {
		c.log.Error("list drains to resume", "err", err)
		return
	}
	for _, d := range rows {
		c.startServerDrain(d.ID)
	}
}

func (c *Core) startServerDrain(id int64) {
	c.drains.mu.Lock()
	if c.drains.driving[id] {
		c.drains.mu.Unlock()
		return
	}
	c.drains.driving[id] = true
	c.drains.mu.Unlock()
	c.goCounted("draining a server", func() {
		defer func() {
			c.drains.mu.Lock()
			delete(c.drains.driving, id)
			c.drains.mu.Unlock()
		}()
		if err := c.driveServerDrain(c.ctx, id); err != nil && c.ctx.Err() == nil {
			c.log.Error("server drain", "drain", id, "err", err)
		}
	})
}

var errDrainWaits = errors.New("waiting for a server to be back")

func (c *Core) driveServerDrain(ctx context.Context, id int64) error {
	for {
		ended := c.moveEnded()
		d, err := c.store.GetServerDrain(ctx, id)
		if err != nil {
			return err
		}
		if d.Status != string(apitypes.DrainRunning) {
			return nil
		}
		items, err := c.store.ListServerDrainItems(ctx, id)
		if err != nil {
			return err
		}
		var next *store.ListServerDrainItemsRow
		for i := range items {
			st := apitypes.DrainItemStatus(items[i].ServerDrainItem.Status)
			if st == apitypes.DrainWaiting || st == apitypes.DrainMoving {
				next = &items[i]
				break
			}
		}
		if next == nil {
			if added, err := c.addDrainLeftovers(ctx, d, items); err != nil || added {
				if err != nil {
					return err
				}
				continue
			}
			return c.finishServerDrain(ctx, d, items)
		}
		it := next.ServerDrainItem
		if it.Status == string(apitypes.DrainMoving) && it.MoveID != nil {
			m, err := c.store.GetEnvironmentMove(ctx, *it.MoveID)
			if err != nil {
				return err
			}
			switch apitypes.MoveStatus(m.Status) {
			case apitypes.MoveSucceeded:
				err = c.setDrainItem(ctx, d, it, apitypes.DrainMoved, it.MoveID, "")
			case apitypes.MoveFailed:
				err = c.pauseServerDrain(ctx, d, it, it.MoveID, fmt.Sprintf("%s/%s didn't move and stays on its server: %s", next.ProjectName, next.EnvironmentName, m.Error))
			default:
				select {
				case <-ended:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if err != nil {
				return err
			}
			continue
		}
		if err := c.startDrainMove(ctx, d, *next); err != nil {
			if errors.Is(err, errDrainWaits) {
				return nil
			}
			return err
		}
	}
}

func (c *Core) addDrainLeftovers(ctx context.Context, d store.ServerDrain, items []store.ListServerDrainItemsRow) (bool, error) {
	envs, err := c.store.ListDrainableEnvironments(ctx, d.ServerID)
	if err != nil {
		return false, err
	}
	had := map[int64]bool{}
	for _, it := range items {
		had[it.ServerDrainItem.EnvironmentID] = true
	}
	var loads []serverLoad
	var needs map[int64]int64
	added := false
	for _, e := range envs {
		if had[e.ID] || (d.Kind != "" && e.Kind != d.Kind) {
			continue
		}
		if loads == nil {
			if loads, needs, err = c.weighedServers(ctx); err != nil {
				return added, err
			}
			for i := range loads {
				if loads[i].server.ID == d.ServerID {
					loads[i].server.DisabledForPlacement = true
				}
			}
		}
		on, open, err := c.drainServers(ctx, e, loads)
		if err != nil {
			return added, err
		}
		need, _, err := c.envNeeds(ctx, e.ID, needs)
		if err != nil {
			return added, err
		}
		others, err := c.store.ListEnvironments(ctx, e.ProjectID)
		if err != nil {
			return added, err
		}
		// Without room anywhere it is queued all the same: its move is
		// refused and can be skipped.
		kind := apitypes.EnvironmentKind(e.Kind)
		l, err := pickNear(others, kind, withRoom(open, need))
		if err != nil {
			l, err = pickNear(others, kind, open)
		}
		to := l.server.ID
		if err != nil {
			to = d.ServerID // nowhere to go: ResumeServerDrain looks again
		}
		if err := c.store.AddServerDrainItem(ctx, store.AddServerDrainItemParams{
			DrainID: d.ID, EnvironmentID: e.ID, ToServerID: to, Position: int64(len(items)),
		}); err != nil {
			return added, err
		}
		if to == d.ServerID {
			return true, c.pauseServerDrain(ctx, d, store.ServerDrainItem{EnvironmentID: e.ID}, nil,
				fmt.Sprintf("%s/%s came to the server while it drained: %v", e.ProjectName, e.Name, noDrainTarget(e, on, need)))
		}
		items = append(items, store.ListServerDrainItemsRow{ServerDrainItem: store.ServerDrainItem{EnvironmentID: e.ID}})
		added = true
	}
	return added, nil
}

var errDrainStopped = errors.New("the drain was paused or cancelled")

func (c *Core) startDrainMove(ctx context.Context, d store.ServerDrain, row store.ListServerDrainItemsRow) error {
	it := row.ServerDrainItem
	es, err := c.envByID(ctx, it.EnvironmentID)
	if store.IsNotFound(err) {
		// Deleted since the plan (ADR 0103), its item with it: the
		// driver reads its queue again.
		return nil
	}
	if err != nil {
		return err
	}
	if es.env.ServerID != d.ServerID || es.env.ArchivedAt != nil || es.project.ArchivedAt != nil {

		return c.setDrainItem(ctx, d, it, apitypes.DrainSkipped, nil, "it isn't on the server any more")
	}
	to, err := c.store.GetServer(ctx, it.ToServerID)
	if err != nil {
		return err
	}
	m, err := c.beginMove(ctx, es, to, moveOpts{maxHold: int(d.MaxHoldS), drainID: &d.ID, by: d.CreatedBy})
	switch {
	case err == nil || m.ID != 0:
		return c.setDrainItem(ctx, d, it, apitypes.DrainMoving, &m.ID, "")
	case errors.Is(err, errDrainStopped):
		return nil
	case CodeOf(err) == apitypes.CodeServerOffline:
		return errDrainWaits
	case CodeOf(err) == apitypes.CodeDeployInProgress || isBusy(err):
		select {
		case <-time.After(drainBusyWait):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.pauseServerDrain(ctx, d, it, nil, fmt.Sprintf("%s/%s can't move: %v", row.ProjectName, row.EnvironmentName, err))
}

func (c *Core) setDrainItem(ctx context.Context, d store.ServerDrain, it store.ServerDrainItem, st apitypes.DrainItemStatus, moveID *int64, why string) error {
	if err := c.store.SetServerDrainItem(ctx, store.SetServerDrainItemParams{
		Status: string(st), MoveID: moveID, Error: why, DrainID: d.ID, EnvironmentID: it.EnvironmentID,
	}); err != nil {
		return err
	}
	c.publishServerDrain(ctx, d)
	c.publishServer(ctx, d.ServerID)
	return nil
}

func (c *Core) pauseServerDrain(ctx context.Context, d store.ServerDrain, it store.ServerDrainItem, moveID *int64, why string) error {
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		if err := q.SetServerDrainItem(ctx, store.SetServerDrainItemParams{
			Status: string(apitypes.DrainFailed), MoveID: moveID, Error: why, DrainID: d.ID, EnvironmentID: it.EnvironmentID,
		}); err != nil {
			return err
		}
		return q.SetServerDrainStatus(ctx, store.SetServerDrainStatusParams{Status: string(apitypes.DrainPaused), Error: why, ID: d.ID})
	})
	if err != nil {
		return err
	}
	name := c.serverName(ctx, d.ServerID)
	c.audit(ctx, System.platform(), "server.drain_paused", nil, nil, "server "+name,
		fmt.Sprintf("the drain of server %s paused: %s; retry with `dock server drain %s --resume`, or skip it with --resume --skip", name, why, name))
	d.Status, d.Error = string(apitypes.DrainPaused), why
	c.publishServerDrain(ctx, d)
	c.publishServer(ctx, d.ServerID)
	return nil
}

func (c *Core) finishServerDrain(ctx context.Context, d store.ServerDrain, items []store.ListServerDrainItemsRow) error {
	if err := c.store.SetServerDrainStatus(ctx, store.SetServerDrainStatusParams{
		Status: string(apitypes.DrainSucceeded), FinishedAt: new(now()), ID: d.ID,
	}); err != nil {
		return err
	}
	moved, skipped := 0, 0
	for _, it := range items {
		switch apitypes.DrainItemStatus(it.ServerDrainItem.Status) {
		case apitypes.DrainMoved:
			moved++
		case apitypes.DrainSkipped:
			skipped++
		default:
		}
	}
	name := c.serverName(ctx, d.ServerID)
	summary := fmt.Sprintf("server %s drained: %d environments moved", name, moved)
	if skipped > 0 {
		summary += fmt.Sprintf(", %d skipped", skipped)
	}
	c.audit(ctx, System.platform(), "server.drained", nil, nil, "server "+name, summary)
	if d, err := c.store.GetServerDrain(ctx, d.ID); err == nil {
		c.publishServerDrain(ctx, d)
	}
	c.publishServer(ctx, d.ServerID)
	return nil
}

func (c *Core) serverName(ctx context.Context, id int64) string {
	if s, err := c.store.GetServer(ctx, id); err == nil {
		return s.Name
	}
	return fmt.Sprintf("#%d", id)
}

func (c *Core) serverDrain(ctx context.Context, d store.ServerDrain) (apitypes.ServerDrain, error) {
	out := apitypes.ServerDrain{
		ID: d.ID, Server: c.serverName(ctx, d.ServerID), Kind: apitypes.EnvironmentKind(d.Kind), Status: apitypes.DrainStatus(d.Status),
		Error: d.Error, Items: []apitypes.DrainItem{}, Problems: []string{}, MaxHold: int(d.MaxHoldS),
		CreatedBy: d.CreatedBy, StartedAt: &d.StartedAt, FinishedAt: d.FinishedAt,
	}
	items, err := c.store.ListServerDrainItems(ctx, d.ID)
	if err != nil {
		return out, err
	}
	for _, r := range items {
		it := apitypes.DrainItem{
			Project: r.ProjectName, Environment: r.EnvironmentName, To: r.ToServerName,
			Status: apitypes.DrainItemStatus(r.ServerDrainItem.Status), Error: r.ServerDrainItem.Error,
		}
		if r.ServerDrainItem.ToServerID == d.ServerID {
			it.To = ""
		}
		if org, err := c.store.GetOrg(ctx, r.OrgID); err == nil {
			it.Org = org.Slug
		}
		if e, err := c.store.GetEnvironment(ctx, r.ServerDrainItem.EnvironmentID); err == nil {
			it.Kind = apitypes.EnvironmentKind(e.Kind)
		}

		if id := r.ServerDrainItem.MoveID; id != nil && (it.Status == apitypes.DrainMoving || it.Status == apitypes.DrainFailed) {
			if m, err := c.store.GetEnvironmentMove(ctx, *id); err == nil {
				if es, err := c.envByID(ctx, m.EnvironmentID); err == nil {
					if mv, err := c.toMove(ctx, es, m); err == nil {
						it.Move = &mv
					}
				}
			}
		}
		out.Items = append(out.Items, it)
	}
	out.Forwards, err = c.serverForwards(ctx, d.ServerID)
	return out, err
}

func (c *Core) serverForwards(ctx context.Context, serverID int64) ([]apitypes.ServerForward, error) {
	rows, err := c.store.ListServerForwardDetails(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.ServerForward, len(rows))
	for i, r := range rows {
		out[i] = apitypes.ServerForward{
			Project: r.ProjectName, Environment: r.EnvironmentName, Service: r.ServiceName, Port: r.HostPort, NowOn: r.NowOn, Since: r.CreatedAt,
		}
	}
	return out, nil
}

func (c *Core) publishServerDrain(ctx context.Context, d store.ServerDrain) {
	out, err := c.serverDrain(ctx, d)
	if err != nil {
		c.log.Warn("publish a drain", "drain", d.ID, "err", err)
		return
	}
	c.bus.publish(busEvent{serverStats: true, ev: apitypes.Event{Type: apitypes.EventServerDrain, Drain: &out}})
}

func (c *Core) publishMoveDrain(ctx context.Context, drainID int64) {
	if d, err := c.store.GetServerDrain(ctx, drainID); err == nil {
		c.publishServerDrain(ctx, d)
	}
}

func (c *Core) drainProgress(ctx context.Context) (map[int64]*apitypes.DrainProgress, error) {
	rows, err := c.store.ListOpenServerDrainProgress(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]*apitypes.DrainProgress, len(rows))
	for _, r := range rows {
		out[r.ServerID] = &apitypes.DrainProgress{
			ID: r.ID, Status: apitypes.DrainStatus(r.Status), Done: int(r.Done), Total: int(r.Total), Error: r.Error,
		}
	}
	return out, nil
}
