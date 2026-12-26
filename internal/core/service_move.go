package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/links"
	"github.com/NordTempo/tempoDock/internal/core/pitr"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Moving services to another project's environment on the same server (ADR
// 2026-12-25-services-move-between-projects). It is a move of the
// environment they leave (env_move.go) with ToEnvironmentID set, so what
// waits for a move waits for this one in both environments, and it goes
// through the same steps:
//
//	prepare  each gets a release for the environment it goes to; those
//	         that need no stop start there, next to the old container
//	stop     one with a volume stops, and those that use it: requests wait
//	start    they start there, what the others use first
//	switch   one transaction hands them over
//	cleanup  the old containers go
//
// Until the switch they belong where they were, and a failure or a restart
// removes what started and starts what stopped.

const movingServices = "moving services"

// goingService is a service that moves and its name there. next is its
// first release there, 0 for the next one it gets.
type goingService struct {
	svc  store.Service
	name string
	next int64
}

// servicesPlan is what a move of services does.
type servicesPlan struct {
	out   apitypes.MoveServicesResult
	going []goingService
	// configs are what the running ones run with there, by ID.
	configs map[int64]relconfig.Config
	active  map[int64]store.Release
}

// MoveServices moves services with all that is theirs to an environment of
// another project: data, variables, domains, releases, logs, backups, jobs.
// It takes an admin where they are who may deploy where they go. Both
// environments are on one server, of one kind and in one organization.
//
// It checks everything first and refuses with the reason. A use between a
// service that moves and one that stays is refused too, unless it is in
// req.Break. Then it answers with the move, running: progress comes as
// service_move events in both environments, and the end is audited
// service.moved or service.move_failed. All of them move or none does. With
// req.DryRun it only reports.
func (c *Core) MoveServices(ctx context.Context, a Actor, ref EnvRef, req apitypes.MoveServicesRequest) (apitypes.MoveServicesResult, error) {
	var none apitypes.MoveServicesResult
	began := now()
	from, to, plan, err := c.planServiceMove(ctx, a, ref, req)
	if err != nil {
		return none, err
	}
	if req.DryRun {
		return plan.out, nil
	}
	if err := plan.mayStart(req.Break); err != nil {
		return plan.out, err
	}

	// A closed browser tab doesn't end it halfway.
	ctx = context.WithoutCancel(ctx)
	if len(plan.configs) > 0 {
		if err := c.canDeploy(from.env); err != nil {
			return none, err
		}
	}
	if from, err = c.awake(ctx, from, a.Name); err != nil {
		return none, err
	}
	if to, err = c.awake(ctx, to, a.Name); err != nil {
		return none, err
	}
	moving := make([]movingService, len(plan.going))
	for i, g := range plan.going {
		moving[i] = movingService{ss: svcScope{from, g.svc}}
	}
	release, err := c.claimMoving(ctx, moving)
	if err != nil {
		return none, err
	}
	defer c.beginning([]envScope{from})()
	var m store.EnvironmentMove
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		m, err = c.createServiceMove(ctx, q, a, from, to, plan, began)
		return err
	})
	if err != nil {
		release()
		return none, err
	}
	names := make([]string, len(plan.going))
	for i, g := range plan.going {
		names[i] = g.svc.Name
	}
	c.audit(ctx, a, "service.move", &from.project, &from.env, from.String(), fmt.Sprintf("moving %s to another project", strings.Join(names, ", ")))
	mv, err := c.toServiceMove(ctx, a, m)
	plan.out.Move = &mv
	c.publishServiceMove(from, to)
	if c.moves.beginHook != nil {
		c.moves.beginHook(m.ID)
	}
	c.startMoves([]int64{m.ID}, []func(){release})
	return plan.out, err
}

// planServiceMove checks that a may move the services req names out of ref,
// and says what that does. It changes nothing.
func (c *Core) planServiceMove(ctx context.Context, a Actor, ref EnvRef, req apitypes.MoveServicesRequest) (from, to envScope, plan servicesPlan, err error) {
	a.dryRun = req.DryRun
	if from, to, err = c.bothEnvs(ctx, a, ref, EnvRef{req.Project, req.Environment}); err != nil {
		return from, to, plan, err
	}
	if err := mayTakeServices(from, to); err != nil {
		return from, to, plan, err
	}
	if err := errors.Join(notMovingData(ctx, c.store.Queries, from), notMovingData(ctx, c.store.Queries, to), c.canMoveServicesOn(from.env.ServerID)); err != nil {
		return from, to, plan, err
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if plan, err = c.planServices(ctx, q, from, to, req.Services); err != nil {
			return err
		}
		return errDryRun
	})
	if errors.Is(err, errDryRun) {
		err = nil
	}
	return from, to, plan, err
}

// mayStart refuses a move that something still blocks, or that breaks a use
// which isn't in accepted.
func (p servicesPlan) mayStart(accepted []apitypes.ServiceUse) error {
	if len(p.out.Blocks) > 0 {
		lines := make([]string, len(p.out.Blocks))
		for i, b := range p.out.Blocks {
			lines[i] = b.Message
		}
		return conflict("the services can't move yet: %s", strings.Join(lines, "; "))
	}
	var lost []string
	for _, b := range p.out.Breaks {
		if !slices.Contains(accepted, apitypes.ServiceUse{Service: b.Service, Uses: b.Uses}) {
			lost = append(lost, fmt.Sprintf("%s uses %s (%s)", b.Service, b.Uses, strings.Join(b.Variables, ", ")))
		}
	}
	if len(lost) > 0 {
		return conflict("only one of each would move, and they lose each other: %s; move both, or list them in break to go on anyway (`--break`)", strings.Join(lost, "; "))
	}
	return nil
}

// bothEnvs are the environments of a move of services, when a may move them
// out of the first and into the second. One request for access covers one
// environment, so it refuses to ask for two.
func (c *Core) bothEnvs(ctx context.Context, a Actor, from, to EnvRef) (envScope, envScope, error) {
	leave, err := c.envFor(ctx, a, from, apitypes.ScopeAdmin, movingServices)
	asks, locked := errors.AsType[*LockedError](err)
	if err != nil && !locked {
		return leave, envScope{}, err
	}
	// The project a linked directory expects is the one they leave.
	a.ExpectedProjectID = 0
	enter, err := c.envFor(ctx, a, to, apitypes.ScopeDeploy, movingServices)
	if _, asksToo := errors.AsType[*LockedError](err); asksToo && (locked || a.granted == leave.env.ID || a.ownerApproved == leave.env.ID) {
		return leave, enter, errf(apitypes.CodeForbidden, "both %s and %s need an approval, and a request covers one environment: someone who may approve there moves the services", leave, enter)
	}
	if err == nil && a.revealsIn(enter) && !a.revealsIn(leave) {
		return leave, enter, errf(apitypes.CodeForbidden, "you may read secret values in %s but not in %s, and the services bring theirs; someone who may read them in both moves the services", enter, leave)
	}
	if locked && (err == nil || CodeOf(err) == apitypes.CodeNotFound) {
		err = asks
	}
	return leave, enter, err
}

func mayTakeServices(from, to envScope) error {
	if err := errors.Join(notArchived(from.project), notArchived(to.project), notShared(from.project, "move services out of"), notShared(to.project, "move services to")); err != nil {
		return err
	}
	switch {
	case from.project.ID == to.project.ID:
		return invalid("%s and %s are of one project; services move to another one", from, to)
	case from.env.Preview || to.env.Preview:
		return invalid("a preview's services don't move: they are copies, gone once it closes")
	case from.env.Kind != to.env.Kind:
		return invalid("%s is %s and %s is %s: services move between environments of one kind", from, from.env.Kind, to, to.env.Kind)
	case from.env.ServerID != to.env.ServerID:
		return invalid("%s is on another server than %s; move one of the environments there first (`dock env move`)", to, from)
	}
	return nil
}

// canMoveServicesOn refuses a server whose dock wouldn't give a service its
// volume in another project.
func (c *Core) canMoveServicesOn(serverID int64) error {
	if serverID == c.localID || c.nodes == nil || c.nodes.State(serverID).Hello.Protocol >= remote.ServiceMoveProtocol {
		return nil
	}
	return invalid("the server runs an older dock, or hasn't connected yet, and can't move services between projects; a platform operator has to update it (`dock update apply`)")
}

// planServices moves the services asked for in q's transaction, which the
// caller rolls back, and says what that does.
func (c *Core) planServices(ctx context.Context, q *store.Queries, from, to envScope, ask []apitypes.ServiceToMove) (servicesPlan, error) {
	p := servicesPlan{configs: map[int64]relconfig.Config{}, active: map[int64]store.Release{}, out: apitypes.MoveServicesResult{
		Services: []apitypes.ServiceMoveEffect{}, Breaks: []apitypes.ServiceMoveBreak{}, Blocks: []apitypes.ServiceMoveBlock{},
		Copies: []string{}, Gains: []string{}, Paths: []string{}, ByHand: []string{}, LoseSight: []string{}, Tokens: []string{},
	}}
	for _, es := range []envScope{from, to} {
		if err := errors.Join(stillNamed(ctx, q, es), notMovingIn(ctx, q, es, "move services")); err != nil {
			return p, err
		}
	}
	block := func(service, format string, args ...any) {
		p.out.Blocks = append(p.out.Blocks, apitypes.ServiceMoveBlock{Service: service, Message: fmt.Sprintf(format, args...)})
	}

	svcs, err := q.ListServices(ctx, from.env.ID)
	if err != nil {
		return p, err
	}
	pending, err := c.pendingChanges(ctx, q, from, false)
	if err != nil {
		return p, err
	}
	there, err := c.namesThere(ctx, q, to.env.ID)
	if err != nil {
		return p, err
	}
	asked := map[string]bool{}
	for _, w := range ask {
		asked[w.Service] = true
	}
	stateful := map[int64]bool{}
	for _, w := range ask {
		i := slices.IndexFunc(svcs, func(s store.Service) bool { return s.Name == w.Service })
		if i < 0 {
			return p, notFound("no service %q in %s", w.Service, from)
		}
		s, ss := svcs[i], svcScope{from, svcs[i]}
		if slices.ContainsFunc(p.going, func(g goingService) bool { return g.svc.ID == s.ID }) {
			continue
		}
		name := cmp.Or(w.Name, s.Name)
		switch {
		case s.ArchivedAt != nil:
			return p, invalid("service %s is archived", ss)
		case s.Staged == "create":
			block(s.Name, "%s is staged, not created yet; apply the environment's changes (`dock apply`) first", s.Name)
		case pending.CountFor(s.Name) > 0:
			block(s.Name, "%s has staged changes; apply or discard them first", s.Name)
		}
		if err := validServiceName(name); err != nil {
			block(s.Name, "%s", err.Error())
			name = "dry-run-" + randomHex(8)
		} else if there[name] {
			block(s.Name, "%s has a %s already; give %s another name there", to, name, s.Name)
			name = "dry-run-" + randomHex(8)
		} else if err := c.notAnswered(ctx, q, to.env.ID, s.ID, name); err != nil {
			block(s.Name, "%s", err.Error())
		}
		there[name] = true
		if r, err := q.GetInFlightRelease(ctx, s.ID); err == nil {
			block(s.Name, "release %d of %s is deploying; wait until it is done", r.Number, s.Name)
		} else if !store.IsNotFound(err) {
			return p, err
		}
		if c.uploading(s.ID) {
			block(s.Name, "source for %s is being uploaded; wait until it is deployed", s.Name)
		}
		if c.claims.Busy(s.ID) {
			block(s.Name, "a backup, snapshot or restore of %s is running; wait until it is done", s.Name)
		} else if err := c.volumes.RestoreWriting(ss.public(), "move"); err != nil {
			block(s.Name, "%s", err.Error())
		}
		vols, err := q.ListVolumes(ctx, s.ID)
		if err != nil {
			return p, err
		}
		stateful[s.ID] = slices.ContainsFunc(vols, func(v store.Volume) bool { return !v.Pending })
		if active, err := q.GetActiveRelease(ctx, s.ID); err == nil && s.StoppedAt == nil {
			p.active[s.ID] = active
		} else if err != nil && !store.IsNotFound(err) {
			return p, err
		}
		p.going = append(p.going, goingService{svc: s, name: name})
	}

	for _, s := range svcs {
		scope, key, ok := strings.Cut(s.DatabaseUrlVariable, ".")
		uses := slices.ContainsFunc(svcs, func(o store.Service) bool { return o.Name == scope })
		if ok && uses && s.ArchivedAt == nil && asked[s.Name] != asked[scope] {
			block(s.Name, "Dock opens the database %s with %s of %s, and only one of them moves; move both, or change its database_url_variable first", s.Name, key, scope)
		}
	}
	if service, err := c.deploysAwayFrom(ctx, q, from, p.going); err != nil {
		return p, err
	} else if service != "" {
		block(service, "a deploy of %s runs that puts its old variables back if it fails, and those refer to what moves; wait until it is done", service)
	}
	if err := c.planBreaks(ctx, q, from, to, svcs, &p); err != nil {
		return p, err
	}
	if err := c.planAround(ctx, q, from, to, &p); err != nil {
		return p, err
	}
	if err := c.carryOver(ctx, q, from, to, p.going); err != nil {
		return p, err
	}
	for _, g := range p.going {
		if g.name == g.svc.Name {
			continue
		}
		typed, err := c.byName(ctx, q, to.env.ID, g.svc.Name)
		if err != nil {
			return p, err
		}
		for _, at := range typed[g.svc.Name] {
			scope, key, _ := strings.Cut(at, ".")
			if i := slices.IndexFunc(p.going, func(o goingService) bool { return o.name == scope }); i >= 0 {
				p.out.ByHand = append(p.out.ByHand, p.going[i].svc.Name+"."+key)
			}
		}
	}
	p.out.ByHand = slices.Compact(slices.Sorted(slices.Values(p.out.ByHand)))
	for _, g := range p.going {
		if _, runs := p.active[g.svc.ID]; !runs {
			continue
		}
		cfg, err := c.configThere(ctx, q, to, g, p.active[g.svc.ID])
		if err != nil {
			block(g.svc.Name, "%s", err.Error())
			continue
		}
		p.configs[g.svc.ID] = cfg
	}
	clashes, err := c.answerThere(ctx, q, from, to, p.going, p.configs)
	if err != nil {
		return p, err
	}
	p.out.Blocks = append(p.out.Blocks, clashes...)
	hows := howTheyMove(p, stateful)
	for _, g := range p.going {
		name := g.name
		if strings.HasPrefix(name, "dry-run-") {
			name = g.svc.Name
		}
		p.out.Services = append(p.out.Services, apitypes.ServiceMoveEffect{Service: g.svc.Name, Name: name, How: hows[g.svc.ID]})
	}
	return p, nil
}

// howTheyMove says for each service whether it stops. One with a volume
// does, and whatever uses one that does.
func howTheyMove(p servicesPlan, stateful map[int64]bool) map[int64]apitypes.ServiceMoveHow {
	hows := map[int64]apitypes.ServiceMoveHow{}
	held := []relconfig.Config{}
	for _, g := range p.going {
		hows[g.svc.ID] = apitypes.MovesIdle
		if _, runs := p.active[g.svc.ID]; !runs {
			continue
		}
		hows[g.svc.ID] = apitypes.MovesBeside
		if stateful[g.svc.ID] {
			hows[g.svc.ID] = apitypes.MovesStopped
			held = append(held, p.configs[g.svc.ID])
		}
	}
	for more := true; more; {
		more = false
		for _, g := range p.going {
			cfg := p.configs[g.svc.ID]
			if hows[g.svc.ID] == apitypes.MovesBeside && slices.ContainsFunc(held, func(used relconfig.Config) bool { return reaches(cfg, used) }) {
				hows[g.svc.ID], more = apitypes.MovesWaiting, true
				held = append(held, cfg)
			}
		}
	}
	return hows
}

// reaches reports whether what runs with cfg calls what runs with used.
func reaches(cfg, used relconfig.Config) bool {
	return slices.ContainsFunc(used.Aliases, func(name string) bool { return calls(cfg, name) })
}

// planBreaks finds the uses between the services that move and those that
// stay, of shared databases too, and the shared variables that change.
func (c *Core) planBreaks(ctx context.Context, q *store.Queries, from, to envScope, svcs []store.Service, p *servicesPlan) error {
	ev, err := loadEnvVars(ctx, q, from, svcs, nil)
	if err != nil {
		return err
	}
	theirs, err := loadEnvVars(ctx, q, to, nil, nil)
	if err != nil {
		return err
	}
	moves := map[string]bool{}
	for _, g := range p.going {
		moves[g.svc.Name] = true
	}
	names, hosts, stay := map[int64]string{}, map[string]string{}, []string{}
	for _, s := range svcs {
		if s.ArchivedAt == nil {
			names[s.ID], hosts[s.Name] = s.Name, s.Name
			if !moves[s.Name] {
				stay = append(stay, s.Name)
			}
		}
	}
	mapped := sameDatabases(ev.conns, theirs.conns)
	shared := map[string]store.ListEnvironmentConnectionsRow{}
	for _, conn := range ev.conns {
		shared[conn.DatabaseConnection.Name] = conn
		hosts[conn.DatabaseConnection.Name] = conn.DatabaseConnection.Name
	}
	earlier, err := c.earlierNames(ctx, q, svcs)
	if err != nil {
		return err
	}
	maps.Copy(hosts, earlier)
	typed, err := c.byName(ctx, q, from.env.ID, slices.Collect(maps.Keys(hosts))...)
	if err != nil {
		return err
	}
	for name, now := range earlier {
		typed[now] = append(typed[now], typed[name]...)
		delete(typed, name)
	}
	var vars []links.Variable
	own := map[string]map[string]bool{}
	for _, v := range ev.vars {
		scope := ""
		if v.ServiceID != nil {
			if scope = names[*v.ServiceID]; scope == "" {
				continue
			}
		}
		for _, sealed := range [][]byte{v.Value, v.PendingValue} {
			val, err := c.openValue(sealed, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
			if err != nil {
				return err
			}
			if val != nil {
				vars = append(vars, links.Variable{Service: scope, Key: v.Key, Value: *val})
			}
		}
		if v.Value != nil {
			if own[scope] == nil {
				own[scope] = map[string]bool{}
			}
			own[scope][v.Key] = true
		}
	}
	// gets says whether one of those services has a shared variable's value.
	gets := func(services []string, key string) bool {
		return slices.ContainsFunc(services, func(s string) bool { return !own[s][key] })
	}
	moving := slices.Sorted(maps.Keys(moves))
	for key := range own[""] {
		if gets(moving, key) {
			p.out.Copies = append(p.out.Copies, key)
		}
	}
	for _, v := range theirs.vars {
		if v.ServiceID == nil && v.Value != nil && !own[""][v.Key] && gets(moving, v.Key) {
			p.out.Gains = append(p.out.Gains, v.Key)
		}
	}
	slices.Sort(p.out.Copies)
	slices.Sort(p.out.Gains)

	there, err := c.namesThere(ctx, q, to.env.ID)
	if err != nil {
		return err
	}
	for _, l := range links.With(links.Find(hosts, vars), typed) {
		l.Variables = slices.Compact(l.Variables)
		conn, isShared := shared[l.To]
		if isShared {
			users := moving
			if l.From != "" {
				users = slices.DeleteFunc(slices.Clone(moving), func(s string) bool { return s != l.From })
			} else if l.Variables = slices.DeleteFunc(l.Variables, func(key string) bool { return !gets(moving, key) }); len(l.Variables) == 0 {
				continue
			}
			if len(users) == 0 {
				continue
			}
			switch mine, ok := mapped[l.To]; {
			case !ok:
				connect := fmt.Sprintf("dock db connect %s -p %s -e %s --data %s", conn.Service.Name, to.project.Name, to.env.Name, conn.Data)
				if conn.DatabaseConnection.Access != string(apitypes.DatabaseRead) {
					connect += " --write"
				}
				p.out.Blocks = append(p.out.Blocks, apitypes.ServiceMoveBlock{Service: users[0], Message: fmt.Sprintf(
					"%s uses the data %s of the shared database %s, which %s isn't connected to; connect it first (`%s`)", users[0], conn.Data, l.To, to, connect)})
			case mine.DatabaseConnection.Access == string(apitypes.DatabaseRead) && conn.DatabaseConnection.Access != string(apitypes.DatabaseRead):
				p.out.Blocks = append(p.out.Blocks, apitypes.ServiceMoveBlock{Service: users[0], Message: fmt.Sprintf(
					"%s writes to the shared database %s, which %s may only read; give it write access first", users[0], l.To, to)})
			case mine.DatabaseConnection.Host != conn.DatabaseConnection.Host:
				for _, at := range typed[l.To] {
					if user, key, _ := strings.Cut(at, "."); slices.Contains(l.Variables, key) && (slices.Contains(users, user) || user == links.Shared && l.From == "") {
						p.out.Blocks = append(p.out.Blocks, apitypes.ServiceMoveBlock{Service: users[0], Message: fmt.Sprintf(
							"%s has the address of the shared database %s typed in, which is %s in %s; use a reference there first", key, l.To, mine.DatabaseConnection.Host, to)})
					}
				}
			default:
			}
			continue
		}
		b := apitypes.ServiceMoveBreak{Service: cmp.Or(l.From, links.Shared), Uses: l.To, Variables: l.Variables}
		switch {
		case l.From == "":
			users := moving
			if moves[l.To] {
				users = stay
			} else {
				b.Along = l.To
			}
			if b.Variables = slices.DeleteFunc(b.Variables, func(key string) bool { return !gets(users, key) }); len(b.Variables) == 0 || len(users) == 0 {
				continue
			}
		case moves[l.From] == moves[l.To]:
			continue
		case moves[l.From]:
			b.Along = l.To
		default:
			b.Along = l.From
		}
		b.Namesake = !moves[l.To] && slices.ContainsFunc(slices.Collect(maps.Keys(there)), func(name string) bool { return hosts[name] == l.To })
		p.out.Breaks = append(p.out.Breaks, b)
	}
	return nil
}

// sameDatabases maps the connections of one environment to those another
// has to the same database, by name.
func sameDatabases(from, to []store.ListEnvironmentConnectionsRow) map[string]store.ListEnvironmentConnectionsRow {
	out := map[string]store.ListEnvironmentConnectionsRow{}
	for _, f := range from {
		for _, t := range to {
			if t.DatabaseConnection.DatabaseID == f.DatabaseConnection.DatabaseID {
				out[f.DatabaseConnection.Name] = t
			}
		}
	}
	return out
}

// planAround finds what stays that knew the services: who sees them, the
// Compose file that has them and the open previews that copy them.
func (c *Core) planAround(ctx context.Context, q *store.Queries, from, to envScope, p *servicesPlan) error {
	if src, err := q.GetComposeSource(ctx, from.env.ID); err == nil {
		p.out.ComposeFile = src.Repo + "/" + src.Path
	} else if !store.IsNotFound(err) {
		return err
	}
	rows, err := q.ListWhoOnlySees(ctx, store.ListWhoOnlySeesParams{ProjectID: &from.project.ID, EnvironmentID: &from.env.ID, ToProjectID: &to.project.ID, ToEnvironmentID: &to.env.ID, Now: new(now()), NowUnix: new(now().Unix())})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Token {
			p.out.Tokens = append(p.out.Tokens, r.Who)
		} else {
			p.out.LoseSight = append(p.out.LoseSight, r.Who)
		}
	}
	paths, err := q.ListProjectDomainPaths(ctx, from.project.ID)
	if err != nil {
		return err
	}
	ids := serviceIDsOf(p.going)
	for _, r := range paths {
		if slices.Contains(ids, r.ServiceID) != slices.Contains(ids, r.DomainServiceID) && r.DomainProjectID != to.project.ID && r.ProjectID != to.project.ID {
			p.out.Paths = append(p.out.Paths, r.Hostname+r.Path)
		}
	}
	previews, err := previewsLeft(ctx, q, from, ids)
	p.out.Previews = len(previews)
	return err
}

func serviceIDsOf(going []goingService) []int64 {
	ids := make([]int64, len(going))
	for i, g := range going {
		ids[i] = g.svc.ID
	}
	return ids
}

// carryOver hands services to another environment in q's transaction, with
// their variables, issues, sites and names. Their variables keep their
// values: each gets the shared ones it had as its own, a reference to one
// that goes along has its new name, and one to a service that stays becomes
// the value it had. So does a reference of one that stays to one that goes.
func (c *Core) carryOver(ctx context.Context, q *store.Queries, from, to envScope, going []goingService) error {
	ev, err := loadEnvVars(ctx, q, from, nil, nil)
	if err != nil {
		return err
	}
	was, err := c.envResolver(ev, false)
	if err != nil {
		return err
	}
	theirs, err := q.ListEnvironmentConnections(ctx, to.env.ID)
	if err != nil {
		return err
	}
	byID, names := map[int64]goingService{}, map[string]string{}
	for _, g := range going {
		byID[g.svc.ID], names[g.svc.Name] = g, g.name
	}
	for name, conn := range sameDatabases(ev.conns, theirs) {
		names[name] = conn.DatabaseConnection.Name
	}
	// literal is a reference's value, or the reference when it has none.
	literal := func(ref, scope, key string) string {
		if v, err := was.value(scope, key); err == nil {
			return v
		}
		return ref
	}
	reading := map[string]bool{}
	var there func(val string) string
	there = func(val string) string {
		return links.Reference.ReplaceAllStringFunc(val, func(ref string) string {
			m := links.Reference.FindStringSubmatch(ref)
			scope, key := m[1], m[2]
			if name, ok := names[scope]; ok {
				return "${{" + name + "." + key + "}}"
			}
			raw, ok := was.vars[sharedScope][key]
			switch {
			case scope == orgScope:
				return ref
			case scope == sharedScope && ok && !reading[key]:
				reading[key] = true
				defer delete(reading, key)
				return there(raw)
			}
			return literal(ref, scope, key)
		})
	}

	if err := c.rewriteVariables(ctx, q, from, func(v store.Variable, val string) string {
		if v.ServiceID != nil {
			if _, goes := byID[*v.ServiceID]; goes {
				return val
			}
		}
		return links.Reference.ReplaceAllStringFunc(val, func(ref string) string {
			m := links.Reference.FindStringSubmatch(ref)
			if slices.ContainsFunc(going, func(g goingService) bool { return g.svc.Name == m[1] }) {
				return literal(ref, m[1], m[2])
			}
			return ref
		})
	}); err != nil {
		return err
	}

	has := map[int64]map[string]bool{}
	for _, v := range ev.vars {
		if v.ServiceID == nil {
			continue
		}
		g, goes := byID[*v.ServiceID]
		if !goes {
			continue
		}
		shared, isShared := was.vars[sharedScope][v.Key]
		if v.Value != nil || isShared {
			if has[g.svc.ID] == nil {
				has[g.svc.ID] = map[string]bool{}
			}
			has[g.svc.ID][v.Key] = true
		}
		handOver := func(sealed []byte) ([]byte, error) {
			val, err := c.openValue(sealed, variableAAD(from.env.ID, v.ServiceID, v.Key), v.Key)
			if err != nil || val == nil {
				return nil, err
			}
			next := ownAddress(g.svc, v.Key, there(*val), g.svc.Name, g.name)
			return c.box.Seal([]byte(next), variableAAD(to.env.ID, v.ServiceID, v.Key))
		}
		live, err := handOver(v.Value)
		if v.Value == nil && isShared {
			// Only staged as its own, so it runs with the shared one.
			live, err = c.box.Seal([]byte(there(shared)), variableAAD(to.env.ID, v.ServiceID, v.Key))
		}
		if err != nil {
			return err
		}
		staged, err := handOver(v.PendingValue)
		if err != nil {
			return err
		}
		if err := q.MoveVariable(ctx, store.MoveVariableParams{EnvironmentID: to.env.ID, Value: live, PendingValue: staged, ID: v.ID}); err != nil {
			return err
		}
	}
	for _, g := range going {
		for _, key := range slices.Sorted(maps.Keys(was.vars[sharedScope])) {
			if has[g.svc.ID][key] {
				continue
			}
			sealed, err := c.box.Seal([]byte(there(was.vars[sharedScope][key])), variableAAD(to.env.ID, &g.svc.ID, key))
			if err != nil {
				return err
			}
			if err := q.InsertLiveVariable(ctx, store.InsertLiveVariableParams{EnvironmentID: to.env.ID, ServiceID: &g.svc.ID, Key: key, Value: sealed, UpdatedAt: now()}); err != nil {
				return err
			}
		}
		svc, err := q.GetService(ctx, g.svc.ID)
		if err != nil {
			return err
		}
		// A shared variable is its own there.
		scope, key, ok := strings.Cut(svc.DatabaseUrlVariable, ".")
		if name, goes := names[scope]; ok && (goes || scope == sharedScope) {
			if goes {
				key = name + "." + key
			}
			if _, err := q.SetServiceDatabaseSettings(ctx, store.SetServiceDatabaseSettingsParams{Database: svc.Database, DatabaseUrlVariable: key, ID: svc.ID}); err != nil {
				return err
			}
		}
		if err := leavePlace(ctx, q, svcScope{from, g.svc}, g.next); err != nil {
			return err
		}
		err = q.SetServiceEnvironment(ctx, store.SetServiceEnvironmentParams{EnvironmentID: to.env.ID, Name: g.name, ID: g.svc.ID})
		if store.IsUnique(err) {
			return conflict("%s has a service %s already, archived or not; give %s another name there", to, g.name, g.svc.Name)
		}
		if err := errors.Join(err,
			q.MoveServiceErrorIssues(ctx, store.MoveServiceErrorIssuesParams{ProjectID: to.project.ID, EnvironmentID: to.env.ID, ServiceID: g.svc.ID}),
			q.MoveServiceVulnIgnores(ctx, store.MoveServiceVulnIgnoresParams{ToProjectID: to.project.ID, OrgID: from.project.OrgID, ProjectID: from.project.ID, ServiceID: g.svc.ID}),
			moveSites(ctx, q, to, g.svc.ID),
		); err != nil {
			return err
		}
	}
	return nil
}

// configThere is what g runs with in to, once it was carried over, from
// what it runs with now. answerThere adds its earlier names.
func (c *Core) configThere(ctx context.Context, q *store.Queries, to envScope, g goingService, active store.Release) (relconfig.Config, error) {
	was, err := c.openConfig(active)
	if err != nil {
		return was, err
	}
	svc, err := q.GetService(ctx, g.svc.ID)
	if err != nil {
		return was, err
	}
	cfg, err := c.resolveConfig(ctx, q, svcScope{to, svc}, was.Repo, c.liveVars(q, to))
	cfg.Published = cfg.Published || was.Published
	return cfg, err
}

// answerThere has each service, once they were carried over, answer to a
// name it had while one that moves along still calls it that, in a command
// or a job too, or would once it starts. It answers with those that can't:
// the environment has something else of that name.
func (c *Core) answerThere(ctx context.Context, q *store.Queries, from, to envScope, going []goingService, configs map[int64]relconfig.Config) ([]apitypes.ServiceMoveBlock, error) {
	theirs, err := c.namesThere(ctx, q, to.env.ID)
	if err != nil {
		return nil, err
	}
	stays, err := c.namesThere(ctx, q, from.env.ID)
	if err != nil {
		return nil, err
	}
	left, err := q.ListServices(ctx, from.env.ID)
	if err != nil {
		return nil, err
	}
	earlier, err := c.earlierNames(ctx, q, left)
	if err != nil {
		return nil, err
	}
	var clashes []apitypes.ServiceMoveBlock
	last, err := lastCalled(ctx, q, from.env.ID)
	if err != nil {
		return nil, err
	}
	had, err := lastCalled(ctx, q, to.env.ID)
	if err != nil {
		return nil, err
	}
	for _, g := range going {
		places, err := q.ListServicePlaces(ctx, g.svc.ID)
		if err != nil {
			return nil, err
		}
		aliases := []string{g.name}
		for _, p := range places {
			// The name is that of whoever answers to it now, or else had it
			// last. One from yet another project only stays.
			holds, ok := last[p.Name]
			another := ok && holds != g.svc.ID
			if !ok {
				keeps, _, err := c.answersTo(ctx, q, g.svc.ID, p.Name)
				if err != nil {
					return nil, err
				}
				another = !keeps
			}
			for _, o := range going {
				if o.svc.ID == g.svc.ID || another {
					continue
				}
				now, _, err := c.answersTo(ctx, q, o.svc.ID, p.Name)
				if err != nil {
					return nil, err
				}
				another = now || o.svc.Name == p.Name
			}
			if another || stays[p.Name] || earlier[p.Name] != "" || slices.Contains(aliases, p.Name) {
				continue
			}
			typed, err := c.byName(ctx, q, to.env.ID, p.Name)
			if err != nil {
				return nil, err
			}
			caller := slices.IndexFunc(going, func(o goingService) bool {
				return calls(configs[o.svc.ID], p.Name) || slices.ContainsFunc(typed[p.Name], func(at string) bool { return strings.HasPrefix(at, o.name+".") })
			})
			if caller < 0 {
				continue
			}
			answered := c.notAnswered(ctx, q, to.env.ID, g.svc.ID, p.Name)
			switch {
			case answered != nil && CodeOf(answered) != apitypes.CodeConflict:
				return nil, answered
			case answered != nil || theirs[p.Name] || had[p.Name] != 0 && had[p.Name] != g.svc.ID:
				clashes = append(clashes, apitypes.ServiceMoveBlock{Service: going[caller].svc.Name, Message: fmt.Sprintf(
					"%s has the address %s typed in, which is something else in %s; use a reference there first", going[caller].svc.Name, p.Name, to)})
			default:
				aliases = append(aliases, p.Name)
			}
		}
		if cfg, runs := configs[g.svc.ID]; runs {
			cfg.Aliases = aliases
			configs[g.svc.ID] = cfg
		}
	}
	return clashes, nil
}

// createServiceMove writes down a move of services, with the release each
// running one gets there. Those are in flight until the switch, so nothing
// else deploys them.
func (c *Core) createServiceMove(ctx context.Context, q *store.Queries, a Actor, from, to envScope, plan servicesPlan, began time.Time) (store.EnvironmentMove, error) {
	var none store.EnvironmentMove
	for _, es := range []envScope{from, to} {
		if _, deleting := c.envDeletes.Load(es.project.ID); deleting {
			return none, busy("an environment of project %s is being deleted; move the services once that finishes", es.project.Name)
		}
		if err := errors.Join(notMovingIn(ctx, q, es, "move services"), stillNamed(ctx, q, es)); err != nil {
			return none, err
		}
		if err := stillThere(ctx, q, es, from.env.ServerID); err != nil {
			return none, err
		}
	}
	m, err := q.CreateServiceMove(ctx, store.CreateServiceMoveParams{EnvironmentID: from.env.ID, ToEnvironmentID: &to.env.ID, ServerID: from.env.ServerID, CreatedBy: a.Name, StartedAt: began})
	if err != nil {
		return none, err
	}
	for i, g := range plan.going {
		was, runs := plan.active[g.svc.ID]
		if err := stillAs(ctx, q, from, g.svc, was.ID); err != nil {
			return none, err
		}
		if r, err := q.GetInFlightRelease(ctx, g.svc.ID); err == nil {
			return none, deployInProgress(svcScope{from, g.svc}, r)
		} else if !store.IsNotFound(err) {
			return none, err
		}
		how := plan.out.Services[i].How
		row := store.AddServiceMoveServiceParams{
			MoveID: m.ID, ServiceID: g.svc.ID, Stateful: how == apitypes.MovesStopped, Name: g.svc.Name, NewName: g.name, Beside: how == apitypes.MovesBeside,
		}
		if runs {
			cfg := plan.configs[g.svc.ID]
			_, rel, err := c.createRelease(ctx, q, a, svcScope{from, g.svc}, releaseSpec{source: apitypes.SourceConfig, config: &cfg}, c.liveVars(q, from))
			if err != nil {
				return none, err
			}
			if err := q.SetReleaseValuesElsewhere(ctx, store.SetReleaseValuesElsewhereParams{ValuesElsewhere: true, ID: rel.ID}); err != nil {
				return none, err
			}
			row.ReleaseID, row.NewReleaseID = &was.ID, &rel.ID
		}
		if err := q.AddServiceMoveService(ctx, row); err != nil {
			return none, err
		}
	}
	return m, nil
}

// stillThere fails when es isn't on the server it was, sleeps, or its
// project was archived.
func stillThere(ctx context.Context, q *store.Queries, es envScope, serverID int64) error {
	env, err := q.GetEnvironment(ctx, es.env.ID)
	if err != nil {
		return err
	}
	if env.ServerID != serverID {
		return busy("%s moved to another server meanwhile; move the services again", es)
	}
	if env.AsleepAt != nil {
		return busy("%s went to sleep meanwhile; move the services again", es)
	}
	p, err := q.GetProject(ctx, es.project.ID)
	return cmp.Or(err, notArchived(p))
}

// stillAs fails when svc isn't in es as it was, running release active or,
// for 0, none.
func stillAs(ctx context.Context, q *store.Queries, es envScope, svc store.Service, active int64) error {
	changed := busy("%s changed while it was moving; move it again", svcScope{es, svc})
	now, err := q.GetService(ctx, svc.ID)
	if err != nil {
		return cmp.Or(err, changed)
	}
	rel, err := q.GetActiveRelease(ctx, svc.ID)
	if err != nil && !store.IsNotFound(err) {
		return err
	}
	runs := int64(0)
	if now.StoppedAt == nil {
		runs = rel.ID
	}
	if now.EnvironmentID != es.env.ID || now.Name != svc.Name || now.ArchivedAt != nil || runs != active {
		return changed
	}
	return nil
}

// serviceMove is a move of services as its steps see it: movePart has them
// where they leave, there where they go, in the same order.
type serviceMove struct {
	movePart

	to    envScope
	there []movingService
}

func (c *Core) loadServiceMove(ctx context.Context, p movePart) (serviceMove, error) {
	sm := serviceMove{movePart: p}
	var err error
	if sm.to, err = c.envByID(ctx, *p.m.ToEnvironmentID); err != nil {
		return sm, err
	}
	if sm.svcs, err = c.loadMoving(ctx, p.es, p.m.ID); err != nil {
		return sm, err
	}
	for i := range sm.svcs {
		s := &sm.svcs[i]
		s.ss.svc.Name, s.ss.svc.EnvironmentID = s.row.Name, sm.es.env.ID
		n := movingService{ss: svcScope{sm.to, s.ss.svc}, row: s.row}
		n.ss.svc.Name, n.ss.svc.EnvironmentID = s.row.NewName, sm.to.env.ID
		if s.row.NewReleaseID != nil {
			rel, err := c.store.GetRelease(ctx, *s.row.NewReleaseID)
			if err != nil {
				return sm, err
			}
			n.rel, n.row.HostPort = &rel, rel.HostPort
		}
		sm.there = append(sm.there, n)
	}
	return sm, nil
}

// held is the part of the move that stops: requests wait for it.
func (sm serviceMove) held() movePart {
	p := sm.movePart
	p.svcs = nil
	for _, s := range sm.svcs {
		if s.row.NewReleaseID != nil && !s.row.Beside {
			p.svcs = append(p.svcs, s)
		}
	}
	return p
}

// starting are the services with a release there, those that start next to
// the old one or those that stopped.
func (sm *serviceMove) starting(beside bool) (out []*movingService) {
	for i := range sm.there {
		if s := &sm.there[i]; s.rel != nil && s.row.Beside == beside {
			out = append(out, s)
		}
	}
	return out
}

func (c *Core) forwardServices(ctx context.Context, p movePart) error {
	sm, err := c.loadServiceMove(ctx, p)
	if err != nil {
		return err
	}
	stops := len(sm.held().svcs) > 0
	for _, s := range []struct {
		step apitypes.MoveStep
		run  func(context.Context, *serviceMove) error
		skip bool
	}{
		{apitypes.MovePrepare, c.prepareServices, false},
		{apitypes.MoveStop, c.stopServices, !stops},
		{apitypes.MoveStart, c.startServices, !stops},
		{apitypes.MoveSwitch, c.switchServices, false},
	} {
		if s.skip {
			continue
		}
		if err := c.moveStep(ctx, sm.es, &sm.m, s.step); err != nil {
			return err
		}
		if err := s.run(ctx, &sm); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) prepareServices(ctx context.Context, sm *serviceMove) error {
	if err := c.clearSource(ctx, []movePart{sm.movePart}); err != nil {
		return err
	}
	_, rt, err := c.moveRuntimes(sm.m)
	if err != nil {
		return err
	}
	labels := node.Labels{ControlPlane: c.install, Project: strconv.FormatInt(sm.to.project.ID, 10), Environment: strconv.FormatInt(sm.to.env.ID, 10)}
	if err := rt.EnsureNetwork(ctx, sm.to.public().Network(), labels); err != nil {
		return fmt.Errorf("create the network of %s: %w", sm.to, c.nodeErr(sm.m.ToServerID, err))
	}
	for _, s := range sm.there {
		if s.rel == nil {
			continue
		}
		cfg, err := c.openConfig(*s.rel)
		if err != nil {
			return err
		}
		// One the server won't give it there fails the move before it stops.
		for _, m := range cfg.Mounts {
			if err := rt.EnsureVolume(ctx, m.DockerName, c.labels(s.ss, 0)); err != nil {
				return fmt.Errorf("give %s its volume %s: %w", s.ss.svc.Name, m.Volume, c.nodeErr(sm.m.ToServerID, err))
			}
		}
		if err := c.store.SetReleaseStatus(ctx, store.SetReleaseStatusParams{Status: string(apitypes.ReleaseStarting), ID: s.rel.ID}); err != nil {
			return err
		}
	}
	return c.startThere(ctx, sm, sm.starting(true))
}

// stopServices holds the requests of the services that stop, and stops them
// for good: nothing writes to their volumes after it.
func (c *Core) stopServices(ctx context.Context, sm *serviceMove) error {
	return c.moveStop(ctx, []movePart{sm.held()})
}

// startServices starts the services that stopped, each once those it uses
// run.
func (c *Core) startServices(ctx context.Context, sm *serviceMove) error {
	left := sm.starting(false)
	configs := map[int64]relconfig.Config{}
	for _, s := range left {
		cfg, err := c.openConfig(*s.rel)
		if err != nil {
			return err
		}
		configs[s.ss.svc.ID] = cfg
	}
	for len(left) > 0 {
		waits := func(s *movingService) bool {
			return slices.ContainsFunc(left, func(o *movingService) bool {
				return o != s && reaches(configs[s.ss.svc.ID], configs[o.ss.svc.ID])
			})
		}
		ready := slices.DeleteFunc(slices.Clone(left), waits)
		if len(ready) == 0 {
			// They use each other.
			ready = left
		}
		if err := c.startThere(ctx, sm, ready); err != nil {
			return err
		}
		left = slices.DeleteFunc(slices.Clone(left), func(s *movingService) bool { return slices.Contains(ready, s) })
	}
	return nil
}

// startThere starts services in the environment they go to, at once, until
// each is healthy.
func (c *Core) startThere(ctx context.Context, sm *serviceMove, svcs []*movingService) error {
	_, rt, err := c.moveRuntimes(sm.m)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	errs := make([]error, len(svcs))
	for i, s := range svcs {
		goErr(&wg, c.log, "starting a service that moves", &errs[i], func() error { return c.startOnTarget(ctx, sm.to, sm.m, rt, s) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// switchServices hands the services over, all in one transaction, and lets
// the requests that waited go on. It fails when what started isn't what
// they would run with by now.
func (c *Core) switchServices(ctx context.Context, sm *serviceMove) error {
	c.renameMu.Lock()
	defer c.renameMu.Unlock()
	unlock := c.alerting.Exclusive()
	var alerts []store.Alert
	var ended []store.AccessRequest
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		alerts = nil
		var err error
		if alerts, err = c.handOver(ctx, q, sm); err != nil {
			return err
		}
		ended, err = q.EndEnvironmentAccessRequests(ctx, store.EndEnvironmentAccessRequestsParams{Now: new(now()), Comment: servicesMovedComment, EnvironmentID: sm.es.env.ID})
		return err
	})
	if err == nil {
		c.alerting.Put(slices.DeleteFunc(slices.Clone(alerts), func(r store.Alert) bool { return r.ResolvedAt != nil })...)
	}
	unlock()
	if err != nil {
		return err
	}
	sm.m.Step = string(apitypes.MoveCleanup)

	rt := c.runtime(sm.m.ToServerID)
	for _, s := range sm.there {
		if s.rel == nil {
			continue
		}
		_ = c.goLive(ctx, s.ss, func() error { return nil })
		ct, err := rt.Inspect(ctx, s.row.ContainerID)
		if err != nil {
			ct = node.Container{}
		}
		c.setStatus(s.ss, apitypes.ServiceStatus{State: apitypes.ServiceRunning, Health: apitypes.HealthState(ct.Health), StartedAt: startedAt(ct)})
		c.adoptHealth(ctx, s.ss, s.row.ContainerID)
	}
	if held := sm.held().svcs; len(held) > 0 {
		c.hold(held, false)
		if err := c.store.SetEnvironmentMoveDowntime(ctx, store.SetEnvironmentMoveDowntimeParams{DowntimeTo: new(now()), ID: sm.m.ID}); err != nil {
			c.log.Warn("record the end of a move's hold", "move", sm.m.ID, "err", err)
		}
	}
	if err := c.routeMoved(ctx, sm); err != nil {
		c.log.Warn("apply routes after a move", "move", sm.m.ID, "err", err)
	}
	c.endedRequests(ctx, ended)
	for _, r := range alerts {
		if r.ResolvedAt == nil {
			c.publishAlert(r)
		}
	}
	c.kickJobs()
	c.followServer(ctx, sm.m.ToServerID)
	// Who reads the logs or has a connection open through the project they
	// left may not see them now.
	c.accessChanged(accessChange{orgID: sm.es.project.OrgID})
	return nil
}

// handOver is the switch in q's transaction. It answers with the services'
// alerts, which name them as they are now.
func (c *Core) handOver(ctx context.Context, q *store.Queries, sm *serviceMove) ([]store.Alert, error) {
	for _, es := range []envScope{sm.es, sm.to} {
		if err := errors.Join(stillNamed(ctx, q, es), stillThere(ctx, q, es, sm.m.ToServerID)); err != nil {
			return nil, err
		}
	}
	going := make([]goingService, len(sm.svcs))
	for i, s := range sm.svcs {
		active := int64(0)
		going[i] = goingService{svc: s.ss.svc, name: s.row.NewName}
		if next := sm.there[i].rel; next != nil {
			active, going[i].next = s.rel.ID, next.Number
		}
		if err := stillAs(ctx, q, sm.es, s.ss.svc, active); err != nil {
			return nil, err
		}
	}
	if err := c.stillUnused(ctx, q, sm, going); err != nil {
		return nil, err
	}
	if service, err := c.deploysAwayFrom(ctx, q, sm.es, going); err != nil {
		return nil, err
	} else if service != "" {
		return nil, busy("a deploy of %s runs that puts back variables with a reference to what moves if it fails; move them again once it is done", service)
	}
	for i, g := range going {
		if sm.there[i].rel != nil {
			continue
		}
		if err := dropCarried(ctx, q, g.svc.ID); err != nil {
			return nil, err
		}
	}
	if err := c.carryOver(ctx, q, sm.es, sm.to, going); err != nil {
		return nil, err
	}
	configs := map[int64]relconfig.Config{}
	for i, g := range going {
		if sm.there[i].rel == nil {
			continue
		}
		cfg, err := c.configThere(ctx, q, sm.to, g, *sm.svcs[i].rel)
		if err != nil {
			return nil, err
		}
		configs[g.svc.ID] = cfg
	}
	if clashes, err := c.answerThere(ctx, q, sm.es, sm.to, going, configs); err != nil {
		return nil, err
	} else if len(clashes) > 0 {
		return nil, busy("%s", clashes[0].Message)
	}
	var alerts []store.Alert
	for i, g := range going {
		if rel := sm.there[i].rel; rel != nil {
			started, err := c.openConfig(*rel)
			if err != nil {
				return nil, err
			}
			if same, err := sameConfig(started, configs[g.svc.ID]); err != nil || !same {
				return nil, cmp.Or(err, busy("the settings or variables of %s changed while it was moving; move it again", g.svc.Name))
			}
			if err := errors.Join(
				q.SupersedeRelease(ctx, sm.svcs[i].rel.ID),
				q.SetReleaseValuesElsewhere(ctx, store.SetReleaseValuesElsewhereParams{ID: rel.ID}),
				q.ActivateRelease(ctx, store.ActivateReleaseParams{FinishedAt: new(now()), ID: rel.ID}),
				q.MoveReleaseServing(ctx, store.MoveReleaseServingParams{HostPort: rel.HostPort, ContainerID: sm.there[i].row.ContainerID, ID: rel.ID}),
			); err != nil {
				return nil, err
			}
		}
		rows, err := q.MoveServiceAlerts(ctx, store.MoveServiceAlertsParams{ProjectID: &sm.to.project.ID, Project: sm.to.project.Name, Environment: sm.to.env.Name, Name: g.name, ServiceID: &g.svc.ID})
		if err != nil {
			return nil, err
		}
		alerts = append(alerts, rows...)
	}
	return alerts, q.SetEnvironmentMoveStep(ctx, store.SetEnvironmentMoveStepParams{Step: string(apitypes.MoveCleanup), ID: sm.m.ID})
}

// routeMoved sends the requests of services that moved to where they run
// now, and only then stops listening for those it held.
func (c *Core) routeMoved(ctx context.Context, sm *serviceMove) error {
	if err := c.applyRoutes(ctx, sm.m.ToServerID); err != nil {
		return err
	}
	c.endPortHolds(sm.m.FromServerID, serviceIDs(sm.svcs), func(int64, int64) bool { return true })
	return nil
}

// cleanupServices ends a move that switched: the old containers go, and
// what was made for the services where they were. It only goes forward, and
// starts over after a restart. Until all of it is gone the move isn't over,
// and says why.
func (c *Core) cleanupServices(ctx context.Context, p movePart) error {
	sm, err := c.loadServiceMove(ctx, p)
	if err != nil {
		return err
	}
	rt := c.connected(sm.m.FromServerID)
	if rt == nil {
		return errMoveWaits
	}
	if err := c.moveStep(ctx, sm.es, &sm.m, apitypes.MoveCleanup); err != nil {
		return err
	}
	if len(sm.starting(true)) > 0 {
		if err := moveWait(ctx, c.drain); err != nil {
			return err
		}
	}
	if left := c.cleanUp(ctx, rt, &sm); left != nil {
		err := c.store.SetEnvironmentMoveStatus(ctx, store.SetEnvironmentMoveStatusParams{Status: sm.m.Status, Error: left.Error(), ID: sm.m.ID})
		c.publishServiceMove(sm.es, sm.to)
		return cmp.Or(err, left)
	}
	for _, s := range sm.there {
		if s.rel != nil {
			c.releaseEvent(ctx, s.ss, *s.rel, "Moved here from another project")
			c.publishRelease(ctx, s.ss, *s.rel)
		}
	}
	c.releaseMoving(sm.m.ID)
	if err := c.store.FinishEnvironmentMove(ctx, store.FinishEnvironmentMoveParams{
		Status: string(apitypes.MoveSucceeded), Step: string(apitypes.MoveDone), FinishedAt: new(now()), ID: sm.m.ID,
	}); err != nil {
		return err
	}
	defer c.afterServiceMove(sm)
	for i, s := range sm.svcs {
		n := sm.there[i]
		c.audit(ctx, System, "service.moved", &sm.es.project, &sm.es.env, s.ss.String(), fmt.Sprintf("moved %s to another project", s.row.Name))
		c.audit(ctx, System, "service.moved", &sm.to.project, &sm.to.env, n.ss.String(), fmt.Sprintf("%s moved here from another project", n.row.NewName))
	}
	return nil
}

// cleanUp does what is left of a move after its switch, and answers with
// the first thing that couldn't be done yet. The old containers stay while
// requests may still go to them.
func (c *Core) cleanUp(ctx context.Context, rt node.Runtime, sm *serviceMove) error {
	if err := c.routeMoved(ctx, sm); err != nil {
		return fmt.Errorf("send requests to the new containers: %w", err)
	}
	var left error
	for i, s := range sm.svcs {
		left = cmp.Or(left, c.cleanupService(ctx, rt, s, sm.there[i]))
	}
	previews, err := previewsLeft(ctx, c.store.Queries, sm.es, serviceIDs(sm.svcs))
	if err != nil {
		return cmp.Or(left, err)
	}
	for _, pv := range previews {
		es, err := c.envByID(ctx, pv.EnvironmentID)
		if err == nil {
			_, err = c.closePreview(ctx, System, es, pv, pv.PrUpdatedAt, "its services moved to another project, where the next push opens it")
		}
		if err != nil {
			left = cmp.Or(left, fmt.Errorf("close the preview of #%d: %w", pv.Number, err))
		}
	}
	return left
}

// cleanupService removes what a service that moved left where it was, and
// has its WAL archived where it is now.
func (c *Core) cleanupService(ctx context.Context, rt node.Runtime, was, is movingService) error {
	if is.rel != nil {
		if err := c.retire(ctx, was.ss, was.rel.ID); err != nil {
			return fmt.Errorf("remove the old container of %s: %w", was.ss, err)
		}
	}
	if !c.pitr.On(was.ss.svc.ID) {
		return nil
	}
	old := rt.RemoveSidecar(ctx, pitr.ArchiverName(was.ss.public()), c.labels(was.ss, 0))
	if _, _, err := c.pitr.KeepArchiver(ctx, is.ss.public()); err != nil {
		return fmt.Errorf("start the WAL archiver of %s: %w", is.ss, err)
	}
	if old != nil && !errors.Is(old, node.ErrNotFound) {
		return fmt.Errorf("remove the old WAL archiver of %s: %w", was.ss, old)
	}
	return nil
}

// afterServiceMove lets go on what waited for the move in either
// environment, pushes too, and has open pages load them again.
func (c *Core) afterServiceMove(sm serviceMove) {
	for _, s := range sm.svcs {
		c.kickGit(s.ss.svc.ID, false)
	}
	c.afterMove(sm.es)
	c.afterMove(sm.to)
	c.publishServiceMove(sm.es, sm.to)
}

// stopServicesThere removes what a move that failed started, so that the
// old containers may have the volumes again.
func (c *Core) stopServicesThere(ctx context.Context, p movePart) error {
	sm, err := c.loadServiceMove(ctx, p)
	if err != nil {
		return err
	}
	for _, s := range sm.there {
		if s.rel == nil {
			continue
		}
		if err := c.removeReleaseContainers(ctx, s.ss, s.rel.ID, node.RemoveOptions{}); err != nil {
			return fmt.Errorf("remove the new container of %s: %w", s.ss.svc.Name, c.nodeErr(sm.m.ToServerID, err))
		}
	}
	return nil
}

// endServicesBack ends a move that failed, once the services run where they
// were again.
func (c *Core) endServicesBack(ctx context.Context, p movePart) error {
	sm, err := c.loadServiceMove(ctx, p)
	if err != nil {
		return err
	}
	for i, s := range sm.there {
		if s.rel == nil {
			continue
		}
		if s.rel.Status != string(apitypes.ReleaseFailed) {
			c.markFailed(*s.rel, apitypes.CodeDeployFailed, "the move to another project failed; `dock service move --status` says why")
		}
		c.freePort(ctx, s.rel.ID)
		if rel, err := c.store.GetRelease(ctx, s.rel.ID); err == nil {
			c.publishRelease(ctx, sm.svcs[i].ss, rel)
		}
	}
	c.releaseMoving(sm.m.ID)
	if err := c.store.FinishEnvironmentMove(ctx, store.FinishEnvironmentMoveParams{
		Status: string(apitypes.MoveFailed), Step: sm.m.Step, Error: sm.m.Error, FinishedAt: new(now()), ID: sm.m.ID,
	}); err != nil {
		return err
	}
	defer c.afterServiceMove(sm)
	names := make([]string, len(sm.svcs))
	for i, s := range sm.svcs {
		names[i] = s.row.Name
	}
	c.audit(ctx, System, "service.move_failed", &sm.es.project, &sm.es.env, sm.es.String(),
		fmt.Sprintf("moving %s to another project failed during %s; everything is back as it was", strings.Join(names, ", "), sm.m.Step))
	return nil
}

// ServiceMoveStatus is the running or latest move of services out of an
// environment or into it; not found if there was none. Read scope.
func (c *Core) ServiceMoveStatus(ctx context.Context, a Actor, ref EnvRef) (apitypes.ServiceMove, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeRead, "reading a move")
	if err != nil {
		return apitypes.ServiceMove{}, err
	}
	m, err := c.store.GetLatestServiceMove(ctx, es.env.ID)
	if store.IsNotFound(err) {
		return apitypes.ServiceMove{}, notFound("no service moved between %s and another project", es)
	}
	if err != nil {
		return apitypes.ServiceMove{}, err
	}
	return c.toServiceMove(ctx, a, m)
}

// publishServiceMove has pages of both environments read the move again.
func (c *Core) publishServiceMove(from, to envScope) {
	for _, es := range []envScope{from, to} {
		c.bus.publish(busEvent{orgID: es.project.OrgID, projectID: es.project.ID, envID: es.env.ID, ev: apitypes.Event{
			Type: apitypes.EventServiceMove, Project: es.project.Name, Environment: es.env.Name,
		}})
	}
}

// publishServiceMoveRow is publishServiceMove for a move's row.
func (c *Core) publishServiceMoveRow(ctx context.Context, m store.EnvironmentMove) {
	from, err := c.envByID(ctx, m.EnvironmentID)
	to, terr := c.envByID(ctx, *m.ToEnvironmentID)
	if err := errors.Join(err, terr); err != nil {
		c.log.Warn("publish a move", "move", m.ID, "err", err)
		return
	}
	c.publishServiceMove(from, to)
}
