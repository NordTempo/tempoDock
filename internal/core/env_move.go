package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Moving an environment to another server (ADRs 0053 and 0063). A move is
// a state machine in environment_moves: prepare, sync, stop, copy, start,
// switch, cleanup. Until the switch the environment is on its source in
// every sense, and a failure (or a restart) rolls back; the switch is one
// transaction, and after it the clean-up only goes forward. A move that
// needs a server that is offline waits for it: the server reconnecting,
// or the daemon starting, picks it up again (resumeMoves).
//
// No write is lost and nothing is refused: volumes copy in live passes
// while the source serves (sync); then the hold starts (stop): Caddy
// holds the environment's requests, every container of it stops cleanly
// on the source, which is the fence after which nothing writes there,
// and the last changes copy and are checked (copy). The target starts,
// the switch points everything at it, and the source forwards what still
// reaches it to the target (forwards.go).
//
// Environments that share a database move together: each has a move of its
// own, and one goroutine takes them all through every step (movePart).

type moveState struct {
	mu sync.Mutex

	driving map[int64]func()
	// again are driven moves to look at once more: a server came back.
	again map[int64]bool

	beginning map[int64]uint64
	begun     uint64

	hook func(id int64, step apitypes.MoveStep)

	beginHook func(id int64)

	deployHook func()

	recovered bool

	held map[int64]bool

	holdEnded chan struct{}

	ended chan struct{}

	holdUnit time.Duration
}

func newMoveState() moveState {
	return moveState{driving: map[int64]func(){}, again: map[int64]bool{}, beginning: map[int64]uint64{}, held: map[int64]bool{}, holdEnded: make(chan struct{}), ended: make(chan struct{}), holdUnit: time.Second}
}

func (c *Core) heldServices() map[int64]bool {
	c.moves.mu.Lock()
	defer c.moves.mu.Unlock()
	return maps.Clone(c.moves.held)
}

func (c *Core) hold(svcs []movingService, on bool) {
	c.moves.mu.Lock()
	defer c.moves.mu.Unlock()
	for _, s := range svcs {
		if on {
			c.moves.held[s.ss.svc.ID] = true
		} else {
			delete(c.moves.held, s.ss.svc.ID)
		}
	}
	if !on {
		close(c.moves.holdEnded)
		c.moves.holdEnded = make(chan struct{})
	}
}

func (c *Core) moveEnded() <-chan struct{} {
	c.moves.mu.Lock()
	defer c.moves.mu.Unlock()
	return c.moves.ended
}

func (c *Core) signalMoveEnded() {
	c.moves.mu.Lock()
	defer c.moves.mu.Unlock()
	close(c.moves.ended)
	c.moves.ended = make(chan struct{})
}

func (c *Core) waitForMove(ctx context.Context, envID int64) (bool, error) {
	waited := false
	for {
		ended := c.moveEnded()
		_, err := c.store.GetOpenEnvironmentMove(ctx, envID)
		if store.IsNotFound(err) {
			return waited, nil
		}
		if err != nil {
			return waited, err
		}
		waited = true
		select {
		case <-ended:
		case <-ctx.Done():
			return waited, ctx.Err()
		}
	}
}

var errMoveWaits = errors.New("waiting for a server to be back")

type movingService struct {
	ss   svcScope
	rel  *store.Release
	vols []store.Volume
	row  store.EnvironmentMoveService
}

func (m movingService) stateful() bool { return len(m.vols) > 0 }

func (m movingService) runs() bool { return m.rel != nil && m.ss.svc.StoppedAt == nil }

// MoveEnvironment moves an environment to another server (ADR 0053). It
// checks everything first and refuses with the reason; then it answers
// with the move, running, and works in the background: progress is
// published as environment_move events, the end audited
// environment.moved or environment.move_failed. Operators only, and a
// locked environment's lock applies.
func (c *Core) MoveEnvironment(ctx context.Context, a Actor, ref EnvRef, req apitypes.MoveEnvironmentRequest) (apitypes.EnvironmentMove, error) {
	const action = "moving an environment"
	if err := a.requirePlatform(ServersManage, action); err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	es, err := c.loadEnv(ctx, a.OrgID, ref)
	if err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	if err := a.checkLock(es, action); err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	if err := notArchived(es.project); err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	envs, err := movesTogether(ctx, c.store.Queries, es)
	if err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	if len(envs) > 1 && !req.Together {
		return apitypes.EnvironmentMove{}, errf(apitypes.CodeMovesTogether, "%s shares a database, so these move together: %s", es, envNames(envs))
	}
	for _, other := range envs {
		if a.checkLock(other, action) != nil {
			// A request is for one environment.
			return apitypes.EnvironmentMove{}, errf(apitypes.CodeForbidden, "%s moves along and is locked, and a request covers one environment: someone who may approve there moves them, or unlocks it for a while (`dock env unlock`)", other)
		}
	}
	to, err := c.loadServer(ctx, strings.TrimSpace(req.To))
	if err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	hold, err := maxHold(req.MaxHold)
	if err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	return c.beginMove(ctx, es, to, moveOpts{maxHold: hold, overMemory: req.OverMemory, by: a.Name, actor: a})
}

func maxHold(s int) (int, error) {
	switch {
	case s == 0:
		return apitypes.DefaultMaxHold, nil
	case s < 5 || s > 600:
		return 0, invalid("the hold budget must be between 5 and 600 seconds")
	}
	return s, nil
}

type moveOpts struct {
	maxHold    int
	overMemory bool
	drainID    *int64
	by         string
	actor      Actor
}

// beginMove checks a move of es, and of the environments it shares
// databases with, to server to and starts it: the pre-flight of ADR 0053,
// then the moves' rows, their audit and their goroutine. MoveEnvironment
// and drains call it, having checked the caller. It answers with es's move.
func (c *Core) beginMove(ctx context.Context, es envScope, to store.Server, o moveOpts) (apitypes.EnvironmentMove, error) {
	var none apitypes.EnvironmentMove
	envs, err := movesTogether(ctx, c.store.Queries, es)
	if err != nil {
		return none, err
	}
	from, err := c.store.GetServer(ctx, es.env.ServerID)
	if err != nil {
		return none, err
	}
	var src, dst node.Runtime
	parts := make([]movePart, len(envs))
	for i, env := range envs {
		if err := c.notMovingData(ctx, env); err != nil {
			return none, err
		}
		if envs[i], err = c.awake(ctx, env, o.by); err != nil {
			return none, err
		}
		parts[i].es = envs[i]
		if parts[i].svcs, src, dst, err = c.preflightMove(ctx, envs[i], from, to); err != nil {
			return none, err
		}
	}
	if err := c.canShareOn(envs, to); err != nil {
		return none, err
	}
	if _, err := c.checkMove(ctx, envs, from, to, src, dst, servicesOf(parts), o.overMemory); err != nil {
		return none, err
	}

	releases := make([]func(), 0, len(parts))
	release := func() {
		for _, end := range releases {
			end()
		}
	}
	for _, p := range parts {
		end, err := c.claimMoving(ctx, p.svcs)
		if err != nil {
			release()
			return none, err
		}
		releases = append(releases, end)
	}
	defer c.beginning(envs)()

	err = c.store.Tx(ctx, func(q *store.Queries) error {
		now, err := movesTogether(ctx, q, es)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(now, envs, func(a, b envScope) bool { return a.env.ID == b.env.ID }) {
			return busy("who shares a database with %s changed while the move was being checked; move the environment again", es)
		}
		if o.drainID != nil {
			d, err := q.GetServerDrain(ctx, *o.drainID)
			if err != nil {
				return err
			}
			if d.Status != string(apitypes.DrainRunning) {
				return errDrainStopped
			}
		}
		for i := range parts {
			if err := c.createMove(ctx, q, &parts[i], from, to, o); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		release()
		return none, err
	}
	a := o.actor
	if a.Name == "" {
		a = System
	}
	var out apitypes.EnvironmentMove
	ids := make([]int64, len(parts))
	for i, p := range parts {
		ids[i] = p.m.ID
		c.audit(ctx, a, "environment.move", &p.es.project, &p.es.env, p.es.String(), "moving to another server")
		mv, merr := c.toMove(ctx, p.es, p.m)
		if merr == nil {
			c.publishMove(p.es, mv)
		} else {
			mv.ID = p.m.ID
		}
		if p.es.env.ID == es.env.ID {
			out, err = mv, merr
		}
		if c.moves.beginHook != nil {
			c.moves.beginHook(p.m.ID)
		}
	}
	c.startMoves(ids, releases)
	return out, err
}

// createMove writes down p's move and the services it takes along.
func (c *Core) createMove(ctx context.Context, q *store.Queries, p *movePart, from, to store.Server, o moveOpts) error {
	es := p.es
	if _, deleting := c.envDeletes.Load(es.project.ID); deleting {
		return busy("an environment of project %s is being deleted; move %s once that finishes", es.project.Name, es.env.Name)
	}
	var err error
	p.m, err = q.CreateEnvironmentMove(ctx, store.CreateEnvironmentMoveParams{
		EnvironmentID: es.env.ID, FromServerID: from.ID, ToServerID: to.ID, MaxHoldS: int64(o.maxHold),
		DrainID: o.drainID, CreatedBy: o.by, StartedAt: now(),
	})
	if store.IsUnique(err) {
		return conflict("%s is moving already", es)
	}
	if err != nil {
		return err
	}
	if err := pathsHold(ctx, q, es); err != nil {
		return err
	}
	if err := unchangedSince(ctx, q, es, p.svcs); err != nil {
		return err
	}
	for _, s := range p.svcs {
		if r, err := q.GetInFlightRelease(ctx, s.ss.svc.ID); err == nil {
			return deployInProgress(s.ss, r)
		}
		var relID *int64
		var port int64
		if s.rel != nil {
			relID = &s.rel.ID
			if s.rel.HostPort > 0 {
				if port, err = c.allocateHostPort(ctx, q, to.ID); err != nil {
					return err
				}
			}
		}
		if err := q.AddEnvironmentMoveService(ctx, store.AddEnvironmentMoveServiceParams{
			MoveID: p.m.ID, ServiceID: s.ss.svc.ID, ReleaseID: relID, Stateful: s.stateful(), HostPort: port,
		}); err != nil {
			return err
		}
	}
	if o.drainID == nil {
		return nil
	}
	return q.MoveServerDrainItem(ctx, store.MoveServerDrainItemParams{MoveID: &p.m.ID, ToServerID: to.ID, DrainID: *o.drainID, EnvironmentID: es.env.ID})
}

// awake is es, woken first when it sleeps: a move starts its services on
// the target and copies what runs (ADR 0070). It doesn't sleep again until
// the move ends (putToSleep's notMoving).
func (c *Core) awake(ctx context.Context, es envScope, by string) (envScope, error) {
	if es.env.AsleepAt == nil && !c.isAsleep(es.env.ID) {
		return es, nil
	}
	if err := c.wake(ctx, es, by); err != nil {
		return es, fmt.Errorf("wake %s before moving it: %w", es, err)
	}
	return c.envByID(ctx, es.env.ID)
}

// beginning keeps resumeMoves off the moves of envs until end, when their
// own goroutine has them.
func (c *Core) beginning(envs []envScope) (end func()) {
	c.moves.mu.Lock()
	defer c.moves.mu.Unlock()
	c.moves.begun++
	begun := c.moves.begun
	for _, es := range envs {
		c.moves.beginning[es.env.ID] = begun
	}
	return func() {
		c.moves.mu.Lock()
		defer c.moves.mu.Unlock()
		for _, es := range envs {
			if c.moves.beginning[es.env.ID] == begun {
				delete(c.moves.beginning, es.env.ID)
			}
		}
	}
}

func servicesOf(parts []movePart) (all []movingService) {
	for _, p := range parts {
		all = append(all, p.svcs...)
	}
	return all
}

func (c *Core) claimMoving(ctx context.Context, svcs []movingService) (release func(), err error) {
	var ends []func()
	release = func() {
		for _, end := range ends {
			end()
		}
	}
	for _, s := range svcs {
		id := s.ss.svc.ID
		if !c.claims.Claim(id) {
			release()
			return nil, busy("a backup, snapshot or restore of %s is running, or the backups are moving; move the environment once that finishes", s.ss)
		}
		ends = append(ends, func() { c.claims.Release(id) })
		unhold, ok := c.volumes.HoldStartSoon(ctx, id)
		if !ok {
			release()
			return nil, busy("%s is being deployed or started again; move the environment once that finishes", s.ss)
		}
		ends = append(ends, unhold)
	}
	return release, nil
}

func unchangedSince(ctx context.Context, q *store.Queries, es envScope, svcs []movingService) error {
	now, err := q.ListServices(ctx, es.env.ID)
	if err != nil {
		return err
	}
	stopped := map[int64]bool{}
	for _, svc := range now {
		stopped[svc.ID] = svc.StoppedAt != nil
	}
	actives, err := q.ListEnvironmentActiveReleases(ctx, es.env.ID)
	if err != nil {
		return err
	}
	active := map[int64]int64{}
	for _, r := range actives {
		active[r.ServiceID] = r.Number
	}
	for _, s := range svcs {
		was := int64(0)
		if s.rel != nil {
			was = s.rel.Number
		}
		if active[s.ss.svc.ID] != was || stopped[s.ss.svc.ID] != (s.ss.svc.StoppedAt != nil) {
			return busy("%s changed while the move was being checked; move the environment again", s.ss)
		}
	}
	return stillNamed(ctx, q, es)
}

// EnvironmentMoveStatus returns an environment's running or latest move;
// not found if it never moved. Read scope.
func (c *Core) EnvironmentMoveStatus(ctx context.Context, a Actor, ref EnvRef) (apitypes.EnvironmentMove, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeRead, "reading a move")
	if err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	row, err := c.store.GetLatestEnvironmentMove(ctx, es.env.ID)
	if store.IsNotFound(err) {
		return apitypes.EnvironmentMove{}, notFound("%s never moved; move it with `dock env move %s --to <server>`", es, es.env.Name)
	}
	if err != nil {
		return apitypes.EnvironmentMove{}, err
	}
	out, err := c.toMove(ctx, es, row)
	if !a.seesServers() {
		out = withoutServers(out)
	}
	return out, err
}

func (c *Core) moveHolds(ctx context.Context, es envScope, what string) error {
	m, err := c.store.GetOpenEnvironmentMove(ctx, es.env.ID)
	switch {
	case store.IsNotFound(err):
		return nil
	case err != nil:
		return err
	case m.Step == string(apitypes.MovePrepare) || m.Step == string(apitypes.MoveSync):
		return nil
	}
	return conflict("%s is switching servers right now; %s again in a few seconds", es, what)
}

// startMoves drives moves that go together, in one goroutine, and ends each
// one's release when it is done. One that is driven already stays with its
// goroutine.
func (c *Core) startMoves(all []int64, releases []func()) {
	var ids []int64
	c.moves.mu.Lock()
	var unneeded []func()
	for i, id := range all {
		held, ok := c.moves.driving[id]
		if ok {
			c.moves.again[id] = true
		}
		switch {
		case !ok:
			c.moves.driving[id] = releases[i]
			ids = append(ids, id)
		case held == nil:
			unneeded = append(unneeded, releases[i])
		default:
			c.moves.driving[id] = func() { held(); releases[i]() }
		}
	}
	c.moves.mu.Unlock()
	for _, release := range unneeded {
		release()
	}
	if len(ids) == 0 {
		return
	}
	c.goCounted("moving environments", func() {
		left := false
		defer func() {
			if !left {
				c.leaveMoves(ids, true)
			}
		}()
		// A move copies volumes and holds requests: no image scan runs
		// next to it (ADR 0074).
		c.scans.Busy()
		defer c.scans.Done()

		for wait := 5 * c.moves.holdUnit; ; wait = min(wait*2, 5*time.Minute) {
			err := c.driveMoves(c.ctx, ids)
			if err == nil || onlyWaits(err) || c.ctx.Err() != nil {
				if left = c.leaveMoves(ids, c.ctx.Err() != nil); left {
					return
				}
				continue
			}
			c.log.Error("environment move; trying again", "moves", ids, "in", wait, "err", err)
			select {
			case <-time.After(wait):
			case <-c.ctx.Done():
				return
			}
		}
	})
}

// leaveMoves ends the driving of moves, unless one is to be looked at once
// more and it isn't forced.
func (c *Core) leaveMoves(ids []int64, force bool) bool {
	c.moves.mu.Lock()
	again := slices.ContainsFunc(ids, func(id int64) bool { return c.moves.again[id] })
	var releases []func()
	for _, id := range ids {
		delete(c.moves.again, id)
		if again && !force {
			continue
		}
		if release := c.moves.driving[id]; release != nil {
			releases = append(releases, release)
		}
		delete(c.moves.driving, id)
	}
	c.moves.mu.Unlock()
	for _, release := range releases {
		release()
	}
	return force || !again
}

func (c *Core) releaseMoving(id int64) {
	c.moves.mu.Lock()
	release, ok := c.moves.driving[id]
	if ok {
		c.moves.driving[id] = nil
	}
	c.moves.mu.Unlock()
	if release != nil {
		release()
	}
}

func (c *Core) resumeMoves(ctx context.Context, restarted bool) {
	c.moves.mu.Lock()
	ready := c.moves.recovered
	c.moves.mu.Unlock()
	if !restarted && !ready {
		return
	}
	rows, err := c.store.ListOpenEnvironmentMoves(ctx)
	if err != nil {
		c.log.Error("list moves to resume", "err", err)
		return
	}
	// Those between the same servers may share a network: what one leaves
	// on it keeps the other from removing it.
	between := map[[2]int64][]int64{}
	for _, m := range rows {
		c.moves.mu.Lock()
		_, beginning := c.moves.beginning[m.EnvironmentID]
		c.moves.mu.Unlock()
		if beginning {
			continue
		}
		if restarted && m.Status == string(apitypes.MoveRunning) && moveBeforeSwitch(apitypes.MoveStep(m.Step)) {
			msg := fmt.Sprintf("the daemon restarted during the move (%s); it rolled back", m.Step)
			if err := c.store.SetEnvironmentMoveStatus(ctx, store.SetEnvironmentMoveStatusParams{Status: string(apitypes.MoveRollingBack), Error: msg, ID: m.ID}); err != nil {
				c.log.Error("roll back a move", "move", m.ID, "err", err)
				continue
			}
		}
		servers := [2]int64{m.FromServerID, m.ToServerID}
		between[servers] = append(between[servers], m.ID)
	}
	for _, ids := range between {
		c.startMoves(ids, slices.Repeat([]func(){func() {}}, len(ids)))
	}
	if restarted {
		c.moves.mu.Lock()
		c.moves.recovered = true
		c.moves.mu.Unlock()
	}
}

func moveBeforeSwitch(s apitypes.MoveStep) bool {
	return s != apitypes.MoveCleanup && s != apitypes.MoveDone
}

func (c *Core) driveMoves(ctx context.Context, ids []int64) error {
	parts, err := c.openParts(ctx, ids)
	if err != nil {
		return err
	}
	forward := func(p movePart) bool {
		return p.m.Status == string(apitypes.MoveRunning) && moveBeforeSwitch(apitypes.MoveStep(p.m.Step))
	}
	if len(parts) > 0 && !slices.ContainsFunc(parts, func(p movePart) bool { return !forward(p) }) {
		if err := c.forwardMove(ctx, parts); err != nil {
			if ctx.Err() != nil {
				return err
			}
			msg := err.Error()
			if errors.Is(err, errMoveWaits) {
				msg = "a server went offline during the move: " + msg
			}
			if err := c.store.Tx(ctx, func(q *store.Queries) error {
				for _, p := range parts {
					if err := q.SetEnvironmentMoveStatus(ctx, store.SetEnvironmentMoveStatusParams{Status: string(apitypes.MoveRollingBack), Error: msg, ID: p.m.ID}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
		if parts, err = c.openParts(ctx, ids); err != nil {
			return err
		}
	}
	databases, rest := databasesFirst(parts)
	// A database on the target is in the networks of the rest: it goes first.
	if err := errors.Join(
		c.atOnce(ctx, databases, "bringing a shared database back", c.bringBack),
		c.atOnce(ctx, rest, "bringing an environment back", c.bringBack),
		c.atOnce(ctx, databases, "ending a shared database's move", c.endMove),
	); err != nil {
		return err
	}
	return c.atOnce(ctx, rest, "ending a move", c.endMove)
}

// openParts are the moves of ids that haven't ended, databases that
// projects share first.
func (c *Core) openParts(ctx context.Context, ids []int64) (parts []movePart, err error) {
	for _, id := range ids {
		m, err := c.store.GetEnvironmentMove(ctx, id)
		if err != nil {
			return nil, err
		}
		if m.Status != string(apitypes.MoveRunning) && m.Status != string(apitypes.MoveRollingBack) {
			continue
		}
		es, err := c.envByID(ctx, m.EnvironmentID)
		if err != nil {
			return nil, err
		}
		parts = append(parts, movePart{es: es, m: m})
	}
	slices.SortFunc(parts, func(a, b movePart) int { return databaseFirst(a.es, b.es) })
	return parts, nil
}

// endMove cleans up after a move, on the server that isn't the
// environment's: the target of one that failed, once it is back.
func (c *Core) endMove(ctx context.Context, p *movePart) error {
	switch {
	case p.m.Status == string(apitypes.MoveRollingBack):
		if !p.back {
			return nil
		}
		return c.rollbackMove(ctx, p)
	case !moveBeforeSwitch(apitypes.MoveStep(p.m.Step)):
		return c.cleanupMove(ctx, p.es, p.m)
	}
	return fmt.Errorf("the move of %s is still at %s", p.es, p.m.Step)
}

func (c *Core) envByID(ctx context.Context, id int64) (envScope, error) {
	e, err := c.store.GetEnvironment(ctx, id)
	if err != nil {
		return envScope{}, err
	}
	p, err := c.store.GetProject(ctx, e.ProjectID)
	return envScope{p, e}, err
}

func (c *Core) loadMoving(ctx context.Context, es envScope, moveID int64) ([]movingService, error) {
	rows, err := c.store.ListEnvironmentMoveServices(ctx, moveID)
	if err != nil {
		return nil, err
	}
	vols, err := c.store.ListEnvironmentVolumes(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	out := make([]movingService, 0, len(rows))
	for _, r := range rows {
		s, err := c.store.GetService(ctx, r.ServiceID)
		if err != nil {
			return nil, err
		}
		m := movingService{ss: svcScope{es, s}, row: r}
		if r.ReleaseID != nil {
			rel, err := c.store.GetRelease(ctx, *r.ReleaseID)
			if err != nil {
				return nil, err
			}
			m.rel = &rel
		}
		if r.Stateful {
			for _, v := range vols {
				if v.ServiceID == s.ID && !v.Pending {
					m.vols = append(m.vols, v)
				}
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func (c *Core) moveRuntimes(m store.EnvironmentMove) (node.Runtime, node.Runtime, error) {
	src, dst := c.connected(m.FromServerID), c.connected(m.ToServerID)
	if src == nil || dst == nil {
		return nil, nil, errMoveWaits
	}
	return src, dst, nil
}

func (c *Core) forwardMove(ctx context.Context, parts []movePart) (err error) {
	for i := range parts {
		p := &parts[i]
		if p.svcs, err = c.loadMoving(ctx, p.es, p.m.ID); err != nil {
			return err
		}
	}
	steps := []struct {
		step apitypes.MoveStep
		run  func(context.Context, []movePart) error
	}{
		{apitypes.MovePrepare, c.movePrepare},
		{apitypes.MoveSync, c.moveSync},
		{apitypes.MoveStop, c.moveStop},
		{apitypes.MoveCopy, c.moveCopy},
		{apitypes.MoveStart, c.moveStart},
		{apitypes.MoveSwitch, c.moveSwitch},
	}
	from := len(steps)
	for _, p := range parts {
		for i, s := range steps {
			if s.step == apitypes.MoveStep(p.m.Step) {
				from = min(from, i)
			}
		}
	}
	for _, s := range steps[from%len(steps):] {
		for i := range parts {
			if err := c.moveStep(ctx, parts[i].es, &parts[i].m, s.step); err != nil {
				return err
			}
		}
		if err := s.run(ctx, parts); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) moveStep(ctx context.Context, es envScope, m *store.EnvironmentMove, step apitypes.MoveStep) error {
	if hook := c.moves.hook; hook != nil {
		hook(m.ID, step)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.store.SetEnvironmentMoveStep(ctx, store.SetEnvironmentMoveStepParams{Step: string(step), ID: m.ID}); err != nil {
		return err
	}
	m.Step = string(step)
	c.publishMoveRow(ctx, es, *m)
	return nil
}

func (c *Core) setMoveService(ctx context.Context, es envScope, m store.EnvironmentMove, s *movingService, status, containerID string, copied int64, errText string) {
	s.row.Status, s.row.ContainerID, s.row.CopiedBytes, s.row.Error = status, containerID, copied, errText
	if err := c.store.SetEnvironmentMoveService(ctx, store.SetEnvironmentMoveServiceParams{
		Status: status, ContainerID: containerID, CopiedBytes: copied, Error: errText, MoveID: m.ID, ServiceID: s.ss.svc.ID,
	}); err != nil {
		c.log.Error("record a move's service", "move", m.ID, "service", s.ss.String(), "err", err)
	}
	c.publishMoveRow(ctx, es, m)
}

func (c *Core) movePrepare(ctx context.Context, parts []movePart) error {
	for i := range parts {
		if err := parts[i].named(parts, c.preparePart(ctx, parts[i])); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) preparePart(ctx context.Context, p movePart) error {
	es, m, svcs := p.es, p.m, p.svcs
	src, dst, err := c.moveRuntimes(m)
	if err != nil {
		return err
	}
	to, err := c.store.GetServer(ctx, m.ToServerID)
	if err != nil {
		return err
	}
	network := es.public().Network()
	if err := dst.EnsureNetwork(ctx, network, node.Labels{ControlPlane: c.install, Project: strconv.FormatInt(es.project.ID, 10), Environment: strconv.FormatInt(es.env.ID, 10)}); err != nil {
		return fmt.Errorf("create network %s on %s: %w", network, to.Name, c.nodeErr(to.ID, err))
	}
	stateful := false
	for _, s := range svcs {
		if s.rel != nil {
			if err := c.pullForMove(ctx, s.ss, s.rel, dst, to); err != nil {
				return err
			}
		}
		for _, v := range s.vols {
			stateful = true
			if err := dst.EnsureVolume(ctx, v.DockerName, c.labels(s.ss, 0)); err != nil {
				return fmt.Errorf("create volume %s on %s: %w", v.DockerName, to.Name, c.nodeErr(to.ID, err))
			}
		}
	}
	if !stateful {
		return nil
	}
	if err := c.jobrun.EnsureImage(ctx, m.FromServerID, src, c.cfg.Backup.ResticImage); err != nil {
		return err
	}
	return c.jobrun.EnsureImage(ctx, to.ID, dst, c.cfg.Backup.ResticImage)
}

// Live passes (ADR 0063): a service's volumes copy again and again while
// it serves, each pass sending only what changed, until a pass is quick
// (syncQuick), stops getting quicker, or syncMaxPasses ran. The last
// pass's time is about what the final copy in the hold takes.
const (
	syncMaxPasses = 6
	syncQuick     = 2 * time.Second
)

func (c *Core) moveSync(ctx context.Context, parts []movePart) error {
	var predicted time.Duration
	var slowest string
	for i := range parts {
		if err := parts[i].named(parts, c.syncPart(ctx, &parts[i], &predicted, &slowest)); err != nil {
			return err
		}
	}
	if budget := time.Duration(parts[0].m.MaxHoldS) * c.moves.holdUnit; predicted > budget/2 {
		return fmt.Errorf("%s's data keeps changing faster than the copy catches up: the final copy would take about %s, and the hold may take at most %s; move at a quieter time, or allow a longer hold (--max-hold)",
			slowest, predicted.Round(100*time.Millisecond), budget)
	}
	return nil
}

// syncPart is moveSync for one environment. It adds what the final copy
// will take to predicted, and names the service that takes most of it.
func (c *Core) syncPart(ctx context.Context, p *movePart, predicted *time.Duration, slowest *string) error {
	es, m, svcs := p.es, p.m, p.svcs
	src, dst, err := c.moveRuntimes(m)
	if err != nil {
		return err
	}
	if err := c.syncSnapshots(ctx, es, m, src, dst, svcs); err != nil {
		return err
	}
	for i := range svcs {
		s := &svcs[i]
		if !s.stateful() {
			continue
		}
		mode := syncLive
		if !s.runs() {
			mode = syncFinal
		}
		var prev, took time.Duration
		for pass := 1; pass <= syncMaxPasses; pass++ {
			start := time.Now()
			for _, v := range s.vols {
				rep, err := c.syncVolume(ctx, s.ss, m, src, dst, v.DockerName, syncVolRoot, mode)
				s.row.CopiedBytes += rep.bytes
				if err != nil {
					c.setMoveService(ctx, es, m, s, "failed", "", s.row.CopiedBytes, err.Error())
					return fmt.Errorf("copy %s's volume %s: %w", s.ss.svc.Name, v.Name, err)
				}
			}
			took = time.Since(start)
			s.row.Passes, s.row.LastPassMs = int64(pass), took.Milliseconds()
			if err := c.store.SetEnvironmentMovePass(ctx, store.SetEnvironmentMovePassParams{
				Passes: s.row.Passes, LastPassMs: s.row.LastPassMs, CopiedBytes: s.row.CopiedBytes, MoveID: m.ID, ServiceID: s.ss.svc.ID,
			}); err != nil {
				return err
			}
			s.row.Status = "syncing"
			c.publishMoveRow(ctx, es, m)
			if mode == syncFinal || took <= syncQuick || (pass > 1 && took > prev*9/10) {
				break
			}
			prev = took
		}
		if took > *predicted/2 {
			*slowest = s.ss.svc.Name
		}
		*predicted += took
		c.setMoveService(ctx, es, m, s, "synced", "", s.row.CopiedBytes, "")
	}
	return nil
}

type syncMode string

const (
	syncLive  syncMode = "--live"
	syncFinal syncMode = ""
	syncCheck syncMode = "--check"
)

const syncVolRoot = "/v"

type syncReport struct {
	changed, bytes, racy int64
}

var syncReportLine = regexp.MustCompile(`dock-sync: entries=\d+ changed=(\d+) bytes=(\d+) deleted=\d+ racy=(\d+)`)

func (c *Core) syncVolume(ctx context.Context, ss svcScope, m store.EnvironmentMove, src, dst node.Runtime, volume, root string, mode syncMode) (syncReport, error) {
	manR, manW := io.Pipe()
	opsR, opsW := io.Pipe()
	name := ss.public().DockerName(fmt.Sprintf("move%d_%d", m.ID, time.Now().UnixNano()))
	recvScript := "exec " + node.SyncPath + " recv " + root
	if root != syncVolRoot {
		recvScript = "mkdir -p " + root + " && " + recvScript
	}
	sendScript := strings.Join(strings.Fields("exec "+node.SyncPath+" send "+string(mode)+" "+root), " ")
	type result struct {
		stderr string
		err    error
	}
	received := make(chan result, 1)
	go func() {
		var stderr tail
		err := c.runSyncJob(ctx, m.ToServerID, dst, node.JobSpec{
			Name: name + "_in", Labels: c.labels(ss, 0), Script: recvScript, Sync: true,
			Mounts: []node.Mount{{Volume: volume, Path: syncVolRoot}},
			Stream: &node.JobStream{Stdin: opsR, Stdout: manW, Stderr: &stderr},
		}, &stderr)
		_ = manW.CloseWithError(err)
		_ = opsR.CloseWithError(errors.New("the target stopped reading"))
		received <- result{stderr.String(), err}
	}()
	var stderr tail
	err := c.runSyncJob(ctx, m.FromServerID, src, node.JobSpec{
		Name: name + "_out", Labels: c.labels(ss, 0), Script: sendScript, Sync: true,
		Mounts: []node.Mount{{Volume: volume, Path: syncVolRoot, ReadOnly: true}},
		Stream: &node.JobStream{Stdin: manR, Stdout: opsW, Stderr: &stderr},
	}, &stderr)
	_ = opsW.CloseWithError(err)
	_ = manR.CloseWithError(errors.New("the source stopped reading"))
	got := <-received
	var rep syncReport
	if mm := syncReportLine.FindStringSubmatch(stderr.String()); mm != nil {
		rep.changed, _ = strconv.ParseInt(mm[1], 10, 64)
		rep.bytes, _ = strconv.ParseInt(mm[2], 10, 64)
		rep.racy, _ = strconv.ParseInt(mm[3], 10, 64)
	}
	switch {
	case mode == syncCheck && err != nil:
		return rep, fmt.Errorf("the copy on the target differs from the source after the final pass: %w", err)
	case err != nil:
		return rep, fmt.Errorf("read it on the source: %w", err)
	case got.err != nil:
		return rep, fmt.Errorf("write it on the target: %w", got.err)
	}
	return rep, nil
}

func (c *Core) syncSnapshots(ctx context.Context, es envScope, m store.EnvironmentMove, src, dst node.Runtime, svcs []movingService) error {
	snaps, err := c.store.ListEnvironmentSnapshotsOn(ctx, store.ListEnvironmentSnapshotsOnParams{EnvironmentID: es.env.ID, ServerID: m.FromServerID})
	if err != nil || len(snaps) == 0 {
		return err
	}
	vol := c.snapshotVolume()
	if err := dst.EnsureVolume(ctx, vol, node.Labels{ControlPlane: c.install}); err != nil {
		return fmt.Errorf("create the snapshot volume on the target: %w", c.nodeErr(m.ToServerID, err))
	}
	for _, sn := range snaps {
		i := slices.IndexFunc(svcs, func(s movingService) bool { return s.ss.svc.ID == sn.ServiceID })
		if i < 0 {
			continue
		}
		root := fmt.Sprintf("%s/%d", syncVolRoot, sn.ID)
		if _, err := c.syncVolume(ctx, svcs[i].ss, m, src, dst, vol, root, syncFinal); err != nil {
			return fmt.Errorf("copy snapshot %d of %s: %w", sn.ID, svcs[i].ss.svc.Name, err)
		}
	}
	return nil
}

func (c *Core) runningRuns(svcs []movingService) int {
	c.runs.mu.Lock()
	defer c.runs.mu.Unlock()
	n := 0
	for _, s := range svcs {
		n += c.runs.running[s.ss.svc.ID]
	}
	return n
}

const moveRunsWait = 5 * time.Minute

var moveDrain = time.Second

// moveStop starts the hold, the fence after which nothing writes to the
// source: new commands are refused (moveHolds), the ones running end
// first, the routes of services with domains point at fresh ports the
// source listens on, where their requests wait for the switch
// (holdFreshPort, ADR 0091), and every service stops cleanly on the
// source once the requests sent before that finished (moveDrain),
// stateless ones first so no request is in flight when the databases
// stop. A service that got no fresh port has its own port listened on
// once it stopped (holdPort).
func (c *Core) moveStop(ctx context.Context, parts []movePart) error {
	if _, _, err := c.moveRuntimes(parts[0].m); err != nil {
		return err
	}

	deadline := time.Now().Add(moveRunsWait)
	for c.runningRuns(servicesOf(parts)) > 0 {
		if time.Now().After(deadline) {
			i := slices.IndexFunc(parts, func(p movePart) bool { return c.runningRuns(p.svcs) > 0 })
			return fmt.Errorf("a command still runs in %s after %s; move once it ended", parts[max(i, 0)].es, moveRunsWait)
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	fresh := false
	for i := range parts {
		if err := parts[i].named(parts, c.holdPart(ctx, &parts[i])); err != nil {
			return err
		}
		fresh = fresh || len(parts[i].fresh) > 0
	}
	if fresh {
		select {
		case <-time.After(moveDrain):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	databases, rest := databasesFirst(parts)
	if err := c.atOnce(ctx, rest, "stopping a moving environment", c.stopPart); err != nil {
		return err
	}
	return c.atOnce(ctx, databases, "stopping a moving shared database", c.stopPart)
}

// holdPart starts the hold of an environment's requests.
func (c *Core) holdPart(ctx context.Context, p *movePart) error {
	m := p.m
	var err error
	if p.routed, err = c.routedServices(ctx, p.es); err != nil {
		return err
	}
	p.fresh = map[int64]bool{}
	for _, s := range p.svcs {
		if !s.runs() || !p.routed[s.ss.svc.ID] || s.rel.HostPort == 0 {
			continue
		}
		if _, err := c.holdFreshPort(ctx, m.FromServerID, s.ss.svc.ID); err != nil {
			c.log.Warn("hold a moving service on a fresh port; it waits on its own port once stopped", "move", m.ID, "service", s.ss.svc.ID, "err", err)
			continue
		}
		p.fresh[s.ss.svc.ID] = true
	}
	c.hold(p.svcs, true)
	if err := c.applyRoutes(ctx, m.FromServerID); err != nil {
		c.log.Warn("hold a moving environment's routes", "move", m.ID, "err", err)
	}
	return c.store.SetEnvironmentMoveDowntime(ctx, store.SetEnvironmentMoveDowntimeParams{DowntimeFrom: new(now()), ID: m.ID})
}

func (c *Core) stopPart(ctx context.Context, p *movePart) error {
	for _, stateful := range []bool{false, true} {
		var wg sync.WaitGroup
		errs := make([]error, len(p.svcs))
		for i := range p.svcs {
			s := &p.svcs[i]
			if s.stateful() != stateful || !s.runs() {
				continue
			}
			goErr(&wg, c.log, "stopping a moving service", &errs[i], func() error {
				if err := c.removeReleaseContainers(ctx, s.ss, s.rel.ID, keepData); err != nil {
					return fmt.Errorf("stop %s: %w", s.ss.svc.Name, c.nodeErr(p.m.FromServerID, err))
				}

				if p.routed[s.ss.svc.ID] && s.rel.HostPort > 0 && !p.fresh[s.ss.svc.ID] {
					c.holdPort(ctx, p.m.FromServerID, s.rel.HostPort, s.ss.svc.ID)
				}
				c.setStatus(s.ss, apitypes.ServiceStatus{State: apitypes.ServiceStopped})
				c.setMoveService(ctx, p.es, p.m, s, "stopped", "", s.row.CopiedBytes, "")
				return nil
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) moveCopy(ctx context.Context, parts []movePart) error {
	return c.atOnce(ctx, parts, "copying a moving environment", c.copyPart)
}

func (c *Core) copyPart(ctx context.Context, p *movePart) error {
	es, m, svcs := p.es, p.m, p.svcs
	src, dst, err := c.moveRuntimes(m)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	errs := make([]error, len(svcs))
	for i := range svcs {
		s := &svcs[i]
		if !s.stateful() {
			continue
		}
		goErr(&wg, c.log, "copying a moving service's volumes", &errs[i], func() error {
			for _, v := range s.vols {
				for _, mode := range []syncMode{syncFinal, syncCheck} {
					rep, err := c.syncVolume(ctx, s.ss, m, src, dst, v.DockerName, syncVolRoot, mode)
					s.row.CopiedBytes += rep.bytes
					if err != nil {
						c.setMoveService(ctx, es, m, s, "failed", "", s.row.CopiedBytes, err.Error())
						return fmt.Errorf("copy %s's volume %s: %w", s.ss.svc.Name, v.Name, err)
					}
				}
			}
			c.setMoveService(ctx, es, m, s, "copied", "", s.row.CopiedBytes, "")
			return nil
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (c *Core) moveStart(ctx context.Context, parts []movePart) error {
	databases, rest := databasesFirst(parts)
	if err := c.atOnce(ctx, databases, "starting a moved shared database", c.startPart); err != nil {
		return err
	}
	return c.atOnce(ctx, rest, "starting a moved environment", c.startPart)
}

func (c *Core) startPart(ctx context.Context, p *movePart) error {
	es, m, svcs := p.es, p.m, p.svcs
	_, dst, err := c.moveRuntimes(m)
	if err != nil {
		return err
	}
	for _, stateful := range []bool{true, false} {
		var wg sync.WaitGroup
		errs := make([]error, len(svcs))
		for i := range svcs {
			s := &svcs[i]
			if s.stateful() != stateful || !s.runs() {
				continue
			}
			goErr(&wg, c.log, "starting a moved service", &errs[i], func() error { return c.startOnTarget(ctx, es, m, dst, s) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) startOnTarget(ctx context.Context, es envScope, m store.EnvironmentMove, dst node.Runtime, s *movingService) error {
	cfg, err := c.openConfig(*s.rel)
	if err != nil {
		return err
	}
	if err := c.removeOn(ctx, m.ToServerID, dst, c.labels(s.ss, s.rel.ID), node.RemoveOptions{}); err != nil {
		return fmt.Errorf("remove an earlier container of %s on the target: %w", s.ss.svc.Name, err)
	}
	rel := *s.rel
	rel.HostPort = s.row.HostPort
	ctr, err := dst.Start(ctx, c.containerSpec(s.ss, rel, cfg))
	if err != nil {
		c.setMoveService(ctx, es, m, s, "failed", "", s.row.CopiedBytes, err.Error())
		return fmt.Errorf("start %s on the target: %w", s.ss.svc.Name, c.nodeErr(m.ToServerID, err))
	}
	c.setMoveService(ctx, es, m, s, "started", ctr.ID, s.row.CopiedBytes, "")
	hc := cfg.HealthCheck(healthGrace)
	if err := dst.HealthCheck(ctx, ctr, hc); err != nil {
		err = fmt.Errorf("%s failed its health check on the target (%s, timeout %s): %w", s.ss.svc.Name, cfg.HealthWhat(hc), hc.Timeout, err)
		c.setMoveService(ctx, es, m, s, "failed", ctr.ID, s.row.CopiedBytes, err.Error())
		return err
	}
	if es.project.Kind == string(apitypes.ProjectDatabase) {
		if err := c.shared.Join(ctx, s.ss.public(), dst, ctr.ID); err != nil {
			return fmt.Errorf("connect %s to its projects on the target: %w", s.ss.svc.Name, c.nodeErr(m.ToServerID, err))
		}
	}
	c.setMoveService(ctx, es, m, s, "healthy", ctr.ID, s.row.CopiedBytes, "")
	return nil
}

func (c *Core) removeOn(ctx context.Context, serverID int64, rt node.Runtime, want node.Labels, opts node.RemoveOptions) error {
	ctrs, err := rt.List(ctx)
	if err != nil {
		return c.nodeErr(serverID, err)
	}
	var errs []error
	for _, ct := range ctrs {
		if want.ControlPlane != "" && ct.Labels.ControlPlane == "" {
			continue
		}
		if ct.Labels.Matches(want) {
			errs = append(errs, c.removeContainer(ctx, serverID, ct.ID, opts))
		}
	}
	return errors.Join(errs...)
}

func serviceIDs(svcs []movingService) []int64 {
	ids := make([]int64, len(svcs))
	for i, s := range svcs {
		ids[i] = s.ss.svc.ID
	}
	return ids
}

func (c *Core) moveSwitch(ctx context.Context, parts []movePart) (err error) {
	from, to := parts[0].m.FromServerID, parts[0].m.ToServerID
	if _, _, err := c.moveRuntimes(parts[0].m); err != nil {
		return err
	}
	for i := range parts {
		if parts[i].routed, err = c.routedServices(ctx, parts[i].es); err != nil {
			return err
		}
	}

	holdPorts := c.holdPorts(from)
	var retargeted []string
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		retargeted = nil
		for _, p := range parts {
			records, err := switchPart(ctx, q, p, holdPorts)
			if err != nil {
				return p.named(parts, err)
			}
			retargeted = append(retargeted, records...)
		}
		return nil
	})
	if err != nil {
		return err
	}

	svcs := servicesOf(parts)
	c.endPortHolds(from, serviceIDs(svcs), nil)

	c.reloadSleep(ctx)
	rt := c.runtime(to)
	for _, s := range svcs {
		if s.runs() {
			s.ss.env.ServerID = to
			ct, err := rt.Inspect(ctx, s.row.ContainerID)
			if err != nil {
				ct = node.Container{}
			}
			c.setStatus(s.ss, apitypes.ServiceStatus{State: apitypes.ServiceRunning, StartedAt: startedAt(ct)})
			if s.ss.project.Kind == string(apitypes.ProjectDatabase) {
				c.shared.Replaced(s.ss.svc.ID)
			}
		}
	}

	if err := c.applyRoutes(ctx, to); err != nil {
		c.log.Warn("apply routes after a move", "server", to, "err", err)
	}
	c.ensureForwards(ctx, to)
	c.ensureForwards(ctx, from)

	for _, p := range parts {
		if err := c.store.SetEnvironmentMoveDowntime(ctx, store.SetEnvironmentMoveDowntimeParams{DowntimeTo: new(now()), ID: p.m.ID}); err != nil {
			c.log.Warn("record the end of a move's hold", "move", p.m.ID, "err", err)
		}
	}
	c.hold(svcs, false)
	if err := c.applyRoutes(ctx, from); err != nil {
		c.log.Warn("apply routes after a move", "server", from, "err", err)
	}
	if len(retargeted) > 0 {
		c.kickCloudflare()
	}
	c.dnsConns.Kick()
	c.kickDomains()
	return nil
}

// switchPart points an environment at its new server. It answers with the
// Cloudflare records that go there now.
func switchPart(ctx context.Context, q *store.Queries, p movePart, holdPorts map[int64]int64) ([]string, error) {
	es, m := p.es, p.m
	if err := q.ClearEnvironmentRetiredHostPorts(ctx, es.env.ID); err != nil {
		return nil, err
	}
	if err := switchServer(ctx, q, es.env.ID, m.ToServerID); err != nil {
		return nil, err
	}
	if err := q.DeleteEnvironmentForwardsOn(ctx, store.DeleteEnvironmentForwardsOnParams{ServerID: m.ToServerID, EnvironmentID: es.env.ID}); err != nil {
		return nil, err
	}
	for _, s := range p.svcs {
		if s.rel == nil {
			continue
		}
		if s.runs() && s.rel.HostPort > 0 && p.routed[s.ss.svc.ID] {
			port := cmp.Or(holdPorts[s.ss.svc.ID], s.rel.HostPort)
			if err := q.CreateServerForward(ctx, store.CreateServerForwardParams{
				ServerID: m.FromServerID, HostPort: port, ServiceID: s.ss.svc.ID, MoveID: m.ID, CreatedAt: now(),
			}); err != nil {
				return nil, err
			}
		}
		if err := q.MoveReleaseServing(ctx, store.MoveReleaseServingParams{HostPort: s.row.HostPort, ContainerID: s.row.ContainerID, ID: s.rel.ID}); err != nil {
			return nil, err
		}
	}
	if err := q.MoveEnvironmentSnapshots(ctx, store.MoveEnvironmentSnapshotsParams{ToServerID: m.ToServerID, FromServerID: m.FromServerID, EnvironmentID: es.env.ID}); err != nil {
		return nil, err
	}
	// New ones of its kind follow it, but for a pin to another server.
	pl, err := q.GetPlacement(ctx, store.GetPlacementParams{ProjectID: es.project.ID, Kind: es.env.Kind})
	if err != nil && !store.IsNotFound(err) {
		return nil, err
	}
	if !pl.Pinned || pl.ServerID == m.FromServerID {
		if err := q.UpsertPlacement(ctx, store.UpsertPlacementParams{ProjectID: es.project.ID, Kind: es.env.Kind, ServerID: m.ToServerID}); err != nil {
			return nil, err
		}
	}
	retargeted, err := q.RetargetCloudflareRecords(ctx, store.RetargetCloudflareRecordsParams{ServerID: &m.ToServerID, UpdatedAt: now(), EnvironmentID: es.env.ID})
	if err != nil {
		return nil, err
	}
	if err := q.RetryEnvironmentDNSRecords(ctx, store.RetryEnvironmentDNSRecordsParams{UpdatedAt: now(), EnvironmentID: es.env.ID}); err != nil {
		return nil, err
	}
	return retargeted, q.SetEnvironmentMoveStep(ctx, store.SetEnvironmentMoveStepParams{Step: string(apitypes.MoveCleanup), ID: m.ID})
}

func (c *Core) cleanupMove(ctx context.Context, es envScope, m store.EnvironmentMove) error {
	if err := c.moveStep(ctx, es, &m, apitypes.MoveCleanup); err != nil {
		return err
	}
	src := c.connected(m.FromServerID)
	if src == nil {
		return errMoveWaits
	}
	from, err := c.store.GetServer(ctx, m.FromServerID)
	if err != nil {
		return err
	}
	to, err := c.store.GetServer(ctx, m.ToServerID)
	if err != nil {
		return err
	}
	var notes []string
	envLabels := node.Labels{ControlPlane: c.install, Project: strconv.FormatInt(es.project.ID, 10), Environment: strconv.FormatInt(es.env.ID, 10)}
	if err := c.removeOn(ctx, from.ID, src, envLabels, keepData); err != nil {
		notes = append(notes, fmt.Sprintf("some of the environment's old containers on %s couldn't be removed (%v); remove them by hand", from.Name, err))
	}
	if err := src.RemoveNetwork(ctx, es.public().Network(), envLabels); err != nil && !errors.Is(err, node.ErrNotFound) {
		notes = append(notes, fmt.Sprintf("network %s on %s couldn't be removed: %v", es.public().Network(), from.Name, c.nodeErr(from.ID, err)))
	}
	more, err := c.moveDomains(ctx, es, from, to)
	if err != nil {
		return err
	}
	notes = append(notes, more...)
	svcs, err := c.loadMoving(ctx, es, m.ID)
	if err != nil {
		return err
	}
	var old []string
	for _, s := range svcs {
		for _, v := range s.vols {
			old = append(old, v.DockerName)
		}
	}
	if len(old) > 0 {
		notes = append(notes, fmt.Sprintf("the old volumes stay on %s as a last copy; once the moved environment checks out, remove them there with `docker volume rm %s`", from.Name, strings.Join(old, " ")))
	}

	if snaps, err := c.store.ListEnvironmentSnapshotsOn(ctx, store.ListEnvironmentSnapshotsOnParams{EnvironmentID: es.env.ID, ServerID: to.ID}); err != nil {
		return err
	} else if len(snaps) > 0 {
		ids := make([]string, len(snaps))
		for i, sn := range snaps {
			ids[i] = strconv.FormatInt(sn.ID, 10)
		}
		if _, err := c.runSnapshotJob(ctx, from.ID, src, node.JobSpec{
			Name:   fmt.Sprintf("dock_snapshot_delete_%d", now().UnixNano()),
			Labels: node.Labels{ControlPlane: c.install}, Script: snapshotDeleteScript,
			Env: map[string]string{"SNAPSHOTS": strings.Join(ids, " ")},
		}); err != nil {
			notes = append(notes, fmt.Sprintf("the old copies of %d snapshots on %s couldn't be removed (%v); they take disk there until the server goes", len(snaps), from.Name, err))
		}
	}
	c.releaseMoving(m.ID)
	if err := c.store.FinishEnvironmentMove(ctx, store.FinishEnvironmentMoveParams{
		Status: string(apitypes.MoveSucceeded), Step: string(apitypes.MoveDone), Notes: strings.Join(notes, "\n"), FinishedAt: new(now()), ID: m.ID,
	}); err != nil {
		return err
	}
	defer c.signalMoveEnded()
	m, err = c.store.GetEnvironmentMove(ctx, m.ID)
	if err != nil {
		return err
	}
	// The org's audit log never names servers (ADR 0062); the move's
	// notes, with the servers, are the operator's.
	summary := "moved to another server"
	if m.DowntimeFrom != nil && m.DowntimeTo != nil {
		held := "under 0.1s"
		if d := m.DowntimeTo.Sub(*m.DowntimeFrom).Round(100 * time.Millisecond); d > 0 {
			held = d.String()
		}
		summary += "; requests were held " + held
	}
	c.audit(ctx, System, "environment.moved", &es.project, &es.env, es.String(), summary)
	c.publishMoveRow(ctx, es, m)
	return nil
}

// bringBack runs an environment whose move failed on its old server again,
// and lets its requests through. Moves that switched have nothing to do.
func (c *Core) bringBack(ctx context.Context, p *movePart) (err error) {
	es, m := p.es, p.m
	if m.Status != string(apitypes.MoveRollingBack) {
		return nil
	}
	c.publishMoveRow(ctx, es, m)
	src := c.connected(m.FromServerID)
	if src == nil {
		return errMoveWaits
	}
	if p.svcs, err = c.loadMoving(ctx, es, m.ID); err != nil {
		return err
	}
	svcs := p.svcs

	ids := serviceIDs(svcs)
	own := map[int64]int64{}
	for _, s := range svcs {
		if s.rel != nil {
			own[s.ss.svc.ID] = s.rel.HostPort
		}
	}
	c.endPortHolds(m.FromServerID, ids, func(svcID, port int64) bool { return own[svcID] == port })
	var errs []error
	for _, s := range svcs {
		if !s.runs() {
			continue
		}
		if err := c.ensureRunning(ctx, s.ss, *s.rel); err != nil {
			errs = append(errs, fmt.Errorf("start %s again on the source: %w", s.ss.svc.Name, err))
		} else if p.shared() {
			c.readyAgain(ctx, s, src)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}

	c.hold(svcs, false)
	if err := c.applyRoutes(ctx, m.FromServerID); err != nil {
		c.log.Warn("end a rolled back move's hold", "move", m.ID, "err", err)
	}
	c.endPortHolds(m.FromServerID, ids, func(int64, int64) bool { return true })
	p.back = true
	return nil
}

func (c *Core) rollbackMove(ctx context.Context, p *movePart) (err error) {
	es, m, svcs := p.es, p.m, p.svcs
	dst := c.connected(m.ToServerID)
	if dst == nil {
		return errMoveWaits
	}
	envLabels := node.Labels{ControlPlane: c.install, Project: strconv.FormatInt(es.project.ID, 10), Environment: strconv.FormatInt(es.env.ID, 10)}
	if err := c.removeOn(ctx, m.ToServerID, dst, envLabels, keepData); err != nil {
		return fmt.Errorf("remove the move's containers on the target: %w", err)
	}
	if err := dst.RemoveNetwork(ctx, es.public().Network(), envLabels); err != nil && !errors.Is(err, node.ErrNotFound) {
		c.log.Warn("remove a move's network on the target", "move", m.ID, "err", err)
	}
	msg := m.Error
	var notes string
	if m.Step != string(apitypes.MovePrepare) {
		var vols []string
		for _, s := range svcs {
			for _, v := range s.vols {
				vols = append(vols, v.DockerName)
			}
		}
		if len(vols) > 0 {
			to, _ := c.store.GetServer(ctx, m.ToServerID)
			notes = fmt.Sprintf("the volumes it made on %s stay there, possibly with a partial copy (a new move empties them first); remove them there with `docker volume rm %s` if you won't move again", to.Name, strings.Join(vols, " "))
		}
	}
	c.releaseMoving(m.ID)
	if err := c.store.FinishEnvironmentMove(ctx, store.FinishEnvironmentMoveParams{
		Status: string(apitypes.MoveFailed), Step: m.Step, Error: msg, Notes: notes, FinishedAt: new(now()), ID: m.ID,
	}); err != nil {
		return err
	}
	defer c.signalMoveEnded()
	if m, err = c.store.GetEnvironmentMove(ctx, m.ID); err != nil {
		return err
	}
	c.audit(ctx, System, "environment.move_failed", &es.project, &es.env, es.String(),
		fmt.Sprintf("moving to another server failed during %s and was rolled back; the environment stays where it was", m.Step))
	c.publishMoveRow(ctx, es, m)
	return nil
}
