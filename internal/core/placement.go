package core

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Placement: an org says which servers each of its environments runs on
// (ADR 2026-12-23-environments-run-on-servers). One that runs on any
// server goes by kind (ADR 0015): servers accept kinds, and a project
// keeps its environments of one kind on the server the first one picked.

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

func acceptsKind(s store.Server, k apitypes.EnvironmentKind) bool {
	if k == apitypes.KindProduction {
		return s.AcceptsProduction
	}
	return s.AcceptsNonProduction
}

type serverLoad struct {
	server   store.Server
	online   bool
	reserved int64
	projects int
}

func (l serverLoad) free() int64 { return l.server.MemoryBytes - l.reserved }

func (l serverLoad) takes(kind apitypes.EnvironmentKind) bool {
	return l.online && !l.server.DisabledForPlacement && acceptsKind(l.server, kind)
}

func pickServer(kind apitypes.EnvironmentKind, loads []serverLoad) (serverLoad, error) {
	var best *serverLoad
	for i := range loads {
		l := &loads[i]
		if !l.takes(kind) {
			continue
		}
		if best == nil || better(*l, *best) {
			best = l
		}
	}
	if best != nil {
		return *best, nil
	}
	return serverLoad{}, noServerError(kind, loads)
}

func better(a, b serverLoad) bool {
	if c := cmp.Compare(a.free(), b.free()); c != 0 {
		return c > 0
	}
	if a.projects != b.projects {
		return a.projects < b.projects
	}
	return a.server.ID < b.server.ID
}

func noServerError(kind apitypes.EnvironmentKind, loads []serverLoad) error {
	disabled, offline := 0, 0
	for _, l := range loads {
		if !acceptsKind(l.server, kind) {
			continue
		}
		switch {
		case l.server.DisabledForPlacement:
			disabled++
		case !l.online:
			offline++
		}
	}
	if disabled+offline == 0 {
		return conflict("no server accepts %s environments from this organization; a platform operator has to allow them on one", kindWords(kind))
	}
	var why []string
	if offline > 0 {
		why = append(why, count(offline, "server")+" offline")
	}
	if disabled > 0 {
		why = append(why, count(disabled, "server")+" disabled for placement")
	}
	msg := fmt.Sprintf("no server can take a %s environment now (%s); try again later, or ask a platform operator", kindWords(kind), strings.Join(why, ", "))
	if offline > 0 {
		return errf(apitypes.CodeServerOffline, "%s", msg)
	}
	return conflict("%s", msg)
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

func (c *Core) serverLoads(ctx context.Context, q *store.Queries) ([]serverLoad, error) {
	rows, err := q.ListServerLoads(ctx, int64(c.cfg.Defaults.MemoryMB))
	if err != nil {
		return nil, err
	}
	out := make([]serverLoad, len(rows))
	for i, r := range rows {
		out[i] = serverLoad{server: r.Server, online: c.online(r.Server.ID), reserved: r.ReservedMb << 20, projects: int(r.PlacedProjects)}
	}
	return out, nil
}

// chosenServer is the server an operator named for a new environment,
// if it could take it: placement's own rules (the org may use it, it
// accepts the kind, is online and not disabled for placement), except that the project's
// placement for the kind (placed), where automatic placement would put
// it, is always fine.
func (c *Core) chosenServer(ctx context.Context, q *store.Queries, orgID int64, e newEnv, placed int64) (int64, error) {
	loads, err := c.serverLoads(ctx, q)
	if err != nil {
		return 0, err
	}
	kind, name := e.kind, e.server
	i := slices.IndexFunc(loads, func(l serverLoad) bool { return l.server.Name == name })
	if i < 0 {
		return 0, notFound("server %q not found; `dock server list` lists them", name)
	}
	l := loads[i]
	if err := mayUseServer(ctx, q, orgID, l.server); err != nil {
		return 0, err
	}
	switch {
	case l.server.ID == placed:
		return l.server.ID, nil
	case !acceptsKind(l.server, kind):
		return 0, invalid("server %s doesn't accept %s environments; allow them with `dock server update %s --%s`", name, kindWords(kind), name, kindWords(kind))
	case l.server.DisabledForPlacement:
		return 0, conflict("server %s is disabled for placement; pick another or enable it with `dock server update %s`", name, name)
	case !l.online:
		return 0, errf(apitypes.CodeServerOffline, "server %s is offline; pick another or try again once it is back", name)
	}
	return l.server.ID, nil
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
// project is pinned to for the kind, or one of those the org's environment
// names. On any server it follows the project's placement for the kind,
// and without one goes to the best eligible server. The first server of a
// kind becomes its placement.
func (c *Core) placeEnvironment(ctx context.Context, q *store.Queries, p store.Project, e newEnv) (int64, error) {
	defined, err := definedEnvironment(ctx, q, p.OrgID, e.definedName())
	if err != nil {
		return 0, err
	}
	placements, err := q.ListPlacements(ctx, p.ID)
	if err != nil {
		return 0, err
	}
	loads, err := c.orgServerLoads(ctx, q, p.OrgID)
	if err != nil {
		return 0, err
	}
	// A placement on a server the org may no longer use doesn't count.
	placements = slices.DeleteFunc(placements, func(pl store.ProjectPlacement) bool { return loadOf(loads, pl.ServerID) < 0 })
	var own store.ProjectPlacement
	if i := slices.IndexFunc(placements, func(pl store.ProjectPlacement) bool { return pl.Kind == string(e.kind) }); i >= 0 {
		own = placements[i]
	}

	var to int64
	switch {
	case e.server != "":
		to, err = c.chosenServer(ctx, q, p.OrgID, e, own.ServerID)
		if err != nil {
			return 0, err
		}
	case own.Pinned:
		return own.ServerID, nil
	case !defined.AnyServer:
		if to, err = pickNamed(ctx, q, defined, p.ID, e.kind, loads); err != nil {
			return 0, err
		}
	case own.ServerID != 0:
		return own.ServerID, nil
	default:
		l, err := pickServer(e.kind, loads)
		if err != nil {
			return 0, err
		}
		to = l.server.ID
	}
	if own.ServerID != 0 {
		return to, nil
	}
	return to, q.UpsertPlacement(ctx, store.UpsertPlacementParams{ProjectID: p.ID, Kind: string(e.kind), ServerID: to})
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

// pickNamed picks one of the servers an org's environment names: one where
// the project runs environments of the same kind, or else any of its
// environments, or else any of them; the best one if there are several.
func pickNamed(ctx context.Context, q *store.Queries, defined store.OrgEnvironment, projectID int64, kind apitypes.EnvironmentKind, loads []serverLoad) (int64, error) {
	rows, err := q.ListOrgEnvironmentServers(ctx, defined.OrgID)
	if err != nil {
		return 0, err
	}
	envs, err := q.ListEnvironments(ctx, projectID)
	if err != nil {
		return 0, err
	}
	var named, runs, runsKind []serverLoad
	for _, l := range loads {
		if !slices.Contains(rows, store.OrgEnvironmentServer{OrgID: defined.OrgID, Name: defined.Name, ServerID: l.server.ID}) {
			continue
		}
		named = append(named, l)
		if slices.ContainsFunc(envs, func(e store.Environment) bool { return e.ServerID == l.server.ID }) {
			runs = append(runs, l)
		}
		if slices.ContainsFunc(envs, func(e store.Environment) bool { return e.ServerID == l.server.ID && e.Kind == string(kind) }) {
			runsKind = append(runsKind, l)
		}
	}
	for _, among := range [][]serverLoad{runsKind, runs, named} {
		if l, err := pickServer(kind, among); err == nil {
			return l.server.ID, nil
		}
	}
	return 0, noNamedServerError(defined.Name, kind, named)
}

func noNamedServerError(name string, kind apitypes.EnvironmentKind, named []serverLoad) error {
	fix := fmt.Sprintf("an admin of the organization can pick another with `dock org environment set %s --server <name>`", name)
	if len(named) == 0 {
		return conflict("environment %s has no server in this organization; %s", name, fix)
	}
	offline, closed := 0, 0
	for _, l := range named {
		if l.server.DisabledForPlacement || !acceptsKind(l.server, kind) {
			closed++
		} else {
			offline++
		}
	}
	if offline > 0 {
		return errf(apitypes.CodeServerOffline, "no server of environment %s is online; try again later, or %s", name, fix)
	}
	return conflict("no server of environment %s takes new %s environments; %s", name, kindWords(kind), fix)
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
	slices.SortStableFunc(out, func(x, y apitypes.OrgEnvironment) int { return environmentOrder(x.Name) - environmentOrder(y.Name) })
	if a.mayListOrgServers() != nil {
		return out, nil
	}
	return out, c.addEnvironmentServers(ctx, a.OrgID, out, used)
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

func (c *Core) addEnvironmentServers(ctx context.Context, orgID int64, envs []apitypes.OrgEnvironment, used []store.ListOrgEnvironmentsRow) error {
	loads, err := c.orgServerLoads(ctx, c.store.Queries, orgID)
	if err != nil {
		return err
	}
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
			if listed || e.AnyServer && !l.server.DisabledForPlacement && acceptsEnvironment(l.server, e.Name, used) {
				e.Servers = append(e.Servers, apitypes.OrgServer{Name: l.server.Name, Online: l.online})
			}
		}
	}
	return nil
}

// acceptsEnvironment reports whether the server accepts a kind that
// environments with this name have: the one the name gives, or one the org
// (used: its live environments) made with --kind.
func acceptsEnvironment(srv store.Server, name string, used []store.ListOrgEnvironmentsRow) bool {
	return acceptsKind(srv, kindIn(used, name)) || slices.ContainsFunc(used, func(e store.ListOrgEnvironmentsRow) bool {
		return !e.Preview && name != previewsName && e.Name == name && acceptsKind(srv, apitypes.EnvironmentKind(e.Kind))
	})
}

// SetOrgEnvironment defines an environment for the org, or changes which
// servers new ones are created on: the named ones, or any server the org
// may use. Existing environments stay where they are, and a server already
// named may stay so when it stops accepting the environment. Unlimited
// admins.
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
	used, err := q.ListOrgEnvironments(ctx, orgID)
	if err != nil {
		return err
	}
	named, err := q.ListOrgEnvironmentServers(ctx, orgID)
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
		srv := loads[i].server
		listed := slices.Contains(named, store.OrgEnvironmentServer{OrgID: orgID, Name: name, ServerID: srv.ID})
		if !listed && !acceptsEnvironment(srv, name, used) {
			return invalid("server %s doesn't accept %s environments, which new %s ones are; a platform operator has to allow them on it", srv.Name, kindWords(kindIn(used, name)), name)
		}
		if err := q.AddOrgEnvironmentServer(ctx, store.AddOrgEnvironmentServerParams{OrgID: orgID, Name: name, ServerID: srv.ID}); err != nil {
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

// canRunOn refuses a server the org may not use, or one that doesn't
// accept the kind. For operators, as mayUseServer is.
func canRunOn(ctx context.Context, q *store.Queries, orgID int64, srv store.Server, kind apitypes.EnvironmentKind) error {
	if !acceptsKind(srv, kind) {
		return invalid("server %s doesn't accept %s environments; allow them with `dock server update %s --%s`", srv.Name, kindWords(kind), srv.Name, kindWords(kind))
	}
	return mayUseServer(ctx, q, orgID, srv)
}

// setServerOrgs says which orgs may use the server: every one, or those
// with these slugs. An org that no longer may loses the server from its
// environments and its projects' pins to it; what it runs there stays.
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
	if err := q.UnpinClosedServer(ctx, serverID); err != nil {
		return err
	}
	return q.DropClosedServerEnvironments(ctx, serverID)
}

// ListPlacements returns which server a project's environments of each
// kind live on. Operators only, as servers are (seesServers).
func (c *Core) ListPlacements(ctx context.Context, a Actor, project string) ([]apitypes.Placement, error) {
	if err := a.requirePlatform(PlatformView, "reading placements"); err != nil {
		return nil, err
	}
	p, err := c.loadProject(ctx, a.OrgID, project)
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListPlacements(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	names, err := c.serverNames(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.Placement, 0, len(rows))
	for _, r := range rows {
		out = append(out, apitypes.Placement{Kind: apitypes.EnvironmentKind(r.Kind), Server: names[r.ServerID], Pinned: r.Pinned})
	}
	return out, nil
}

// PinPlacement puts a project's environments of kind on a server chosen by
// an admin. Only before the project has any of that kind: moving placed
// environments (and their volumes) is a later feature. The server must
// accept the kind; being disabled for placement doesn't stop a pin.
func (c *Core) PinPlacement(ctx context.Context, a Actor, project string, kind apitypes.EnvironmentKind, server string) (apitypes.Placement, error) {
	if err := a.requirePlatform(ServersManage, "pinning a project to a server"); err != nil {
		return apitypes.Placement{}, err
	}
	if !validKind(kind) {
		return apitypes.Placement{}, invalid("kind must be production or non_production")
	}
	p, err := c.loadProject(ctx, a.OrgID, project)
	if err != nil {
		return apitypes.Placement{}, err
	}
	if err := notArchived(p); err != nil {
		return apitypes.Placement{}, err
	}
	srv, err := c.loadServer(ctx, server)
	if err != nil {
		return apitypes.Placement{}, err
	}
	if err := canRunOn(ctx, c.store.Queries, p.OrgID, srv, kind); err != nil {
		return apitypes.Placement{}, err
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		n, err := q.CountKindEnvironments(ctx, store.CountKindEnvironmentsParams{ProjectID: p.ID, Kind: string(kind)})
		if err != nil {
			return err
		}
		if n > 0 {
			pl, err := q.GetPlacement(ctx, store.GetPlacementParams{ProjectID: p.ID, Kind: string(kind)})
			if err != nil {
				return err
			}
			if pl.ServerID == srv.ID {
				return nil
			}
			return conflict("project %s already has %s environments on another server; moving them isn't supported yet", p.Name, kindWords(kind))
		}
		return q.UpsertPlacement(ctx, store.UpsertPlacementParams{ProjectID: p.ID, Kind: string(kind), ServerID: srv.ID, Pinned: true})
	})
	if err != nil {
		return apitypes.Placement{}, err
	}
	c.audit(ctx, a, "project.pin", &p, nil, p.Name, fmt.Sprintf("pinned %s environments to server %s", kindWords(kind), srv.Name))
	return apitypes.Placement{Kind: kind, Server: srv.Name, Pinned: true}, nil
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

// checkMoveMemory refuses a move of es to a server whose memory, less the
// limits of the services already placed there, doesn't fit needMB. It
// counts limits, not use, so MoveEnvironmentRequest.OverMemory skips it.
func (c *Core) checkMoveMemory(ctx context.Context, es envScope, to store.Server, needMB int64) error {
	loads, err := c.store.ListServerLoads(ctx, int64(c.cfg.Defaults.MemoryMB))
	if err != nil {
		return err
	}
	for _, l := range loads {
		if l.Server.ID != to.ID || l.Server.MemoryBytes == 0 {
			continue
		}
		if free := l.Server.MemoryBytes>>20 - l.ReservedMb; needMB > free {
			return conflict("server %s has %d MB left after its services' memory limits and %s's limits add up to %d MB; lower limits there, pick another server, or move it anyway with `dock env move %s -p %s --to %s --over-memory`",
				to.Name, max(free, 0), es, needMB, es.env.Name, es.project.Name, to.Name)
		}
	}
	return nil
}
