package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Paths on a domain (ADR 2026-12-23-paths-on-a-domain). A domain belongs
// to one service, which gets every request but those under a path that
// goes to another: example.com/api to api, the rest to web. The path
// belongs to the service that gets it, is protected as that service is
// (as the domain's when it has no protection of its own), and counts for
// it in the numbers. A path whose service doesn't run answers 503; it
// never falls through to the domain's.

const maxDomainPaths = 100

// ListPaths returns the paths of other services' domains that go to a
// service.
func (c *Core) ListPaths(ctx context.Context, a Actor, ref ServiceRef) ([]apitypes.DomainPath, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "listing domains")
	if err != nil {
		return nil, err
	}
	rows, ing, err := c.pathsOf(ctx, ss)
	if err != nil {
		return nil, err
	}
	out := []apitypes.DomainPath{}
	for _, r := range rows {
		if r.ServiceID == ss.svc.ID {
			out = append(out, toDomainPath(a, r, ing))
		}
	}
	return out, nil
}

func (c *Core) pathsOf(ctx context.Context, ss svcScope) ([]store.ListProjectDomainPathsRow, serverIngress, error) {
	rows, err := c.store.ListProjectDomainPaths(ctx, ss.project.ID)
	if err != nil {
		return nil, serverIngress{}, err
	}
	ing, err := c.envIngress(ctx, ss.envScope)
	return rows, ing, err
}

// withPaths sets the paths of doms, domains of ss, as a sees them.
func (c *Core) withPaths(ctx context.Context, a Actor, ss svcScope, doms []apitypes.Domain) error {
	rows, ing, err := c.pathsOf(ctx, ss)
	if err != nil {
		return err
	}
	for i := range doms {
		doms[i].Paths = pathsOn(a, rows, ss.svc.ID, doms[i].Hostname, ing)
	}
	return nil
}

func pathsOn(a Actor, rows []store.ListProjectDomainPathsRow, domainService int64, hostname string, ing serverIngress) []apitypes.DomainPath {
	var out []apitypes.DomainPath
	for _, r := range rows {
		if r.DomainServiceID == domainService && r.Hostname == hostname {
			out = append(out, toDomainPath(a, r, ing))
		}
	}
	return out
}

// pathsFrom lists the paths of other projects' domains that go to a
// service.
func pathsFrom(a Actor, rows []store.ListProjectDomainPathsRow, service int64, ing serverIngress) []apitypes.DomainPath {
	var out []apitypes.DomainPath
	for _, r := range rows {
		if r.ServiceID == service && r.DomainProjectID != r.ProjectID {
			out = append(out, toDomainPath(a, r, ing))
		}
	}
	return out
}

// toDomainPath is a path as a sees it. Actor{} sees no other project, for
// what everyone who can open the domain's project gets.
func toDomainPath(a Actor, r store.ListProjectDomainPathsRow, ing serverIngress) apitypes.DomainPath {
	p := apitypes.DomainPath{
		Hostname: r.Hostname, Path: r.Path, URL: ing.scheme() + r.Hostname + r.Path, Service: r.ServiceName, StripPrefix: r.StripPrefix, Running: r.Running,
		DomainService: r.DomainServiceName, DomainStatus: apitypes.DomainStatus(r.DomainStatus), DomainPrivate: r.DomainPrivate, Access: apitypes.AccessMode(r.AccessMode), CreatedAt: r.CreatedAt,
	}
	if r.ProjectID == r.DomainProjectID {
		return p
	}
	p.OtherProject = true
	p.Project, p.Environment, p.DomainProject, p.DomainEnvironment = r.ProjectName, r.EnvironmentName, r.DomainProjectName, r.DomainEnvironmentName
	if !a.canSee(r.OrgID, r.ProjectID, r.EnvironmentID) {
		p.Service, p.Project, p.Environment = "", "", ""
	}
	if !a.canSee(r.OrgID, r.DomainProjectID, r.DomainEnvironmentID) {
		p.DomainService, p.DomainProject, p.DomainEnvironment = "", "", ""
	}
	return p
}

// pathPlace names the service a path goes to, for someone at project.
func pathPlace(a Actor, r store.ListProjectDomainPathsRow, project int64) string {
	switch {
	case r.ProjectID == project:
		return r.ServiceName
	case a.canSee(r.OrgID, r.ProjectID, r.EnvironmentID):
		return r.ServiceName + " in " + r.ProjectName + "/" + r.EnvironmentName
	}
	return "a service in another project"
}

// SetPath sends a path of a domain, with everything under it, to a
// service: example.com/api to api. The domain is another service's in the
// same environment, or in another project on the same server where a can
// deploy too. A path that goes to another service already is
// refused, unless req.Move takes it from that one. A service that never
// had a published port is deployed again to get one.
func (c *Core) SetPath(ctx context.Context, a Actor, ref ServiceRef, req apitypes.SetPathRequest) (apitypes.PathChange, error) {
	return c.sendPath(ctx, a, ref, req, req.Move)
}

// sendPath is SetPath; takeOther says whether req.Move also takes the path
// from another project, which staged changes don't.
func (c *Core) sendPath(ctx context.Context, a Actor, ref ServiceRef, req apitypes.SetPathRequest, takeOther bool) (apitypes.PathChange, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "adding a domain")
	if _, locked := errors.AsType[*LockedError](err); locked {
		// An approval here is no use when the domain's project says no.
		if owner, d, err := c.pathDomain(ctx, ss, req.Hostname); err == nil {
			if err := c.pathAllowed(a, ss, owner, d); CodeOf(err) == apitypes.CodeForbidden {
				return apitypes.PathChange{}, err
			}
		}
	}
	if err != nil {
		return apitypes.PathChange{}, err
	}
	if ss.svc.ArchivedAt != nil {
		return apitypes.PathChange{}, invalid("service %s is archived", ss)
	}
	path, err := node.NormalizePath(req.Path)
	if err != nil {
		return apitypes.PathChange{}, invalid("%v", err)
	}
	owner, d, err := c.pathDomain(ctx, ss, req.Hostname)
	if err == nil {
		err = c.pathAllowed(a, ss, owner, d)
	}
	if err != nil {
		return apitypes.PathChange{}, err
	}
	forwards, err := c.store.ListServiceForwards(ctx, owner.svc.ID)
	if err != nil {
		return apitypes.PathChange{}, err
	}
	forwards = slices.DeleteFunc(forwards, func(f store.ServerForward) bool { return f.MoveID == 0 })
	if err := c.pathsSupported(ss.env.ServerID); err != nil {
		return apitypes.PathChange{}, err
	}
	for _, f := range forwards {
		if err := c.pathsSupported(f.ServerID); err != nil {
			return apitypes.PathChange{}, fmt.Errorf("%s still comes in through a server it moved away from: %w", d.Hostname, err)
		}
	}
	var from string
	var left, lost int64
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if owner.project.ID != ss.project.ID {
			if err := pathsStay(ctx, q, ss.envScope, owner.envScope); err != nil {
				return err
			}
		}
		rows, err := q.ListProjectDomainPaths(ctx, owner.project.ID)
		if err != nil {
			return err
		}
		n, exists, longest := 0, false, 0
		for _, r := range rows {
			if r.Hostname != d.Hostname || r.DomainServiceID != d.ServiceID {
				continue
			}
			n++
			if node.PathTakes(r.Path, path) && len(r.Path) > longest {
				left, longest = r.ServiceID, len(r.Path)
			}
			if r.Path != path {
				continue
			}
			if exists = true; r.ServiceID == ss.svc.ID {
				continue
			}
			if !req.Move || !takeOther && r.ProjectID != ss.project.ID {
				return errf(apitypes.CodeHostnameTaken, "%s%s goes to %s already; move it to %s (--move), or use another path", d.Hostname, path, pathPlace(a, r, ss.project.ID), ss.svc.Name)
			}
			from, lost = pathPlace(Actor{}, r, ss.project.ID), r.ServiceID
		}
		if n >= maxDomainPaths && !exists {
			return conflict("%s has %d paths already, the most it may have", d.Hostname, maxDomainPaths)
		}
		if err := c.forwardPath(ctx, q, ss.svc.ID, forwards); err != nil {
			return err
		}
		return q.SaveDomainPath(ctx, store.SaveDomainPathParams{DomainID: d.ID, Path: path, ServiceID: ss.svc.ID, StripPrefix: req.StripPrefix, CreatedAt: now()})
	})
	if err != nil {
		return apitypes.PathChange{}, err
	}
	summary := fmt.Sprintf("sent %s%s to %s", d.Hostname, path, ss.svc.Name)
	if from != "" {
		summary = fmt.Sprintf("moved %s%s from %s to %s", d.Hostname, path, from, ss.svc.Name)
	}
	c.audit(ctx, a, "domain.path", &ss.project, &ss.env, ss.String(), summary)
	if owner.project.ID != ss.project.ID {
		c.audit(ctx, a, "domain.path", &owner.project, &owner.env, owner.String(), fmt.Sprintf("sent %s%s to a service in another project", d.Hostname, path))
	}
	if lost != 0 {
		if loser, err := c.scopeOf(ctx, lost); err == nil && loser.project.ID != ss.project.ID && loser.project.ID != owner.project.ID {
			c.audit(ctx, a, "domain.path_remove", &loser.project, &loser.env, loser.String(), fmt.Sprintf("lost %s%s to a service in another project", d.Hostname, path))
		}
	}
	for _, f := range forwards {
		c.ensureForwards(ctx, f.ServerID)
	}
	c.applyRoutesOf(ctx, []int64{ss.env.ServerID}, owner.svc.ID)
	c.pathChecks(ctx, owner, left, d.Hostname, path)
	var out apitypes.PathChange
	if out.Release, err = c.routeNew(ctx, a, ss, true); err != nil {
		return out, err
	}
	paths, err := c.publishPaths(ctx, a, owner, d.Hostname)
	if i := slices.IndexFunc(paths, func(p apitypes.DomainPath) bool { return p.Path == path }); i >= 0 {
		out.Path = paths[i]
	}
	return out, err
}

// pathAllowed says whether a path of owner's domain may go to ss: within
// one environment, or to another project on the same server by someone
// who can deploy in both.
func (c *Core) pathAllowed(a Actor, ss, owner svcScope, d store.Domain) error {
	switch {
	case owner.project.ID != ss.project.ID && !a.canSee(owner.project.OrgID, owner.project.ID, owner.env.ID):
		return noSuchDomain(d.Hostname)
	case d.RedirectTo != "":
		return invalid("%s redirects to %s, so it has no paths; add the path to %s", d.Hostname, d.RedirectTo, d.RedirectTo)
	case owner.env.ID == ss.env.ID:
		return nil
	case owner.project.ID == ss.project.ID:
		return invalid("%s isn't a domain of %s; a path goes to a service in the environment of its domain, or in another project", d.Hostname, ss.envScope)
	}
	a.ExpectedProjectID, a.checkOnly, a.askFirst = 0, false, false
	err := a.checkEnv(apitypes.ScopeDeploy, "adding a domain", owner.project, owner.env)
	if _, ok := errors.AsType[*LockedError](err); ok {
		// A request is for one environment, and those who decide it there
		// may not see the other project.
		return errf(apitypes.CodeForbidden, "%s needs an approval of its own for this, and a request covers one environment: someone who may approve there adds the path, or unlocks it for a while (`dock env unlock`)", owner.envScope)
	}
	return err
}

func noSuchDomain(hostname string) error {
	return notFound("%s is not a domain in Dock; add it to the service that gets everything else on it first", hostname)
}

// pathsStay checks that two environments with a path between them are on
// one server and that neither is leaving it.
func pathsStay(ctx context.Context, q *store.Queries, envs ...envScope) error {
	var server int64
	for _, es := range envs {
		e, err := q.GetEnvironment(ctx, es.env.ID)
		if err != nil {
			return err
		}
		if server != 0 && e.ServerID != server {
			return invalid("%s and %s are on different servers; a path of a domain goes to a service on the domain's server", envs[0], envs[1])
		}
		if server = e.ServerID; server != es.env.ServerID {
			return conflict("%s moved to another server meanwhile; add the path again", es)
		}
		if _, err := q.GetOpenEnvironmentMove(ctx, e.ID); err == nil {
			return conflict("%s is moving, or services move out of it or into it; add the path once the move ends", es)
		} else if !store.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (c *Core) routedServices(ctx context.Context, es envScope) (map[int64]bool, error) {
	doms, err := c.store.ListEnvironmentDomains(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	routed := map[int64]bool{}
	for _, d := range doms {
		routed[d.ServiceID] = true
	}
	paths, err := c.store.ListProjectDomainPaths(ctx, es.project.ID)
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		if p.EnvironmentID == es.env.ID {
			routed[p.ServiceID] = true
		}
	}
	return routed, nil
}

// pathsHold refuses to move an environment to another server while a path
// between it and another project needs them on one.
func pathsHold(ctx context.Context, q *store.Queries, es envScope) error {
	rows, err := q.ListProjectDomainPaths(ctx, es.project.ID)
	if err != nil {
		return err
	}
	var held []string
	for _, r := range rows {
		if r.ProjectID != r.DomainProjectID && (r.EnvironmentID == es.env.ID || r.DomainEnvironmentID == es.env.ID) {
			held = append(held, r.Hostname+r.Path)
		}
	}
	if len(held) == 0 {
		return nil
	}
	return conflict("%s can't move while %s goes between it and another project, which has to be on the same server; remove the path first (`dock domain remove %s -s <service>`)", es, strings.Join(held, ", "), held[0])
}

// RemovePath ends a path: its requests go where a shorter path of the
// domain sends them, or to the domain's own service. ref is the service
// the path goes to, or the domain's own.
func (c *Core) RemovePath(ctx context.Context, a Actor, ref ServiceRef, hostname, path string) error {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "removing a domain")
	if err != nil {
		return err
	}
	if path, err = node.NormalizePath(path); err != nil {
		return invalid("%v", err)
	}
	owner, d, err := c.pathDomain(ctx, ss, hostname)
	if err != nil {
		return err
	}
	rows, err := c.store.ListProjectDomainPaths(ctx, owner.project.ID)
	if err != nil {
		return err
	}
	own := owner.svc.ID == ss.svc.ID
	i := slices.IndexFunc(rows, func(r store.ListProjectDomainPathsRow) bool {
		return r.Hostname == d.Hostname && r.DomainServiceID == d.ServiceID && r.Path == path && (own || r.ServiceID == ss.svc.ID)
	})
	if i < 0 && !a.canSee(owner.project.OrgID, owner.project.ID, owner.env.ID) {
		return noSuchDomain(d.Hostname)
	}
	if i < 0 {
		return notFound("%s%s doesn't go to %s", d.Hostname, path, map[bool]string{true: "another service", false: ss.String()}[own])
	}
	from, err := c.scopeOf(ctx, rows[i].ServiceID)
	if err != nil {
		return err
	}
	n, err := c.store.DeleteDomainPath(ctx, store.DeleteDomainPathParams{DomainID: d.ID, Path: path, ServiceID: from.svc.ID})
	if err != nil {
		return err
	}
	if n == 0 {
		return conflict("%s%s changed meanwhile; look at it again", d.Hostname, path)
	}
	c.applyRoutesOf(ctx, []int64{ss.env.ServerID}, owner.svc.ID)
	c.pathChecks(ctx, owner, from.svc.ID, d.Hostname, path)
	if rows, err = c.store.ListProjectDomainPaths(ctx, owner.project.ID); err != nil {
		return err
	}
	c.auditPathEnd(ctx, a, rows, owner, from, d.Hostname, path)
	_, err = c.publishPaths(ctx, a, owner, d.Hostname)
	return err
}

// endedPaths settles the paths between deleted services and other
// projects, once their rows are gone: the domains' own services get the
// requests, and the other side loses its checks and hears of it. rows are
// the project's paths from before.
func (c *Core) endedPaths(ctx context.Context, a Actor, rows []store.ListProjectDomainPathsRow, d deletion) {
	ctx = context.WithoutCancel(ctx)
	gone := map[int64]bool{}
	for _, s := range d.svcs {
		gone[s.ID] = true
	}
	var servers, left []int64
	for _, r := range rows {
		if gone[r.ServiceID] == gone[r.DomainServiceID] {
			continue
		}
		stays, words := r.DomainServiceID, "removed %s%s, whose service was deleted"
		if gone[r.DomainServiceID] {
			stays, words = r.ServiceID, "removed %s%s, whose domain was deleted"
			c.uptime.DropHost(ctx, r.ServiceID, r.Hostname)
		}
		ss, err := c.scopeOf(ctx, stays)
		if err != nil {
			c.log.Error("settle a deleted path", "domain", r.Hostname, "path", r.Path, "err", err)
			continue
		}
		servers, left = append(servers, ss.env.ServerID), append(left, stays)
		c.audit(ctx, a, "domain.path_remove", &ss.project, &ss.env, ss.String(), fmt.Sprintf(words, r.Hostname, r.Path))
	}
	c.applyRoutesOf(ctx, servers, left...)
}

func (c *Core) auditPathEnd(ctx context.Context, a Actor, rows []store.ListProjectDomainPathsRow, owner, from svcScope, hostname, path string) {
	tell := func(ss svcScope) {
		next, longest := "a service in another project", 0
		if owner.project.ID == ss.project.ID {
			next = owner.svc.Name
		}
		for _, r := range rows {
			if r.Hostname == hostname && strings.HasPrefix(path, r.Path+"/") && len(r.Path) > longest {
				next, longest = pathPlace(Actor{}, r, ss.project.ID), len(r.Path)
			}
		}
		c.audit(ctx, a, "domain.path_remove", &ss.project, &ss.env, ss.String(), fmt.Sprintf("removed %s%s, which goes to %s now", hostname, path, next))
	}
	tell(from)
	if owner.project.ID != from.project.ID {
		tell(owner)
	}
}

// forwardPath has the servers that forward a domain's service since it
// moved away forward one that gets a path of the domain too, for that path
// only.
func (c *Core) forwardPath(ctx context.Context, q *store.Queries, serviceID int64, domain []store.ServerForward) error {
	if len(domain) == 0 {
		return nil
	}
	have, err := q.ListServiceForwardServers(ctx, serviceID)
	if err != nil {
		return err
	}
	for _, f := range domain {
		if slices.Contains(have, f.ServerID) {
			continue
		}
		port, err := c.allocateHostPort(ctx, q, f.ServerID)
		if err != nil {
			return err
		}
		if err := q.CreateServerForward(ctx, store.CreateServerForwardParams{ServerID: f.ServerID, HostPort: port, ServiceID: serviceID, CreatedAt: now()}); err != nil {
			return err
		}
	}
	return nil
}

// pathChecks settles the uptime checks once a path of owner's domain is
// another service's: the checks under it of left, whose path took it
// before, go (0 when none did), and the others ask for the protection
// they meet now.
func (c *Core) pathChecks(ctx context.Context, owner svcScope, left int64, hostname, path string) {
	if left != 0 && left != owner.svc.ID {
		c.uptime.DropPath(ctx, left, hostname, path)
	}
	c.uptime.Kick()
}

// pathDomain is the domain a path of hostname to ss is on, and the
// service it belongs to.
func (c *Core) pathDomain(ctx context.Context, ss svcScope, hostname string) (svcScope, store.Domain, error) {
	host, err := normalizeDomain(hostname)
	if err != nil {
		return svcScope{}, store.Domain{}, err
	}
	if _, wild := wildcardParent(host); wild {
		return svcScope{}, store.Domain{}, invalid("a wildcard domain has no paths; add the hostname the path is on first")
	}
	of, err := c.store.DomainScope(ctx, store.DomainScopeParams{Hostname: host, OrgID: ss.project.OrgID})
	switch {
	case store.IsNotFound(err):
		return svcScope{}, store.Domain{}, noSuchDomain(host)
	case err != nil:
		return svcScope{}, store.Domain{}, err
	}
	owner, err := c.scopeOf(ctx, of.ServiceID)
	if err != nil {
		return svcScope{}, store.Domain{}, err
	}
	d, err := c.store.GetServiceDomain(ctx, store.GetServiceDomainParams{Hostname: host, ServiceID: of.ServiceID})
	return owner, d, err
}

func (c *Core) pathsSupported(serverID int64) error {
	if serverID == c.localID || c.nodes == nil || c.nodes.State(serverID).Hello.Protocol >= remote.PathProtocol {
		return nil
	}
	return invalid("the server runs an older dock, or hasn't connected yet, and can't send a path to another service; a platform operator has to update it")
}

// publishPaths tells open pages about the paths of owner's domain, and
// returns them as a sees them.
func (c *Core) publishPaths(ctx context.Context, a Actor, owner svcScope, hostname string) ([]apitypes.DomainPath, error) {
	doms, err := c.domainsOf(ctx, Actor{}, owner)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(doms, func(d apitypes.Domain) bool { return d.Hostname == hostname })
	if i < 0 {
		return nil, nil
	}
	c.publish(owner, apitypes.Event{Type: apitypes.EventDomain, Domain: &doms[i]})
	rows, ing, err := c.pathsOf(ctx, owner)
	return pathsOn(a, rows, owner.svc.ID, hostname, ing), err
}

// tellReceivers has open pages of other projects read a path again once
// the status of its domain, one of owner's, changed. The event has the
// path alone: the domain isn't theirs.
func (c *Core) tellReceivers(ctx context.Context, owner svcScope, hostname string) {
	rows, ing, err := c.pathsOf(ctx, owner)
	if err != nil {
		c.log.Error("read a domain's paths", "domain", hostname, "err", err)
		return
	}
	for _, r := range rows {
		if r.Hostname != hostname || r.DomainServiceID != owner.svc.ID || r.ProjectID == owner.project.ID {
			continue
		}
		to, err := c.scopeOf(ctx, r.ServiceID)
		if err != nil {
			c.log.Error("tell a path's service about its domain", "domain", hostname, "path", r.Path, "err", err)
			continue
		}
		c.publish(to, apitypes.Event{Type: apitypes.EventDomain, Domain: &apitypes.Domain{Hostname: hostname, Paths: []apitypes.DomainPath{toDomainPath(Actor{}, r, ing)}}})
	}
}

// accessOwner is the service whose protection a visitor of d signs in to,
// and the path in front of its sign-in callback: d's own service, or for
// a path of d the one it goes to, if that has a protection of its own.
func (c *Core) accessOwner(ctx context.Context, d store.Domain, path string) (service int64, prefix string, err error) {
	if path == "" {
		return d.ServiceID, "", nil
	}
	id, err := c.store.GetPathOfHostname(ctx, store.GetPathOfHostnameParams{Hostname: d.Hostname, Path: path})
	if store.IsNotFound(err) {
		return 0, "", notFound("%s%s doesn't go to another service any more; open it again", d.Hostname, path)
	}
	if err != nil {
		return 0, "", err
	}
	switch _, err := c.store.GetServiceAccess(ctx, id); {
	case store.IsNotFound(err):
		return d.ServiceID, path, nil
	case err != nil:
		return 0, "", err
	}
	return id, path, nil
}

// pathRow is a path to route: the service it goes to, and the routed row
// of the domain it is on.
type pathRow struct {
	owner store.ListRoutableDomainsRow
	to    store.ListRoutableDomainsRow
	path  string
	strip bool
}

// routablePaths are the paths of the domains in rows, which a server
// routes. It adds the services that moved away from it to held.
func (c *Core) routablePaths(ctx context.Context, serverID int64, rows []store.ListRoutableDomainsRow, held map[int64]bool) ([]pathRow, error) {
	paths, err := c.store.ListRoutablePaths(ctx, serverID)
	if err != nil || len(paths) == 0 {
		return nil, err
	}
	owners := make(map[string]store.ListRoutableDomainsRow, len(rows))
	for _, d := range rows {
		owners[d.Hostname] = d
	}
	var out []pathRow
	for _, p := range paths {
		owner, ok := owners[p.Hostname]
		if !ok {
			continue
		}
		if p.Forwarded && p.HostPort != 0 {
			held[p.ServiceID] = true
		}
		out = append(out, pathRow{owner: owner, path: p.Path, strip: p.StripPrefix, to: store.ListRoutableDomainsRow{
			Hostname: p.Hostname, ServiceID: p.ServiceID, ServiceName: p.ServiceName, Stopped: p.Stopped,
			EnvironmentID: p.EnvironmentID, ProjectID: p.ProjectID, OrgID: p.OrgID, Asleep: p.Asleep, Sleepable: p.Sleepable,
			HostPort: p.HostPort, ReleaseID: p.ReleaseID, SecurityHeaders: p.SecurityHeaders,
			AccessMode: p.AccessMode, AccessUsername: p.AccessUsername, AccessPasswordHash: p.AccessPasswordHash, AccessKey: p.AccessKey,
		}})
	}
	return out, nil
}

// path is the route of a path. It always is one: a path that can't be
// served says so instead of going to the domain's own service.
func (b routeBuilder) path(p pathRow, tunnelOnly bool) node.Route {
	d := b.live(p.to)
	if d.HostPort == 0 || d.ReleaseID == 0 {
		d.Stopped = true
	}
	acc, err := b.c.routeAccess(d)
	if acc == nil && err == nil {
		acc, err = b.c.routeAccess(p.owner)
	} else if acc != nil && !acc.Login() {
		acc.Realm = d.ServiceName
	}
	if err != nil {
		b.c.log.Error("path left out of routing", "domain", d.Hostname, "path", p.path, "err", err)
		d.Stopped, acc = true, nil
	}
	r := b.service(d, acc, tunnelOnly)
	r.Hostnames, r.Path, r.StripPath = []string{d.Hostname}, p.path, p.strip && !d.Stopped
	b.count(&r, d.Hostname, p.owner.ServiceID, d)
	return r
}

// hostsAfter says which hostnames take paths once all that is staged and
// planned is applied, and which leave the service they are on, with their
// paths.
func (ep *envPlan) hostsAfter(le *liveEnv) (takes, freed map[string]bool) {
	type at struct{ service, host string }
	live, added := map[at]bool{}, map[at]bool{}
	freed = map[string]bool{}
	plain := func(host, redirect string) bool {
		_, wild := wildcardParent(host)
		return redirect == "" && !wild
	}
	for name, ls := range le.svcs {
		for _, d := range ls.domains {
			live[at{name, d.Hostname}] = plain(d.Hostname, d.RedirectTo)
		}
		for host, d := range ls.stagedDomains {
			if d.Action == "remove" {
				freed[host] = true
			} else {
				added[at{name, host}] = plain(host, d.RedirectTo)
			}
		}
	}
	for _, d := range ep.domains {
		here := at{d.service, d.host}
		_, isLive := live[here]
		switch {
		case d.cancel && isLive:
			delete(freed, d.host)
		case d.cancel:
			delete(added, here)
		case d.remove:
			freed[d.host] = true
		default:
			added[here] = plain(d.host, d.redirect)
		}
	}
	takes = map[string]bool{}
	stays := func(service string) bool {
		ls := le.svcs[service]
		return !slices.Contains(ep.archive, service) && (ls == nil || ls.row.Staged != "archive" || slices.Contains(ep.unarchive, service))
	}
	for d, ok := range live {
		takes[d.host] = takes[d.host] || ok && !freed[d.host] && stays(d.service)
	}
	for d, ok := range added {
		takes[d.host] = takes[d.host] || ok && stays(d.service)
	}
	return takes, freed
}

// planPaths plans the paths services of a file get, once the file's
// domains are planned: the file decides, so one that goes to another
// service is moved.
func (ep *envPlan) planPaths(line func(*[]apitypes.PlanChange, apitypes.PlanChange), services []apitypes.ServiceExport, le *liveEnv, pr pruning) error {
	takes, freed := ep.hostsAfter(le)
	live := map[string]store.ListProjectDomainPathsRow{}
	for _, r := range le.paths {
		if !freed[r.Hostname] {
			live[r.Hostname+r.Path] = r
		}
	}
	stage := func(d domainStage, change apitypes.PlanChange) {
		change.Service, change.Kind, change.Name = d.service, apitypes.PlanDomain, d.host
		line(&ep.changes, change)
		ep.domains = append(ep.domains, d)
		if !d.cancel {
			ep.staged++
		}
	}
	prefix := func(strip bool) string {
		if strip {
			return "without the path in front"
		}
		return "with the path in front"
	}

	inFile, planned := map[string]bool{}, map[string]bool{}
	for _, fs := range services {
		ls := le.svcs[fs.Name]
		planned[fs.Name] = ls != nil
		for _, d := range fs.Domains {
			if d.Path == "" {
				continue
			}
			host, err := normalizeDomain(d.Hostname)
			if err != nil {
				return invalid("service %s: %v", fs.Name, err)
			}
			path, err := node.NormalizePath(d.Path)
			if err != nil {
				return invalid("service %s: %v", fs.Name, err)
			}
			address := host + path
			if inFile[address] {
				return invalid("%s goes to two services in the file", address)
			}
			inFile[address] = true
			for other, o := range le.svcs {
				if s := o.stagedDomains[address]; other != fs.Name && s.Action == "add" {
					stage(domainStage{service: other, host: address, cancel: true}, apitypes.PlanChange{Action: apitypes.ChangeUpdate, Note: "drops its staged change"})
				}
			}
			var staged store.ListEnvironmentStagedDomainsRow
			if ls != nil {
				staged = ls.stagedDomains[address]
			}
			r, isLive := live[address]
			set := domainStage{service: fs.Name, host: address, strip: d.StripPrefix}
			switch {
			case ls == nil && le.archived[fs.Name]:
			case !takes[host]:
				line(&ep.manual, apitypes.PlanChange{Service: fs.Name, Kind: apitypes.PlanDomain, Action: apitypes.ChangeAdd, Name: address,
					Note: fmt.Sprintf("%s isn't a domain here that takes paths; add it to a service first", host)})
			case isLive && r.EnvironmentID != le.row.ID:
				line(&ep.manual, apitypes.PlanChange{Service: fs.Name, Kind: apitypes.PlanDomain, Action: apitypes.ChangeAdd, Name: address,
					Note: "goes to a service in another project now; remove it there first"})
			case isLive && r.ServiceName == fs.Name && r.StripPrefix == d.StripPrefix:
				if staged.ID != 0 {
					stage(domainStage{service: fs.Name, host: address, cancel: true}, apitypes.PlanChange{Action: apitypes.ChangeUpdate, Note: "drops its staged change"})
				}
			case isLive && r.ServiceName == fs.Name:
				stage(set, apitypes.PlanChange{Action: apitypes.ChangeUpdate, Old: prefix(r.StripPrefix), New: prefix(d.StripPrefix)})
			case isLive:
				stage(set, apitypes.PlanChange{Action: apitypes.ChangeAdd, New: prefix(d.StripPrefix), Note: "goes to " + r.ServiceName + " now"})
			default:
				stage(set, apitypes.PlanChange{Action: apitypes.ChangeAdd, New: prefix(d.StripPrefix)})
			}
		}
	}
	for name, ls := range le.svcs {
		for address, d := range ls.stagedDomains {
			if pr.items && planned[name] && d.Action == "add" && strings.Contains(address, "/") && !inFile[address] {
				stage(domainStage{service: name, host: address, cancel: true}, apitypes.PlanChange{Action: apitypes.ChangeUpdate, Note: "drops its staged change"})
			}
		}
	}
	for _, r := range le.paths {
		note := ""
		switch {
		case r.DomainEnvironmentID != le.row.ID || r.EnvironmentID == le.row.ID:
		case slices.Contains(ep.archive, r.DomainServiceName):
			note = "goes to another project, and stops as " + r.DomainServiceName + " is archived"
		case slices.ContainsFunc(ep.domains, func(d domainStage) bool { return d.remove && d.host == r.Hostname }):
			note = "goes to another project, and ends as its domain leaves this service"
		}
		if note != "" {
			line(&ep.changes, apitypes.PlanChange{Service: r.DomainServiceName, Kind: apitypes.PlanDomain, Action: apitypes.ChangeRemove, Name: r.Hostname + r.Path, Note: note})
		}
		address := r.Hostname + r.Path
		if _, ok := live[address]; !ok || r.EnvironmentID != le.row.ID || inFile[address] || !planned[r.ServiceName] {
			continue
		}
		switch staged := le.svcs[r.ServiceName].stagedDomains[address]; {
		case pr.items && staged.Action == "remove":
		case pr.items:
			stage(domainStage{service: r.ServiceName, host: address, remove: true}, apitypes.PlanChange{Action: apitypes.ChangeRemove})
		case pr.compose:
		default:
			line(&ep.kept, apitypes.PlanChange{Service: r.ServiceName, Kind: apitypes.PlanDomain, Action: apitypes.ChangeRemove, Name: address, Note: pr.keptNote("removes")})
		}
	}
	return nil
}
