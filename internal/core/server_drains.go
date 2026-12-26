package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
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

// serverDrainState has an entry in driving for each drain a goroutine
// works through: whether it was started again meanwhile.
type serverDrainState struct {
	mu      sync.Mutex
	driving map[int64]bool
}

func newServerDrainState() serverDrainState { return serverDrainState{driving: map[int64]bool{}} }

// drive runs pass for drain id, and once more whenever the drain was
// started again meanwhile. After it the next start needs a new goroutine.
func (s *serverDrainState) drive(id int64, pass func()) {
	for again := true; again; {
		pass()
		s.mu.Lock()
		if again = s.driving[id]; again {
			s.driving[id] = false
		} else {
			delete(s.driving, id)
		}
		s.mu.Unlock()
	}
}

var drainBusyWait = 15 * time.Second

// DrainServer drains a server, or with req.DryRun answers with the plan:
// each environment, the server it goes to and its data, and the
// problems that keep it from starting. Nothing starts while the plan has
// a problem. Starting closes the server to every organization, unless
// req.Kind limits what moves. Operators only.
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
		if req.Kind != "" {
			return nil
		}
		return closeServer(ctx, q, srv.ID)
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

// drainLoads is weighedServers for emptying a server: it and every other
// one being emptied are leaving.
func (c *Core) drainLoads(ctx context.Context, serverID int64) ([]serverLoad, map[int64]int64, error) {
	loads, needs, err := c.weighedServers(ctx)
	for i := range loads {
		_, err := c.store.GetOpenServerDrain(ctx, loads[i].server.ID)
		loads[i].leaving = err == nil || loads[i].server.ID == serverID
	}
	return loads, needs, err
}

func (c *Core) planDrain(ctx context.Context, srv store.Server, req apitypes.DrainServerRequest) (drainPlan, error) {
	plan := drainPlan{ServerDrain: apitypes.ServerDrain{Server: srv.Name, Kind: req.Kind, Items: []apitypes.DrainItem{}, Problems: []string{}, Forwards: []apitypes.ServerForward{}}}
	envs, err := c.store.ListDrainableEnvironments(ctx, srv.ID)
	if err != nil {
		return plan, err
	}
	loads, needs, err := c.drainLoads(ctx, srv.ID)
	if err != nil {
		return plan, err
	}
	went := map[int64]store.Server{}
	for _, e := range envs {
		kind := apitypes.EnvironmentKind(e.Kind)
		if req.Kind != "" && kind != req.Kind {
			continue
		}
		es, err := c.envByID(ctx, e.ID)
		if err != nil {
			return plan, err
		}
		together, err := movesTogether(ctx, c.store.Queries, es)
		if err != nil {
			return plan, err
		}
		it := plannedItem{envID: e.ID,
			Project: e.ProjectName, Org: e.OrgSlug, Environment: e.Name, Kind: kind, Status: apitypes.DrainWaiting, Servers: []string{}}
		if _, it.Stateful, err = c.envNeeds(ctx, []envScope{es}, needs); err != nil {
			return plan, err
		}
		at, err := c.drainServers(ctx, together, loads)
		if err != nil {
			return plan, err
		}
		for _, l := range at.open {
			if l.server.ID != srv.ID && l.server.RevokedAt == nil {
				it.Servers = append(it.Servers, l.server.Name)
			}
		}
		to, ok := went[e.ID]
		if !ok {
			mem, _, err := c.envNeeds(ctx, together, needs)
			if err != nil {
				return plan, err
			}
			near, err := c.projectsEnvironments(ctx, together, went)
			if err != nil {
				return plan, err
			}
			if to, err = c.drainTarget(ctx, req, e, at, mem, near); err == nil {
				err = c.checkTogether(ctx, together, srv, to)
			}
			if err == nil {
				err = takeIn(loads, to, together, mem)
			}
			if err != nil {
				it.Problem = err.Error()
			} else {
				for _, g := range together {
					went[g.env.ID] = to
				}
			}
		}
		it.To, it.toID = to.Name, to.ID
		if it.Problem == "" {
			if it.DataBytes, err = c.checkDrainItems(ctx, []envScope{es}, srv, to); err != nil {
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

// projectsEnvironments lists the environments of envs' projects, those
// that went elsewhere as on their new server.
func (c *Core) projectsEnvironments(ctx context.Context, envs []envScope, went map[int64]store.Server) ([]store.Environment, error) {
	var out []store.Environment
	for _, es := range envs {
		all, err := c.store.ListEnvironments(ctx, es.project.ID)
		if err != nil {
			return nil, err
		}
		for _, e := range all {
			if to, ok := went[e.ID]; ok {
				e.ServerID = to.ID
			}
			out = append(out, e)
		}
	}
	return out, nil
}

// envNeeds is the memory the services of envs need (weekMemory.weigh), and
// whether they have volumes.
func (c *Core) envNeeds(ctx context.Context, envs []envScope, needs map[int64]int64) (need int64, stateful bool, err error) {
	for _, es := range envs {
		svcs, err := c.store.ListServices(ctx, es.env.ID)
		if err != nil {
			return 0, false, err
		}
		vols, err := c.store.ListEnvironmentVolumes(ctx, es.env.ID)
		if err != nil {
			return 0, false, err
		}
		for _, s := range svcs {
			need += needs[s.ID]
		}
		stateful = stateful || len(vols) > 0
	}
	return need, stateful, nil
}

// drainPlaces is where environments that move together may go.
type drainPlaces struct {
	envs []envScope
	// on is where the org runs the last of them, and where says it for
	// each, by name.
	on    runsOn
	where []string
	// open are the servers it runs all of them on.
	open []serverLoad
}

// drainServers says which of loads envs, which move together, may go to.
func (c *Core) drainServers(ctx context.Context, envs []envScope, loads []serverLoad) (drainPlaces, error) {
	out := drainPlaces{envs: envs}
	var err error
	if out.open, err = openToOrg(ctx, c.store.Queries, envs[0].project.OrgID, loads); err != nil {
		return out, err
	}
	for _, es := range envs {
		if out.on, err = environmentRunsOn(ctx, c.store.Queries, es.project.OrgID, es.env.Name, es.env.Preview); err != nil {
			return out, err
		}
		names := []string{"any server"}
		if !out.on.any {
			names = nil
			for _, l := range out.on.among(loads) {
				names = append(names, l.server.Name)
			}
		}
		if where := out.on.name + " on " + cmp.Or(strings.Join(names, ", "), "no server"); !slices.Contains(out.where, where) {
			out.where = append(out.where, where)
		}
		out.open = out.on.among(out.open)
	}
	return out, nil
}

// drainTarget is the server for e and those it moves together with: the
// last one the request names for any of them, an environment's own before
// its project's, or else one of open that keeps a fifth of its memory free
// with them, near what else their projects run (near).
func (c *Core) drainTarget(ctx context.Context, req apitypes.DrainServerRequest, e store.ListDrainableEnvironmentsRow, at drainPlaces, mem int64, near []store.Environment) (store.Server, error) {
	var own, projects []string
	for _, g := range at.envs {
		for _, project := range []string{g.project.Name, e.OrgSlug + "/" + g.project.Name} {
			own, projects = append(own, project+"/"+g.env.Name), append(projects, project)
		}
	}
	for _, names := range [][]string{own, projects} {
		for _, t := range slices.Backward(req.Targets) {
			if slices.Contains(names, strings.TrimSpace(t.Project)) {
				return c.loadServer(ctx, strings.TrimSpace(t.To))
			}
		}
	}
	l, ok := pickNear(near, apitypes.EnvironmentKind(e.Kind), withRoom(at.open, mem))
	if !ok {
		return store.Server{}, noDrainTarget(e, at, mem)
	}
	return l.server, nil
}

func noDrainTarget(e store.ListDrainableEnvironmentsRow, at drainPlaces, mem int64) error {
	on := at.on
	if len(at.envs) > 1 {
		together := envNames(at.envs) + " share a database, so they go to one server together, "
		if _, ok := pickServer(at.open); ok {
			return conflict("%sand none that can take them keeps a fifth of its memory free with the %s they need; free some there or add a server", together, humanBytes(mem))
		}
		return conflict("%sand no other server can take them now: one that is online and that organization %s runs each of them on (now %s); an admin of the organization can add one to each (`dock org environment set <environment> --server <name>`, with a --server for each other one to keep)",
			together, e.OrgSlug, strings.Join(at.where, "; "))
	}
	switch {
	case on.any:
		return conflict("no other online server organization %s may use keeps a fifth of its memory free with the %s this one needs; let it use another (`dock server update <name> --allow-org %s`) or add a server",
			e.OrgSlug, humanBytes(mem), e.OrgSlug)
	case on.unlisted:
		return conflict("%s", on.add("<name>"))
	}
	return conflict("no other server organization %s runs %s on can take it now: one that is online and keeps a fifth of its memory free with the %s this one needs; %s",
		e.OrgSlug, on.name, humanBytes(mem), on.add("<name>"))
}

// checkDrainItems checks everything about a drain's move of envs but the
// memory they need, which planDrain adds up over the whole drain, and says
// how much data they have. What is busy now is checked when its turn comes.
func (c *Core) checkDrainItems(ctx context.Context, envs []envScope, from, to store.Server) (int64, error) {
	var all []movingService
	var src, dst node.Runtime
	for _, es := range envs {
		var svcs []movingService
		var err error
		svcs, src, dst, err = c.preflightMove(ctx, es, from, to)
		if CodeOf(err) == apitypes.CodeDeployInProgress || isBusy(err) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		all = append(all, svcs...)
	}
	return c.checkMove(ctx, envs, from, to, src, dst, all, true)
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
	defer c.drains.mu.Unlock()
	if _, ok := c.drains.driving[id]; ok {
		c.drains.driving[id] = true
		return
	}
	c.drains.driving[id] = false
	const what = "draining a server"
	c.goCounted(what, func() {
		c.drains.drive(id, func() {
			err := caughtErr(c.log, what, func() error { return c.driveServerDrain(c.ctx, id) })
			if err != nil && c.ctx.Err() == nil {
				c.log.Error("server drain", "drain", id, "err", err)
			}
		})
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
			coming, err := c.moveComing(ctx, d)
			if err != nil {
				return err
			}
			if coming {
				select {
				case <-ended:
				case <-ctx.Done():
					return ctx.Err()
				}
				continue
			}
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

// moveComing says whether an environment is still moving to the server d
// empties: its move began before the server closed. A drain of one kind
// closes nothing, so it waits for none.
func (c *Core) moveComing(ctx context.Context, d store.ServerDrain) (bool, error) {
	if d.Kind != "" {
		return false, nil
	}
	open, err := c.store.ListOpenEnvironmentMoves(ctx)
	return slices.ContainsFunc(open, func(m store.EnvironmentMove) bool { return m.ToServerID == d.ServerID }), err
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
			if loads, needs, err = c.drainLoads(ctx, d.ServerID); err != nil {
				return added, err
			}
		}
		es, err := c.envByID(ctx, e.ID)
		if err != nil {
			return added, err
		}
		together, err := movesTogether(ctx, c.store.Queries, es)
		if err != nil {
			return added, err
		}
		at, err := c.drainServers(ctx, together, loads)
		if err != nil {
			return added, err
		}
		need, _, err := c.envNeeds(ctx, together, needs)
		if err != nil {
			return added, err
		}
		near, err := c.projectsEnvironments(ctx, together, nil)
		if err != nil {
			return added, err
		}
		// Without room anywhere they are queued all the same: their move is
		// refused and can be skipped.
		kind := apitypes.EnvironmentKind(e.Kind)
		l, ok := pickNear(near, kind, withRoom(at.open, need))
		if !ok {
			l, ok = pickNear(near, kind, at.open)
		}
		to := l.server.ID
		if !ok {
			to = d.ServerID // nowhere to go: ResumeServerDrain looks again
		}
		for _, g := range together {
			if had[g.env.ID] {
				continue
			}
			if err := c.store.AddServerDrainItem(ctx, store.AddServerDrainItemParams{
				DrainID: d.ID, EnvironmentID: g.env.ID, ToServerID: to, Position: int64(len(had)),
			}); err != nil {
				return added, err
			}
			had[g.env.ID] = true
		}
		if to == d.ServerID {
			return true, c.pauseServerDrain(ctx, d, store.ServerDrainItem{EnvironmentID: e.ID}, nil,
				fmt.Sprintf("%s/%s came to the server while it drained: %v", e.ProjectName, e.Name, noDrainTarget(e, at, need)))
		}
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
	stays, err := c.skippedWith(ctx, d, es)
	if err != nil {
		return err
	}
	if stays != "" {
		return c.setDrainItem(ctx, d, it, apitypes.DrainSkipped, nil, "it shares a database with "+stays+", which was skipped")
	}
	to, err := c.store.GetServer(ctx, it.ToServerID)
	if err != nil {
		return err
	}
	m, err := c.beginMove(ctx, es, to, moveOpts{maxHold: int(d.MaxHoldS), drainID: &d.ID, by: d.CreatedBy})
	switch {
	case err == nil || m.ID != 0:
		c.publishServerDrain(ctx, d)
		c.publishServer(ctx, d.ServerID)
		return nil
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

// skippedWith names an environment the drain leaves where it is that would
// move along with es, empty when there is none.
func (c *Core) skippedWith(ctx context.Context, d store.ServerDrain, es envScope) (string, error) {
	together, err := movesTogether(ctx, c.store.Queries, es)
	if err != nil {
		return "", err
	}
	items, err := c.store.ListServerDrainItems(ctx, d.ID)
	if err != nil {
		return "", err
	}
	for _, g := range together {
		if slices.ContainsFunc(items, func(r store.ListServerDrainItemsRow) bool {
			return r.ServerDrainItem.EnvironmentID == g.env.ID && r.ServerDrainItem.Status == string(apitypes.DrainSkipped)
		}) {
			return g.String(), nil
		}
	}
	return "", nil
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

// pauseServerDrain marks it failed, and with it those that move together
// with it.
func (c *Core) pauseServerDrain(ctx context.Context, d store.ServerDrain, it store.ServerDrainItem, moveID *int64, why string) error {
	es, err := c.envByID(ctx, it.EnvironmentID)
	if store.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		together, err := movesTogether(ctx, q, es)
		if err != nil {
			return err
		}
		if err := q.SetServerDrainItem(ctx, store.SetServerDrainItemParams{
			Status: string(apitypes.DrainFailed), MoveID: moveID, Error: why, DrainID: d.ID, EnvironmentID: it.EnvironmentID,
		}); err != nil {
			return err
		}
		items, err := q.ListServerDrainItems(ctx, d.ID)
		if err != nil {
			return err
		}
		for _, other := range items {
			other := other.ServerDrainItem
			waits := other.Status == string(apitypes.DrainWaiting) && slices.ContainsFunc(together, func(g envScope) bool { return g.env.ID == other.EnvironmentID })
			if waits || other.Status == string(apitypes.DrainMoving) {
				if err := q.SetServerDrainItem(ctx, store.SetServerDrainItemParams{
					Status: string(apitypes.DrainFailed), MoveID: other.MoveID, Error: why, DrainID: d.ID, EnvironmentID: other.EnvironmentID,
				}); err != nil {
					return err
				}
			}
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

func withoutServers(m apitypes.EnvironmentMove) apitypes.EnvironmentMove {
	m.From, m.To, m.Error, m.Notes = "", "", "", []string{}
	m.Services = slices.Clone(m.Services)
	for i := range m.Services {
		m.Services[i].Error = ""
	}
	return m
}

func (c *Core) toMove(ctx context.Context, es envScope, m store.EnvironmentMove) (apitypes.EnvironmentMove, error) {
	names, err := c.serverNames(ctx)
	if err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	rows, err := c.store.ListEnvironmentMoveServices(ctx, m.ID)
	if err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	svcs, err := c.store.ListServices(ctx, es.env.ID)
	if err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	svcNames := map[int64]string{}
	for _, s := range svcs {
		svcNames[s.ID] = s.Name
	}
	out := apitypes.EnvironmentMove{
		ID: m.ID, Project: es.project.Name, Environment: es.env.Name, From: names[m.FromServerID], To: names[m.ToServerID],
		MaxHold: int(m.MaxHoldS), Drain: derefOr(m.DrainID),
		Status: apitypes.MoveStatus(m.Status), Step: apitypes.MoveStep(m.Step), Services: []apitypes.MoveService{},
		DowntimeFrom: m.DowntimeFrom, DowntimeTo: m.DowntimeTo, Error: m.Error, Notes: []string{},
		CreatedBy: m.CreatedBy, StartedAt: m.StartedAt, FinishedAt: m.FinishedAt,
	}
	if m.Notes != "" {
		out.Notes = strings.Split(m.Notes, "\n")
	}
	for _, r := range rows {
		out.Services = append(out.Services, apitypes.MoveService{
			Service: svcNames[r.ServiceID], Stateful: r.Stateful, Status: r.Status, CopiedBytes: r.CopiedBytes, Error: r.Error,
			Passes: int(r.Passes), LastPassMS: r.LastPassMs,
		})
	}
	return out, nil
}

func (c *Core) publishMoveRow(ctx context.Context, es envScope, m store.EnvironmentMove) {
	if m.ToEnvironmentID != nil {
		c.publishServiceMoveRow(ctx, m)
		return
	}
	out, err := c.toMove(ctx, es, m)
	if err != nil {
		c.log.Warn("publish a move", "move", m.ID, "err", err)
		return
	}
	c.publishMove(es, out)
}

func (c *Core) publishMove(es envScope, m apitypes.EnvironmentMove) {
	if m.Drain != 0 {
		defer c.publishMoveDrain(c.ctx, m.Drain)
	}
	shown := withoutServers(m)
	for _, e := range []busEvent{{serverStats: true, ev: apitypes.Event{Move: &m}}, {noServers: true, ev: apitypes.Event{Move: &shown}}} {
		e.orgID, e.projectID, e.envID = es.project.OrgID, es.project.ID, es.env.ID
		e.ev.Type, e.ev.Project, e.ev.Environment = apitypes.EventEnvironmentMove, es.project.Name, es.env.Name
		c.bus.publish(e)
	}
}
