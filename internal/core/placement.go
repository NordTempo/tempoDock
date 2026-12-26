package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/images"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Placement: an org says which servers each of its environments runs on
// (ADR 2026-12-23-environments-run-on-servers), any it may use or named
// ones, and a new one goes near what else its project runs.

func defaultKind(name string) apitypes.EnvironmentKind {
	if name == "production" {
		return apitypes.KindProduction
	}
	return apitypes.KindNonProduction
}

// kindIn is the kind a new environment gets by its name: production when
// it is named so, or when the org already runs production under that name
// (used: its live environments).
func kindIn(used []store.ListOrgEnvironmentsRow, name string) apitypes.EnvironmentKind {
	if slices.ContainsFunc(used, func(e store.ListOrgEnvironmentsRow) bool {
		return !e.Preview && e.Name == name && e.Kind == string(apitypes.KindProduction)
	}) {
		return apitypes.KindProduction
	}
	return defaultKind(name)
}

// kindFor returns the kind of an environment about to be created: the one
// asked for, or by its name.
func (c *Core) kindFor(ctx context.Context, orgID int64, name string, asked apitypes.EnvironmentKind) (apitypes.EnvironmentKind, error) {
	if asked != "" {
		if !validKind(asked) {
			return "", invalid("environment %s: kind must be production or non_production", name)
		}
		return asked, nil
	}
	used, err := c.store.ListOrgEnvironments(ctx, orgID)
	return kindIn(used, name), err
}

func validKind(k apitypes.EnvironmentKind) bool {
	return k == apitypes.KindProduction || k == apitypes.KindNonProduction
}

func kindWords(k apitypes.EnvironmentKind) string {
	return strings.ReplaceAll(string(k), "_", "-")
}

// serverLoad is a server placement weighs. leaving: a drain empties it.
type serverLoad struct {
	server   store.Server
	online   bool
	leaving  bool
	used     int64
	projects int
}

// roomFor reports whether a fifth of the server's memory stays free with
// need more bytes in use. A server that hasn't said how much it has
// always does.
func (l serverLoad) roomFor(need int64) bool {
	return l.server.MemoryBytes == 0 || l.used+need <= usable(l.server)
}

func withRoom(loads []serverLoad, need int64) []serverLoad {
	return slices.DeleteFunc(slices.Clone(loads), func(l serverLoad) bool { return !l.roomFor(need) })
}

func usable(s store.Server) int64 { return s.MemoryBytes / 5 * 4 }

// share is the part of the server's memory in use; unknown is the most.
func (l serverLoad) share() float64 {
	if l.server.MemoryBytes == 0 {
		return math.Inf(1)
	}
	return float64(l.used) / float64(l.server.MemoryBytes)
}

// pickServer returns the best of loads that is online and stays.
func pickServer(loads []serverLoad) (serverLoad, bool) {
	var best *serverLoad
	for i := range loads {
		l := &loads[i]
		if l.online && !l.leaving && (best == nil || better(*l, *best)) {
			best = l
		}
	}
	if best == nil {
		return serverLoad{}, false
	}
	return *best, true
}

func better(a, b serverLoad) bool {
	if c := cmp.Compare(a.share(), b.share()); c != 0 {
		return c < 0
	}
	if a.server.MemoryBytes != b.server.MemoryBytes {
		return a.server.MemoryBytes > b.server.MemoryBytes
	}
	if a.projects != b.projects {
		return a.projects < b.projects
	}
	return a.server.ID < b.server.ID
}

// mayChooseServer refuses a server choice from anyone but an operator:
// with their platform role, or the person's role in their org login, since
// creating an environment needs the org and a platform credential never
// acts in one. The operators' two-factor rule applies either way.
func (c *Core) mayChooseServer(a Actor, server string) error {
	if server == "" || platformCan(c.gateOperator(a.withPlatform(a.userPlatform)).Platform, ServersManage) {
		return nil
	}
	return a.requirePlatform(ServersManage, "choosing an environment's server")
}

// serverLoads returns every server, not yet weighed (weekMemory.weigh).
func (c *Core) serverLoads(ctx context.Context, q *store.Queries) ([]serverLoad, error) {
	rows, err := q.ListServerLoads(ctx, int64(c.cfg.Defaults.MemoryMB))
	if err != nil {
		return nil, err
	}
	out := make([]serverLoad, len(rows))
	for i, r := range rows {
		out[i] = serverLoad{server: r.Server, online: c.online(r.Server.ID), projects: int(r.Projects)}
	}
	return out, nil
}

// weekMemory is what servers and services used in the past week, by id:
// the slow part of weighing servers, read before the transaction that
// places by it (placeTx).
type weekMemory struct {
	// servers has the most each server used, had the services on it now
	// been there all along, and the ones that left it not.
	servers map[int64]int64
	// services has the most each service used.
	services map[int64]int64
}

// weekReader reads the week for one caller at a time: it is every
// service's points, and several reads at once would take every connection
// and as many times the memory.
type weekReader struct {
	mu    sync.Mutex
	began time.Time
	last  *weekMemory
}

// read returns the week as it is at the call or later: callers that waited
// for the same read share it. Never call it in a write transaction, which
// every other writer waits for.
func (r *weekReader) read(ctx context.Context, st *store.Store) (*weekMemory, error) {
	asked := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.began.After(asked) {
		return r.last, nil
	}
	began := time.Now()
	err := st.ReadTx(ctx, func(q *store.Queries) error {
		week, err := readWeekMemory(ctx, q)
		if err == nil {
			r.began, r.last = began, week
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return r.last, nil
}

func readWeekMemory(ctx context.Context, q *store.Queries) (*weekMemory, error) {
	since := now().Unix() - statsKeep10m
	recent := now().Unix() - 2*statsTen
	hosts, err := q.ListServerMemory(ctx, store.ListServerMemoryParams{Since: since, Recent: recent})
	if err != nil {
		return nil, err
	}
	shown, err := q.ListServiceMemory(ctx, store.ListServiceMemoryParams{Since: since, Recent: recent})
	if err != nil {
		return nil, err
	}
	services, err := q.ListServiceLimits(ctx)
	if err != nil {
		return nil, err
	}

	on, need := make(map[int64]int64, len(services)), make(map[int64]int64, len(services))
	for _, s := range services {
		on[s.ID] = s.ServerID
	}
	type point struct{ res, at, server int64 }
	// What services used at each point, by the server they were on then
	// and the one they are on now.
	then, today := map[point]int64{}, map[point]int64{}
	// A point a service changed servers in is part one server, part the
	// other: no server is weighed by it.
	mixed := map[point]bool{}
	for _, m := range shown {
		if m.ServerID < 0 {
			mixed[point{res: m.Res, at: m.At}] = true
		}
		then[point{m.Res, m.At, m.ServerID}] += m.Memory
		if server, live := on[m.ServiceID]; live {
			today[point{m.Res, m.At, server}] += m.Memory
			need[m.ServiceID] = max(need[m.ServiceID], m.Memory)
		}
	}
	// rest is what a server uses besides services, for the points from
	// before it joined: the least it did, since a container that just
	// started has no reading of its own yet.
	rest, used := map[int64]int64{}, map[int64]int64{}
	for _, h := range hosts {
		p := point{h.Res, h.At, h.ServerID}
		if !mixed[point{res: p.res, at: p.at}] {
			other := h.Memory - then[p]
			if least, seen := rest[p.server]; !seen || other < least {
				rest[p.server] = max(other, 0)
			}
			used[p.server] = max(used[p.server], other+today[p])
		}
		delete(today, p)
	}
	for p, memory := range today {
		if mixed[point{res: p.res, at: p.at}] {
			continue
		}
		used[p.server] = max(used[p.server], rest[p.server]+memory)
	}

	return &weekMemory{servers: used, services: need}, nil
}

// weigh fills in the memory each of loads uses, and returns what each
// service needs: the most it used in the past week, or its limit until it
// is a week old. A server uses the most it did in that week, plus what
// its new services haven't shown yet: those are read from q, so services
// made since m was read count too.
func (m *weekMemory) weigh(ctx context.Context, q *store.Queries, loads []serverLoad, defaultMB int64) (map[int64]int64, error) {
	services, err := q.ListServiceLimits(ctx)
	if err != nil {
		return nil, err
	}
	week := now().Add(-statsKeep10m * time.Second)
	used, need := maps.Clone(m.servers), maps.Clone(m.services)
	for _, s := range services {
		if s.CreatedAt.After(week) {
			limit := cmpOr(s.MemoryMb, defaultMB) << 20
			used[s.ServerID] += max(limit-need[s.ID], 0)
			need[s.ID] = max(limit, need[s.ID])
		}
	}
	for i := range loads {
		loads[i].used = used[loads[i].server.ID]
	}
	return need, nil
}

// weighServers reads the week and weighs loads by it, outside any
// transaction.
func (c *Core) weighServers(ctx context.Context, loads []serverLoad) (map[int64]int64, error) {
	week, err := c.week.read(ctx, c.store)
	if err != nil {
		return nil, err
	}
	return week.weigh(ctx, c.store.Queries, loads, int64(c.cfg.Defaults.MemoryMB))
}

// weighedServers is serverLoads and weighServers in one.
func (c *Core) weighedServers(ctx context.Context) ([]serverLoad, map[int64]int64, error) {
	loads, err := c.serverLoads(ctx, c.store.Queries)
	if err != nil {
		return nil, nil, err
	}
	need, err := c.weighServers(ctx, loads)
	return loads, need, err
}

// errUnweighed is placeEnvironment's answer when several servers could
// take the environment and it has no week to choose by.
var errUnweighed = errors.New("servers not weighed")

// placeTx runs fn in a write transaction that creates environments
// (createEnv, with fn's week). When that has to choose between servers,
// the transaction is rolled back, the week is read while other writers go
// on, and fn runs once more with it: fn starts over what it collects.
func (c *Core) placeTx(ctx context.Context, fn func(q *store.Queries, week *weekMemory) error) error {
	err := c.store.Tx(ctx, func(q *store.Queries) error { return fn(q, nil) })
	if !errors.Is(err, errUnweighed) {
		return err
	}
	week, err := c.week.read(ctx, c.store)
	if err != nil {
		return err
	}
	return c.store.Tx(ctx, func(q *store.Queries) error { return fn(q, week) })
}

// chosenServer is the server an operator named for a new environment, if
// the org may use it and it is online. It doesn't have to be one the org
// runs the environment on.
func (c *Core) chosenServer(ctx context.Context, q *store.Queries, orgID int64, name string) (int64, error) {
	loads, err := c.serverLoads(ctx, q)
	if err != nil {
		return 0, err
	}
	i := slices.IndexFunc(loads, func(l serverLoad) bool { return l.server.Name == name })
	if i < 0 {
		return 0, notFound("server %q not found; `dock server list` lists them", name)
	}
	if err := mayUseServer(ctx, q, orgID, loads[i].server); err != nil {
		return 0, err
	}
	if !loads[i].online {
		return 0, errf(apitypes.CodeServerOffline, "server %s is offline; pick another or try again once it is back", name)
	}
	return loads[i].server.ID, nil
}

// newEnv is an environment to create. server is the one an operator chose
// (callers check who may); empty places it by the org's environments.
type newEnv struct {
	name    string
	kind    apitypes.EnvironmentKind
	server  string
	preview bool
}

// definedName is the name of the org environment that says where e runs.
func (e newEnv) definedName() string {
	if e.preview {
		return previewsName
	}
	return e.name
}

// placeEnvironment returns the server a new environment goes to, refusing
// a name the org hasn't defined: the one an operator chose, or the one its
// project keeps environments of that name on (while it is online and has
// room, unless pinned), or one of those the org runs it on. week is only
// needed to choose between several (errUnweighed without it).
func (c *Core) placeEnvironment(ctx context.Context, q *store.Queries, week *weekMemory, p store.Project, e newEnv) (int64, error) {
	defined, err := definedEnvironment(ctx, q, p.OrgID, e.definedName())
	if err != nil {
		return 0, err
	}
	if e.server != "" {
		return c.chosenServer(ctx, q, p.OrgID, e.server)
	}
	loads, err := c.orgServerLoads(ctx, q, p.OrgID)
	if err != nil {
		return 0, err
	}
	kept, err := q.GetProjectEnvironmentServer(ctx, store.GetProjectEnvironmentServerParams{ProjectID: p.ID, Name: defined.Name})
	if err != nil && !store.IsNotFound(err) {
		return 0, err
	}
	// One the org may no longer use doesn't count.
	keeps := err == nil && loadOf(loads, kept.ServerID) >= 0
	if keeps && kept.Pinned {
		return kept.ServerID, nil
	}
	on, err := runsOnServers(ctx, q, defined)
	if err != nil {
		return 0, err
	}
	choices := 0
	for _, l := range loads {
		if l.online && (on.allows(l.server.ID) || keeps && l.server.ID == kept.ServerID) {
			choices++
		}
	}
	if choices > 1 {
		if week == nil {
			return 0, errUnweighed
		}
		if _, err := week.weigh(ctx, q, loads, int64(c.cfg.Defaults.MemoryMB)); err != nil {
			return 0, err
		}
	}
	envs, err := q.ListEnvironments(ctx, p.ID)
	if err != nil {
		return 0, err
	}
	open := on.among(loads)
	if keeps && loads[loadOf(loads, kept.ServerID)].online {
		if !loads[loadOf(loads, kept.ServerID)].roomFor(0) {
			if l, ok := pickServer(withRoom(open, 0)); ok {
				return l.server.ID, nil
			}
		}
		return kept.ServerID, nil
	}
	l, ok := pickNew(envs, e.kind, open)
	if !ok {
		return 0, noServerError(on, open)
	}
	return l.server.ID, nil
}

// pickNew picks the server of open that a new environment goes to in a
// project that has envs: with room if one has it.
func pickNew(envs []store.Environment, kind apitypes.EnvironmentKind, open []serverLoad) (serverLoad, bool) {
	if l, ok := pickNear(envs, kind, withRoom(open, 0)); ok {
		return l, true
	}
	return pickServer(open)
}

// definedEnvironment returns the org's environment of that name, refusing
// one it doesn't have with the names it does.
func definedEnvironment(ctx context.Context, q *store.Queries, orgID int64, name string) (store.OrgEnvironment, error) {
	defined, err := q.ListDefinedEnvironments(ctx, orgID)
	if err != nil {
		return store.OrgEnvironment{}, err
	}
	names := make([]string, 0, len(defined))
	for _, e := range defined {
		if e.Name == name {
			return e, nil
		}
		if e.Name != previewsName {
			names = append(names, e.Name)
		}
	}
	return store.OrgEnvironment{}, invalid("this organization has no environment %q (it has %s); an admin of the organization can add it with `dock org environment set %s --any-server`, or --server <name> to choose where it runs",
		name, strings.Join(names, ", "), name)
}

func loadOf(loads []serverLoad, serverID int64) int {
	return slices.IndexFunc(loads, func(l serverLoad) bool { return l.server.ID == serverID })
}

// pickNear picks a server for an environment of a project that has envs:
// one where it runs environments of the same kind, or else any of its
// environments, or else any of loads; the best one if there are several.
func pickNear(envs []store.Environment, kind apitypes.EnvironmentKind, loads []serverLoad) (serverLoad, bool) {
	var runs, runsKind []serverLoad
	for _, l := range loads {
		if slices.ContainsFunc(envs, func(e store.Environment) bool { return e.ServerID == l.server.ID }) {
			runs = append(runs, l)
		}
		if slices.ContainsFunc(envs, func(e store.Environment) bool { return e.ServerID == l.server.ID && e.Kind == string(kind) }) {
			runsKind = append(runsKind, l)
		}
	}
	for _, among := range [][]serverLoad{runsKind, runs} {
		if l, ok := pickServer(among); ok {
			return l, true
		}
	}
	return pickServer(loads)
}

// runsOn is where an org's environment runs: any server it may use, or
// named ones; none when the org took it off its list (unlisted).
type runsOn struct {
	name          string
	any, unlisted bool
	servers       []int64
}

func (r runsOn) allows(serverID int64) bool { return r.any || slices.Contains(r.servers, serverID) }

// among returns those of loads the environment runs on.
func (r runsOn) among(loads []serverLoad) []serverLoad {
	return slices.DeleteFunc(slices.Clone(loads), func(l serverLoad) bool { return !r.allows(l.server.ID) })
}

// add is how an admin of the org lets the environment run on a server.
func (r runsOn) add(server string) string {
	if r.unlisted {
		return fmt.Sprintf("the organization took %s off its environments; an admin of it can put it back with `dock org environment set %s --server %s`", r.name, r.name, server)
	}
	return fmt.Sprintf("an admin of the organization can add one with `dock org environment set %s --server %s`, with a --server for each other one to keep", r.name, server)
}

func runsOnServers(ctx context.Context, q *store.Queries, defined store.OrgEnvironment) (runsOn, error) {
	out := runsOn{name: defined.Name, any: defined.AnyServer}
	if out.any {
		return out, nil
	}
	rows, err := q.ListOrgEnvironmentServers(ctx, defined.OrgID)
	for _, r := range rows {
		if r.Name == defined.Name {
			out.servers = append(out.servers, r.ServerID)
		}
	}
	return out, err
}

// environmentRunsOn says where the org lets a project's environment run.
func environmentRunsOn(ctx context.Context, q *store.Queries, orgID int64, name string, preview bool) (runsOn, error) {
	defined, err := q.GetOrgEnvironment(ctx, store.GetOrgEnvironmentParams{OrgID: orgID, Name: newEnv{name: name, preview: preview}.definedName()})
	if store.IsNotFound(err) {
		return runsOn{name: name, unlisted: true}, nil
	}
	if err != nil {
		return runsOn{}, err
	}
	return runsOnServers(ctx, q, defined)
}

// mayMoveTo refuses a server the environment's org may not use or doesn't
// run it on. For operators, as mayUseServer is.
func mayMoveTo(ctx context.Context, q *store.Queries, es envScope, serverID int64) error {
	to, err := q.GetServer(ctx, serverID)
	if err != nil {
		return err
	}
	if err := mayUseServer(ctx, q, es.project.OrgID, to); err != nil {
		return err
	}
	on, err := environmentRunsOn(ctx, q, es.project.OrgID, es.env.Name, es.env.Preview)
	if err != nil || on.allows(to.ID) {
		return err
	}
	return conflict("this organization doesn't run %s on server %s; %s", on.name, to.Name, on.add(to.Name))
}

// noServerError says why none of open, the servers on may use, takes a new
// environment.
func noServerError(on runsOn, open []serverLoad) error {
	switch {
	case len(open) == 0 && on.any:
		return conflict("this organization may use no server; a platform operator has to let it (`dock server update <name> --allow-org`)")
	case len(open) == 0:
		return conflict("environment %s has no server in this organization; %s", on.name, on.add("<name>"))
	}
	return errf(apitypes.CodeServerOffline, "no server of environment %s is online; try again later, or %s", on.name, on.add("<name>"))
}

// An org's environments (ADR 2026-12-23-environments-run-on-servers): the
// names its projects use, each with the servers new ones are created on.

// previewsName is the environment that stands for every preview of a pull
// request, whatever the preview itself is called.
const previewsName = "previews"

func fixedEnvironment(name string) bool { return name == "production" || name == previewsName }

// ListOrgEnvironments returns the org's environments: production first,
// previews last, the others by name. Read scope: every member sees the
// names, but only their own projects count, and the servers are only for
// the org's admins and platform operators.
func (c *Core) ListOrgEnvironments(ctx context.Context, a Actor) ([]apitypes.OrgEnvironment, error) {
	if err := a.require(apitypes.ScopeRead, "listing the organization's environments"); err != nil {
		return nil, err
	}
	rows, err := c.store.ListDefinedEnvironments(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	used, err := c.store.ListOrgEnvironments(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	projects := map[string]map[int64]bool{}
	for _, e := range used {
		name := newEnv{name: e.Name, preview: e.Preview}.definedName()
		if !a.canSee(a.OrgID, e.ProjectID, e.ID) {
			continue
		}
		if projects[name] == nil {
			projects[name] = map[int64]bool{}
		}
		projects[name][e.ProjectID] = true
	}
	out := make([]apitypes.OrgEnvironment, len(rows))
	for i, r := range rows {
		out[i] = apitypes.OrgEnvironment{Name: r.Name, Kind: kindIn(used, r.Name), AnyServer: r.AnyServer, Projects: len(projects[r.Name])}
	}
	loads, err := c.orgServerLoads(ctx, c.store.Queries, a.OrgID)
	if err != nil {
		return nil, err
	}
	if err := c.setGeneratesDomains(ctx, rows, out, loads); err != nil {
		return nil, err
	}
	sorted.StableBy(out, func(x, y apitypes.OrgEnvironment) int { return environmentOrder(x.Name) - environmentOrder(y.Name) })
	if a.mayListOrgServers() != nil {
		return out, nil
	}
	return out, c.addEnvironmentServers(ctx, a.OrgID, out, loads)
}

// setGeneratesDomains says of each of envs, the org's environments of
// rows, whether a new project's would get generated hostnames: by the
// server pickNew gives it, and unset while none takes it. It weighs loads
// only when the servers' answers differ.
func (c *Core) setGeneratesDomains(ctx context.Context, rows []store.OrgEnvironment, envs []apitypes.OrgEnvironment, loads []serverLoad) error {
	generates := func(l serverLoad) bool { return c.ingressOf(l.server).baseDomain != "" }
	if slices.ContainsFunc(loads, generates) && slices.ContainsFunc(loads, func(l serverLoad) bool { return !generates(l) }) {
		if _, err := c.weighServers(ctx, loads); err != nil {
			return err
		}
	}
	for i, r := range rows {
		on, err := runsOnServers(ctx, c.store.Queries, r)
		if err != nil {
			return err
		}
		if l, ok := pickNew(nil, envs[i].Kind, on.among(loads)); ok {
			envs[i].GeneratesDomains = new(generates(l))
		}
	}
	return nil
}

func (a Actor) mayListOrgServers() error {
	if a.seesServers() {
		return nil
	}
	return a.requireUnlimited(apitypes.ScopeAdmin, "seeing the organization's servers")
}

// ListOrgServers returns the servers the org's environments may run on.
// The org's unlimited admins and platform operators.
func (c *Core) ListOrgServers(ctx context.Context, a Actor) ([]apitypes.OrgServer, error) {
	if err := a.mayListOrgServers(); err != nil {
		return nil, err
	}
	loads, err := c.orgServerLoads(ctx, c.store.Queries, a.OrgID)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.OrgServer, 0, len(loads))
	for _, l := range loads {
		if l.server.RevokedAt == nil {
			out = append(out, apitypes.OrgServer{Name: l.server.Name, Online: l.online})
		}
	}
	return out, nil
}

func environmentOrder(name string) int {
	switch name {
	case "production":
		return 0
	case previewsName:
		return 2
	}
	return 1
}

func (c *Core) addEnvironmentServers(ctx context.Context, orgID int64, envs []apitypes.OrgEnvironment, loads []serverLoad) error {
	named, err := c.store.ListOrgEnvironmentServers(ctx, orgID)
	if err != nil {
		return err
	}
	for i := range envs {
		e := &envs[i]
		e.Servers = []apitypes.OrgServer{}
		for _, l := range loads {
			if l.server.RevokedAt != nil {
				continue
			}
			listed := slices.Contains(named, store.OrgEnvironmentServer{OrgID: orgID, Name: e.Name, ServerID: l.server.ID})
			if listed || e.AnyServer {
				e.Servers = append(e.Servers, apitypes.OrgServer{Name: l.server.Name, Online: l.online})
			}
		}
	}
	return nil
}

// SetOrgEnvironment defines an environment for the org, or changes which
// servers it runs on: the named ones, or any server the org may use. New
// ones are created there, and moves and drains go only there. Existing
// environments stay where they are. Unlimited admins.
func (c *Core) SetOrgEnvironment(ctx context.Context, a Actor, name string, req apitypes.SetOrgEnvironmentRequest) (apitypes.OrgEnvironment, error) {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "changing the organization's environments"); err != nil {
		return apitypes.OrgEnvironment{}, err
	}
	if err := c.store.Tx(ctx, func(q *store.Queries) error {
		return c.defineEnvironment(ctx, q, a.OrgID, name, req)
	}); err != nil {
		return apitypes.OrgEnvironment{}, err
	}
	c.audit(ctx, a, "org.environment_set", nil, nil, name, fmt.Sprintf("new %s environments go to %s", name, whereWords(req)))
	envs, err := c.ListOrgEnvironments(ctx, a)
	if err != nil {
		return apitypes.OrgEnvironment{}, err
	}
	i := slices.IndexFunc(envs, func(e apitypes.OrgEnvironment) bool { return e.Name == name })
	if i < 0 {
		return apitypes.OrgEnvironment{}, notFound("environment %q was removed meanwhile", name)
	}
	return envs[i], nil
}

// defineEnvironment is SetOrgEnvironment in q, for an org that may still
// be being created.
func (c *Core) defineEnvironment(ctx context.Context, q *store.Queries, orgID int64, name string, req apitypes.SetOrgEnvironmentRequest) error {
	if err := validName("environment", name); err != nil {
		return err
	}
	if req.AnyServer == (len(req.Servers) > 0) {
		return invalid("name the servers environment %s runs on, or let it run on any server", name)
	}
	loads, err := c.orgServerLoads(ctx, q, orgID)
	if err != nil {
		return err
	}
	if err := q.UpsertOrgEnvironment(ctx, store.UpsertOrgEnvironmentParams{OrgID: orgID, Name: name, AnyServer: req.AnyServer}); err != nil {
		return err
	}
	if err := q.ClearOrgEnvironmentServers(ctx, store.ClearOrgEnvironmentServersParams{OrgID: orgID, Name: name}); err != nil {
		return err
	}
	for _, server := range uniqueNames(req.Servers) {
		i := slices.IndexFunc(loads, func(l serverLoad) bool { return l.server.Name == server && l.server.RevokedAt == nil })
		if i < 0 {
			return notFound("this organization has no server %q to use; `dock org environment list` shows the ones it has", server)
		}
		if err := q.AddOrgEnvironmentServer(ctx, store.AddOrgEnvironmentServerParams{OrgID: orgID, Name: name, ServerID: loads[i].server.ID}); err != nil {
			return err
		}
	}
	return nil
}

func whereWords(req apitypes.SetOrgEnvironmentRequest) string {
	if req.AnyServer {
		return "any server"
	}
	return count(len(uniqueNames(req.Servers)), "chosen server")
}

func uniqueNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if n = strings.TrimSpace(n); !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// RemoveOrgEnvironment takes an environment off the org's list. Projects
// that have it keep it. Production and previews always stay. Unlimited
// admins.
func (c *Core) RemoveOrgEnvironment(ctx context.Context, a Actor, name string) error {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "changing the organization's environments"); err != nil {
		return err
	}
	if fixedEnvironment(name) {
		return invalid("every organization has %s; change its servers instead (`dock org environment set %s`)", name, name)
	}
	n, err := c.store.DeleteOrgEnvironment(ctx, store.DeleteOrgEnvironmentParams{OrgID: a.OrgID, Name: name})
	if err != nil {
		return err
	}
	if n == 0 {
		return notFound("this organization has no environment %q; `dock org environment list` shows the ones it has", name)
	}
	c.audit(ctx, a, "org.environment_remove", nil, nil, name, "removed environment "+name+" from the organization's list")
	return nil
}

func (c *Core) orgServerLoads(ctx context.Context, q *store.Queries, orgID int64) ([]serverLoad, error) {
	loads, err := c.serverLoads(ctx, q)
	if err != nil {
		return nil, err
	}
	return openToOrg(ctx, q, orgID, loads)
}

// openToOrg returns the loads of the servers the org may use.
func openToOrg(ctx context.Context, q *store.Queries, orgID int64, loads []serverLoad) ([]serverLoad, error) {
	closed, err := q.ListServersClosedToOrg(ctx, orgID)
	if err != nil || len(closed) == 0 {
		return loads, err
	}
	out := make([]serverLoad, 0, len(loads))
	for _, l := range loads {
		if !slices.Contains(closed, l.server.ID) {
			out = append(out, l)
		}
	}
	return out, nil
}

// mayUseServer refuses a server the org may not use. For operators: the
// error names the server.
func mayUseServer(ctx context.Context, q *store.Queries, orgID int64, srv store.Server) error {
	closed, err := q.ListServersClosedToOrg(ctx, orgID)
	if err != nil || !slices.Contains(closed, srv.ID) {
		return err
	}
	o, err := q.GetOrg(ctx, orgID)
	if err != nil {
		return err
	}
	return conflict("organization %s may not use server %s; let it with `dock server update %s --allow-org %s`", o.Slug, srv.Name, srv.Name, o.Slug)
}

// setServerOrgs says which orgs may use the server: every one, or those
// with these slugs. An org that no longer may loses the server from its
// environments, and its projects aren't kept on it; what it runs there stays.
func setServerOrgs(ctx context.Context, q *store.Queries, serverID int64, all bool, slugs []string) error {
	if err := q.SetServerAllOrgs(ctx, store.SetServerAllOrgsParams{AllOrgs: all, ID: serverID}); err != nil {
		return err
	}
	if err := q.ClearServerOrgs(ctx, serverID); err != nil {
		return err
	}
	if all {
		return nil
	}
	for _, slug := range slugs {
		o, err := q.GetOrgBySlug(ctx, slug)
		if store.IsNotFound(err) {
			return notFound("organization %q not found", slug)
		}
		if err != nil {
			return err
		}
		if err := q.AddServerOrg(ctx, store.AddServerOrgParams{ServerID: serverID, OrgID: o.ID}); err != nil {
			return err
		}
	}
	if err := q.DropClosedServerProjects(ctx, serverID); err != nil {
		return err
	}
	return q.DropClosedServerEnvironments(ctx, serverID)
}

// closeServer stops every org from putting anything new on the server. What
// their environments' lists say of it holds again once it is opened.
func closeServer(ctx context.Context, q *store.Queries, serverID int64) error {
	if err := q.SetServerAllOrgs(ctx, store.SetServerAllOrgsParams{ID: serverID}); err != nil {
		return err
	}
	return q.ClearServerOrgs(ctx, serverID)
}

// ListPlacements returns the environments a project keeps on a server
// whatever its org's list says, but for servers closed to the org. Operators only, as servers are
// (seesServers).
func (c *Core) ListPlacements(ctx context.Context, a Actor, project string) ([]apitypes.Placement, error) {
	if err := a.requirePlatform(PlatformView, "reading placements"); err != nil {
		return nil, err
	}
	p, err := c.loadProject(ctx, a.OrgID, project)
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListProjectEnvironmentServers(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.Placement, len(rows))
	for i, r := range rows {
		out[i] = apitypes.Placement{Environment: r.Name, Server: r.Server}
	}
	return out, nil
}

// UnpinPlacement stops keeping a project's new environments of this name on
// a server: they go where the org's list says. What runs there stays.
// Operators only.
func (c *Core) UnpinPlacement(ctx context.Context, a Actor, project, environment string) error {
	if err := a.requirePlatform(ServersManage, "unpinning a project from a server"); err != nil {
		return err
	}
	p, err := c.loadProject(ctx, a.OrgID, project)
	if err != nil {
		return err
	}
	n, err := c.store.DeleteProjectEnvironmentServer(ctx, store.DeleteProjectEnvironmentServerParams{ProjectID: p.ID, Name: environment})
	if err != nil {
		return err
	}
	if n == 0 {
		return notFound("%s of project %s isn't pinned to a server", environment, p.Name)
	}
	c.audit(ctx, a, "project.unpin", &p, nil, p.Name, fmt.Sprintf("unpinned %s from its server", environment))
	return nil
}

func (c *Core) loadServer(ctx context.Context, name string) (store.Server, error) {
	s, err := c.store.GetServerByName(ctx, name)
	if store.IsNotFound(err) {
		return s, notFound("server %q not found", name)
	}
	return s, err
}

func (c *Core) online(serverID int64) bool { return c.connected(serverID) != nil }

func (c *Core) connected(serverID int64) node.Runtime {
	if serverID == c.localID {
		return c.rt
	}
	if c.nodes != nil && !c.isRevoked(serverID) {
		if rt, ok := c.nodes.Runtime(serverID); ok {
			return rt
		}
	}
	return nil
}

func fanOut(ctx context.Context, n int, timeout time.Duration, fn func(ctx context.Context, i int)) {
	run := func(i int) {
		defer recovered(slog.Default(), "a call to one server of several")
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		fn(ctx, i)
	}
	if n == 1 {
		run(0)
		return
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { run(i) })
	}
	wg.Wait()
}

func (c *Core) runtimeFor(serverID int64) (node.Runtime, error) {
	if rt := c.connected(serverID); rt != nil {
		return rt, nil
	}
	s, err := c.store.GetServer(context.Background(), serverID)
	switch {
	case err == nil && s.RevokedAt != nil:
		return nil, errf(apitypes.CodeServerOffline, "the server is revoked; a platform operator has to join it again")
	case c.nodes != nil && c.nodes.State(serverID).Status == remote.StatusIncompatible:
		return nil, errf(apitypes.CodeServerOffline, "the server runs a dock this control plane can't drive; a platform operator has to update it")
	}
	return nil, errf(apitypes.CodeServerOffline, "the server is offline; try again once it is back")
}

func (c *Core) runtime(serverID int64) node.Runtime {
	rt, err := c.runtimeFor(serverID)
	if err != nil {
		return offlineRuntime{err}
	}
	return rt
}

type offlineRuntime struct{ err error }

var _ node.Runtime = offlineRuntime{}

func (o offlineRuntime) Pull(context.Context, string, io.Writer, ...node.PullOptions) (string, error) {
	return "", o.err
}
func (o offlineRuntime) HasImage(context.Context, string) (bool, error) { return false, o.err }
func (o offlineRuntime) RemoveImage(context.Context, string) error      { return o.err }
func (o offlineRuntime) PruneImages(context.Context, node.PruneImagesRequest) (node.PruneResult, error) {
	return node.PruneResult{}, o.err
}

func (o offlineRuntime) DiskUsage(context.Context, node.PruneImagesRequest) (node.DiskUsage, error) {
	return node.DiskUsage{}, o.err
}
func (o offlineRuntime) PruneBuildCache(context.Context, int64) (node.PruneResult, error) {
	return node.PruneResult{}, o.err
}
func (o offlineRuntime) WarmBuilder(context.Context) error { return o.err }
func (o offlineRuntime) ConfigureBuilder(context.Context, node.BuilderSettings) error {
	return o.err
}
func (o offlineRuntime) BuilderStatus(context.Context) (node.BuilderStatus, error) {
	return node.BuilderStatus{}, o.err
}
func (o offlineRuntime) EnsureNetwork(context.Context, string, node.Labels) error { return o.err }
func (o offlineRuntime) Resume(context.Context, string) error                     { return o.err }
func (o offlineRuntime) OpenRequests(context.Context, []string) (int, error)      { return 0, o.err }
func (o offlineRuntime) RemoveNetwork(context.Context, string, node.Labels) error { return o.err }
func (o offlineRuntime) JoinNetworks(context.Context, string, []node.NetworkJoin) error {
	return o.err
}
func (o offlineRuntime) EnsureVolume(context.Context, string, node.Labels) error { return o.err }
func (o offlineRuntime) RemoveVolume(context.Context, string, node.Labels) error { return o.err }
func (o offlineRuntime) Start(context.Context, node.ContainerSpec) (node.Container, error) {
	return node.Container{}, o.err
}
func (o offlineRuntime) Stop(context.Context, string, time.Duration) error        { return o.err }
func (o offlineRuntime) Restart(context.Context, string, time.Duration) error     { return o.err }
func (o offlineRuntime) Remove(context.Context, string, node.RemoveOptions) error { return o.err }
func (o offlineRuntime) Inspect(context.Context, string) (node.Container, error) {
	return node.Container{}, o.err
}
func (o offlineRuntime) List(context.Context) ([]node.Container, error) { return nil, o.err }
func (o offlineRuntime) AllContainers(context.Context) ([]node.HostContainer, error) {
	return nil, o.err
}
func (o offlineRuntime) ControlContainer(context.Context, node.ContainerControl) error { return o.err }
func (o offlineRuntime) ForeignLogs(context.Context, string, node.LogOptions) (<-chan node.LogLine, error) {
	return nil, o.err
}
func (o offlineRuntime) ReleaseContainers(context.Context, node.Labels) ([]string, error) {
	return nil, o.err
}
func (o offlineRuntime) ServiceContainers(context.Context, node.Labels) ([]node.Container, error) {
	return nil, o.err
}
func (o offlineRuntime) HealthCheck(context.Context, node.Container, node.HealthCheck) error {
	return o.err
}
func (o offlineRuntime) Logs(context.Context, string, node.LogOptions) (<-chan node.LogLine, error) {
	return nil, o.err
}
func (o offlineRuntime) Events(context.Context) (<-chan node.ContainerEvent, error) {
	return nil, o.err
}
func (o offlineRuntime) Dial(context.Context, node.DialRequest) (net.Conn, error) { return nil, o.err }
func (o offlineRuntime) Exec(context.Context, node.ExecRequest) (int, error)      { return 0, o.err }
func (o offlineRuntime) HostShell(context.Context, node.HostShellRequest) (int, error) {
	return 0, o.err
}
func (o offlineRuntime) RunJob(context.Context, node.JobSpec) (node.JobResult, error) {
	return node.JobResult{}, o.err
}
func (o offlineRuntime) EnsureSidecar(context.Context, node.SidecarSpec) error { return o.err }
func (o offlineRuntime) RemoveSidecar(context.Context, string, node.Labels) error {
	return o.err
}
func (o offlineRuntime) Build(context.Context, node.BuildRequest) (node.Built, error) {
	return node.Built{}, o.err
}
func (o offlineRuntime) ApplyRoutes(context.Context, []node.Route, []node.Certificate) error {
	return o.err
}
func (o offlineRuntime) CheckDomain(context.Context, string, string) (node.DomainCheck, error) {
	return node.DomainCheck{}, o.err
}
func (o offlineRuntime) Forward(context.Context, int) (net.Listener, error) { return nil, o.err }
func (o offlineRuntime) HostStats(context.Context) (node.HostStats, error) {
	return node.HostStats{}, o.err
}
func (o offlineRuntime) ContainerStats(context.Context, []string) ([]node.ContainerStats, error) {
	return nil, o.err
}
func (o offlineRuntime) DrainTraffic(context.Context) ([]node.HostTraffic, error) { return nil, o.err }

func (o offlineRuntime) DrainOutgoing(context.Context) ([]node.ReleaseOutgoing, error) {
	return nil, o.err
}
func (o offlineRuntime) EnsureTunnel(context.Context, *node.TunnelSpec) error     { return o.err }
func (o offlineRuntime) SetAnalytics(context.Context, node.AnalyticsConfig) error { return o.err }
func (o offlineRuntime) TailSpool(context.Context, node.Spool, uint64) (<-chan node.SpoolBatch, error) {
	return nil, o.err
}
func (o offlineRuntime) AckSpool(context.Context, node.Spool, uint64, int) error { return o.err }
func (o offlineRuntime) EnsureAnalyticsStore(context.Context, node.AnalyticsStoreSpec) error {
	return o.err
}
func (o offlineRuntime) RemoveAnalyticsStore(context.Context, node.StoreKind) error { return o.err }
func (o offlineRuntime) StopAnalyticsStore(context.Context, node.StoreKind) error   { return o.err }
func (o offlineRuntime) DialAnalyticsStore(context.Context, node.StoreKind) (net.Conn, error) {
	return nil, o.err
}
func (o offlineRuntime) ArchiveLogs(context.Context, string, node.LogLimits) (node.LogArchive, error) {
	return node.LogArchive{}, o.err
}
func (o offlineRuntime) ArchivedLogs(context.Context, node.LogArchiveQuery) (<-chan node.LogLine, error) {
	return nil, o.err
}
func (o offlineRuntime) PruneLogs(context.Context, node.LogPrune) (node.PruneResult, error) {
	return node.PruneResult{}, o.err
}
func (o offlineRuntime) CheckHost(context.Context) ([]node.HostCheck, error) { return nil, o.err }
func (o offlineRuntime) Probe(context.Context, node.ProbeRequest) (node.ProbeResult, error) {
	return node.ProbeResult{}, o.err
}
func (o offlineRuntime) SBOM(context.Context, node.SBOMRequest, io.Writer) (node.SBOMResult, error) {
	return node.SBOMResult{}, o.err
}
func (o offlineRuntime) Match(context.Context, node.MatchRequest, io.Reader, func(node.Finding) error) (node.MatchResult, error) {
	return node.MatchResult{}, o.err
}
func (o offlineRuntime) ScanDatabase(context.Context, node.ScanDatabaseRequest) (node.ScanDatabase, error) {
	return node.ScanDatabase{}, o.err
}
func (o offlineRuntime) ImageDigest(context.Context, string) (string, error) { return "", o.err }
func (o offlineRuntime) RemoteDigest(context.Context, string, node.PullOptions) (string, error) {
	return "", o.err
}
func (o offlineRuntime) PruneScanDatabase(context.Context, node.ScanDatabasePrune) (node.PruneResult, error) {
	return node.PruneResult{}, o.err
}
func (o offlineRuntime) ImportScanDatabase(context.Context, node.ScanDatabaseRequest, io.Reader, int64) (node.ScanDatabase, error) {
	return node.ScanDatabase{}, o.err
}

const moveSizeScript = `set -eu
echo "dock-move: kib $(du -sk /volumes | cut -f1)"
`

var moveKiB = regexp.MustCompile(`dock-move: kib (\d+)`)

func (c *Core) preflightMove(ctx context.Context, es envScope, from, to store.Server) ([]movingService, node.Runtime, node.Runtime, error) {
	if to.ID == from.ID {
		return nil, nil, nil, invalid("%s is on server %s already", es, to.Name)
	}
	if err := mayMoveTo(ctx, c.store.Queries, es, to.ID); err != nil {
		return nil, nil, nil, err
	}
	src, dst := c.connected(from.ID), c.connected(to.ID)
	for _, s := range []struct {
		srv store.Server
		rt  node.Runtime
	}{{from, src}, {to, dst}} {
		if s.rt == nil {
			return nil, nil, nil, errf(apitypes.CodeServerOffline, "server %s is offline; a move needs both servers online from start to end", s.srv.Name)
		}
		if !s.srv.Local && c.nodes.State(s.srv.ID).Hello.Protocol < remote.MoveSyncProtocol {
			return nil, nil, nil, invalid("server %s runs a dock too old to move environments without downtime; update the platform first (`dock update apply`)", s.srv.Name)
		}
	}
	if m, err := c.store.GetOpenEnvironmentMove(ctx, es.env.ID); err == nil && m.ToEnvironmentID != nil {
		return nil, nil, nil, busy("services move out of %s or into it; move it once that ends", es)
	} else if err == nil {
		return nil, nil, nil, busy("%s is moving already; follow it with `dock env move %s --status`", es, es.env.Name)
	} else if !store.IsNotFound(err) {
		return nil, nil, nil, err
	}
	if err := pathsHold(ctx, c.store.Queries, es); err != nil {
		return nil, nil, nil, err
	}
	if err := c.pathsSupported(to.ID); err != nil {
		rows, _, lerr := c.pathsOf(ctx, svcScope{envScope: es})
		if lerr != nil {
			return nil, nil, nil, lerr
		}
		if slices.ContainsFunc(rows, func(r store.ListProjectDomainPathsRow) bool { return r.EnvironmentID == es.env.ID }) {
			return nil, nil, nil, invalid("server %s runs a dock too old for the paths of %s's domains; update the platform first (`dock update apply`)", to.Name, es)
		}
	}
	svcs, err := c.moveServices(ctx, es)
	return svcs, src, dst, err
}

func (c *Core) moveServices(ctx context.Context, es envScope) ([]movingService, error) {
	svcs, err := c.store.ListServices(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	vols, err := c.store.ListEnvironmentVolumes(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	var out []movingService
	for _, s := range svcs {
		if s.ArchivedAt != nil {
			continue
		}
		ss := svcScope{es, s}
		if r, err := c.store.GetInFlightRelease(ctx, s.ID); err == nil {
			return nil, deployInProgress(ss, r)
		}
		if c.claims.Busy(s.ID) {
			return nil, busy("a backup, snapshot or restore of %s is running, or the backups are moving; move the environment once that finishes", ss)
		}
		m := movingService{ss: ss}
		if rel, err := c.store.GetActiveRelease(ctx, s.ID); err == nil {
			m.rel = &rel
		} else if !store.IsNotFound(err) {
			return nil, err
		}
		for _, v := range vols {
			if v.ServiceID == s.ID && !v.Pending {
				m.vols = append(m.vols, v)
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func (c *Core) checkMove(ctx context.Context, envs []envScope, from, to store.Server, src, dst node.Runtime, svcs []movingService, overMemory bool) (int64, error) {
	services := make([]int64, 0, len(svcs))
	var vols []node.Mount
	for _, s := range svcs {
		services = append(services, s.ss.svc.ID)
		for _, v := range s.vols {
			vols = append(vols, node.Mount{Volume: v.DockerName, Path: "/volumes/" + v.DockerName, ReadOnly: true})
		}
		if s.rel == nil {
			continue
		}
		if ok, err := c.imageReaches(ctx, s.rel, dst); err != nil {
			return 0, c.nodeErr(to.ID, err)
		} else if !ok {
			return 0, invalid("%s's image %s was built on a server without the platform registry, so server %s can't get it; deploy %s with the registry set up, then move", s.ss, s.rel.ImageRef, to.Name, s.ss.svc.Name)
		}
	}
	if !overMemory {
		if err := c.checkMoveMemory(ctx, envs, to, services); err != nil {
			return 0, err
		}
	}
	for _, es := range envs {
		n, err := c.store.CountEnvironmentCloudflareRecords(ctx, es.env.ID)
		if err != nil {
			return 0, err
		}
		if n == 0 {
			continue
		}
		t, err := c.store.GetCloudflareTunnelByServer(ctx, &to.ID)
		if store.IsNotFound(err) || (err == nil && (t.Status != "ok" || t.TunnelID == "")) {
			return 0, invalid("%s has domains Dock routes through Cloudflare, and server %s has no tunnel Dock runs; create one with `dock server tunnel create %s` first", es, to.Name, to.Name)
		}
		if err != nil {
			return 0, err
		}
	}
	if len(vols) == 0 {
		return 0, nil
	}
	out, err := c.runToolJob(ctx, from.ID, src, node.JobSpec{
		Name:   fmt.Sprintf("dock_p%d_e%d_move_size_%d", envs[0].project.ID, envs[0].env.ID, now().UnixNano()),
		Labels: node.Labels{ControlPlane: c.install}, Script: moveSizeScript, Mounts: vols,
	})
	if err != nil {
		return 0, fmt.Errorf("measure the volumes on %s: %w", from.Name, err)
	}
	m := moveKiB.FindStringSubmatch(out)
	if m == nil {
		return 0, fmt.Errorf("measure the volumes on %s: no size%s", from.Name, jobrun.WithOutput(out))
	}
	need, _ := strconv.ParseInt(m[1], 10, 64)
	need <<= 10
	host, err := dst.HostStats(ctx)
	if err != nil {
		return 0, fmt.Errorf("read server %s's disk: %w", to.Name, c.nodeErr(to.ID, err))
	}
	if len(host.Disks) > 0 {
		d := host.Disks[0]
		if free := int64(d.Total) - int64(d.Used); need > free-int64(d.Total)/10 {
			return need, conflict("server %s has %s of disk free and %s's volumes take %s, of which a tenth of the disk stays free; free disk there first", to.Name, humanBytes(max(free, 0)), envNames(envs), humanBytes(need))
		}
	}
	return need, nil
}

func cmpOr(v, def int64) int64 {
	if v > 0 {
		return v
	}
	return def
}

func (c *Core) imageReaches(ctx context.Context, rel *store.Release, rt node.Runtime) (bool, error) {
	if rel.ImageDigest != "" && c.reg != nil || !strings.HasPrefix(rel.ImageRef, images.TagPrefix) {
		return true, nil
	}
	return rt.HasImage(ctx, rel.ImageRef)
}

// canShareOn refuses moving envs together to a server whose dock can't put
// their database in their networks.
func (c *Core) canShareOn(envs []envScope, to store.Server) error {
	if len(envs) > 1 && !to.Local && c.nodes.State(to.ID).Hello.Protocol < remote.JoinNetworksProtocol {
		return invalid("server %s runs a dock too old for shared databases; update the platform first (`dock update apply`)", to.Name)
	}
	return nil
}

// checkTogether is what a drain checks of environments as a group, besides
// the memory they need.
func (c *Core) checkTogether(ctx context.Context, envs []envScope, from, to store.Server) error {
	if len(envs) == 1 {
		return nil
	}
	if err := c.canShareOn(envs, to); err != nil {
		return err
	}
	_, err := c.checkDrainItems(ctx, envs, from, to)
	return err
}

// checkMoveMemory refuses a move of envs to a server that wouldn't keep a
// fifth of its memory free with the services in it.
// MoveEnvironmentRequest.OverMemory skips it.
func (c *Core) checkMoveMemory(ctx context.Context, envs []envScope, to store.Server, services []int64) error {
	loads, needs, err := c.weighedServers(ctx)
	if err != nil {
		return err
	}
	var need int64
	for _, id := range services {
		need += needs[id]
	}
	return takeIn(loads, to, envs, need)
}

// takeIn counts envs, which need need, as moved to a server of loads, or
// refuses them when less than a fifth of its memory would stay free.
func takeIn(loads []serverLoad, to store.Server, envs []envScope, need int64) error {
	i := loadOf(loads, to.ID)
	if i < 0 {
		return conflict("server %s was added or removed just now; try again", to.Name)
	}
	l := &loads[i]
	if !l.roomFor(need) {
		es, together := envs[len(envs)-1], ""
		if len(envs) > 1 {
			together = " --together"
		}
		return conflict("server %s uses %s of its %s, and %s more for %s leaves less than a fifth of its memory free; pick another server, or move anyway with `dock env move %s -p %s --to %s --over-memory%s`",
			to.Name, humanBytes(l.used), humanBytes(l.server.MemoryBytes), humanBytes(need), envNames(envs), es.env.Name, es.project.Name, to.Name, together)
	}
	l.used += need
	return nil
}
