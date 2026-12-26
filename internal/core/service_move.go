package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/links"
	"github.com/NordTempo/tempoDock/internal/core/perms"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Moving services to another project's environment on the same server (ADR
// 2026-12-25-services-move-between-projects).

// goingService is a service that moves and its name there. next is its
// first release there, 0 for the next one it gets.
type goingService struct {
	svc  store.Service
	name string
	next int64
}

const movingServices = "moving services"

// servicesPlan is what a move of services does.
type servicesPlan struct {
	out   apitypes.MoveServicesResult
	going []goingService
	// configs are what the running ones run with there, by ID.
	configs map[int64]relconfig.Config
	active  map[int64]store.Release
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
	if a.limited() || !a.holdsAt(perms.MembersRead, 0, 0, 0) {
		plan.out.LoseSight, plan.out.Tokens = howMany(plan.out.LoseSight, "people or groups"), howMany(plan.out.Tokens, plural(len(plan.out.Tokens), "token"))
	}
	if !a.holdsAt(perms.VariablesRead, to.project.ID, to.env.ID, perms.EnvKind(to.env)) {
		plan.out.Gains = howMany(plan.out.Gains, plural(len(plan.out.Gains), "shared variable"))
	}
	return from, to, plan, err
}

// howMany is how many who are, for someone who may not read their names.
func howMany(who []string, what string) []string {
	if len(who) == 0 {
		return who
	}
	return []string{fmt.Sprintf("%d %s", len(who), what)}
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
	if err == nil && !a.holdsAt(perms.VariablesRead, leave.project.ID, leave.env.ID, perms.EnvKind(leave.env)) {
		return leave, enter, errf(apitypes.CodeForbidden, "you may not read the variables of %s, and a move says what it does with them", leave)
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
		Copies: []string{}, Gains: []string{}, Paths: []string{}, LoseSight: []string{}, Tokens: []string{},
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

	for service, reason := range apartFromItsURL(svcs, func(name string) bool { return asked[name] }) {
		block(service, "%s", reason)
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
	names := make([]string, len(p.going))
	for i, g := range p.going {
		names[i] = g.name
	}
	before, err := c.byName(ctx, q, from.env.ID, names...)
	if err != nil {
		return p, err
	}
	if err := c.carryOver(ctx, q, from, to, p.going); err != nil {
		return p, err
	}
	old, err := c.oldAddresses(ctx, q, from, to, p.going, before)
	if err != nil {
		return p, err
	}
	p.out.Blocks = append(p.out.Blocks, old...)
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
		hosts[conn.DatabaseConnection.Host] = conn.DatabaseConnection.Name
	}
	earlier, err := c.earlierNames(ctx, q, svcs)
	if err != nil {
		return err
	}
	maps.Copy(hosts, earlier)
	addresses := maps.Clone(hosts)
	for _, conn := range ev.conns {
		if conn.DatabaseConnection.Name != conn.DatabaseConnection.Host {
			delete(addresses, conn.DatabaseConnection.Name)
		}
	}
	at, err := c.byName(ctx, q, from.env.ID, slices.Collect(maps.Keys(addresses))...)
	if err != nil {
		return err
	}
	typed := map[string][]string{}
	for address, name := range addresses {
		typed[name] = append(typed[name], at[address]...)
	}
	for _, s := range svcs {
		next, err := pendingSettings(s)
		if err != nil {
			return err
		}
		if next == nil || s.ArchivedAt != nil {
			continue
		}
		for address, name := range addresses {
			host := links.NewHost(address)
			for key, command := range map[string]string{"start_command": next.StartCommand, "pre_deploy_command": next.PreDeployCommand} {
				if host.InText(command) {
					typed[name] = append(typed[name], s.Name+"."+key)
				}
			}
		}
	}
	var live, next []links.Variable
	own := map[string]map[string]bool{}
	for _, v := range ev.vars {
		scope := ""
		if v.ServiceID != nil {
			if scope = names[*v.ServiceID]; scope == "" {
				continue
			}
		}
		open := func(to *[]links.Variable, sealed []byte) error {
			val, err := c.openValue(sealed, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
			if val != nil {
				*to = append(*to, links.Variable{Service: scope, Key: v.Key, Value: *val})
			}
			return err
		}
		applied := v.Value
		switch v.Pending {
		case "set":
			applied = v.PendingValue
		case "unset":
			applied = nil
		}
		if err := errors.Join(open(&live, v.Value), open(&next, applied)); err != nil {
			return err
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
	staged := map[string][]string{}
	for _, l := range links.Find(hosts, next) {
		for _, key := range l.Variables {
			staged[l.To] = append(staged[l.To], cmp.Or(l.From, links.Shared)+"."+key)
		}
	}
	for _, l := range links.With(links.With(links.Find(hosts, live), staged), typed) {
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

// planAround finds what stays that knew the services: who sees them, the
// Compose file that has them and the open previews that copy them.
func (c *Core) planAround(ctx context.Context, q *store.Queries, from, to envScope, p *servicesPlan) error {
	if src, err := q.GetComposeSource(ctx, from.env.ID); err == nil {
		p.out.ComposeFile = src.Repo + "/" + src.Path
	} else if !store.IsNotFound(err) {
		return err
	}
	rows, err := q.ListWhoOnlySees(ctx, store.ListWhoOnlySeesParams{ProjectID: &from.project.ID, EnvironmentID: &from.env.ID, ToProjectID: &to.project.ID, ToEnvironmentID: &to.env.ID, Now: new(now()), NowUnix: new(now().Unix()), Kind: int64(perms.EnvKind(from.env))})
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
// Its caller refuses services with staged changes, and a database whose URL
// variable is of a service on the other side.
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
		if _, ok := was.vars[scope][key]; !ok {
			return ref
		}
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
// what it runs with now.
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
