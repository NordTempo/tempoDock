package core

import (
	"context"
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
			out = append(out, toDomainPath(r, ing))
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

// withPaths sets the paths of doms, domains of ss.
func (c *Core) withPaths(ctx context.Context, ss svcScope, doms []apitypes.Domain) error {
	rows, ing, err := c.pathsOf(ctx, ss)
	if err != nil {
		return err
	}
	for i := range doms {
		doms[i].Paths = pathsOn(rows, ss.svc.ID, doms[i].Hostname, ing)
	}
	return nil
}

func pathsOn(rows []store.ListProjectDomainPathsRow, domainService int64, hostname string, ing serverIngress) []apitypes.DomainPath {
	var out []apitypes.DomainPath
	for _, r := range rows {
		if r.DomainServiceID == domainService && r.Hostname == hostname {
			out = append(out, toDomainPath(r, ing))
		}
	}
	return out
}

func toDomainPath(r store.ListProjectDomainPathsRow, ing serverIngress) apitypes.DomainPath {
	return apitypes.DomainPath{
		Hostname: r.Hostname, Path: r.Path, URL: ing.scheme() + r.Hostname + r.Path, Service: r.ServiceName, StripPrefix: r.StripPrefix, Running: r.Running,
		DomainService: r.DomainServiceName, DomainStatus: apitypes.DomainStatus(r.DomainStatus), Access: apitypes.AccessMode(r.AccessMode), CreatedAt: r.CreatedAt,
	}
}

// SetPath sends a path of a domain, with everything under it, to a
// service: example.com/api to api. The domain is another service's in the
// same environment. A path that goes to another service already is
// refused, unless req.Move takes it from that one. A service that never
// had a published port is deployed again to get one.
func (c *Core) SetPath(ctx context.Context, a Actor, ref ServiceRef, req apitypes.SetPathRequest) (apitypes.PathChange, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "adding a domain")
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
	if err != nil {
		return apitypes.PathChange{}, err
	}
	forwards, err := c.store.ListServiceForwards(ctx, owner.svc.ID)
	if err != nil {
		return apitypes.PathChange{}, err
	}
	if err := c.pathsSupported(ss.env.ServerID); err != nil {
		return apitypes.PathChange{}, err
	}
	for _, f := range forwards {
		if err := c.pathsSupported(f.ServerID); err != nil {
			return apitypes.PathChange{}, fmt.Errorf("%s still comes in through a server it moved away from: %w", d.Hostname, err)
		}
	}
	var from string
	var left int64
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		rows, err := q.ListProjectDomainPaths(ctx, ss.project.ID)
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
			if !req.Move {
				return errf(apitypes.CodeHostnameTaken, "%s%s goes to %s already; move it to %s (--move), or use another path", d.Hostname, path, r.ServiceName, ss.svc.Name)
			}
			from = r.ServiceName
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
	for _, f := range forwards {
		c.ensureForwards(ctx, f.ServerID)
	}
	c.applyRoutesOf(ctx, []int64{ss.env.ServerID}, owner.svc.ID)
	c.pathChecks(ctx, owner, left, d.Hostname, path)
	var out apitypes.PathChange
	if out.Release, err = c.routeNew(ctx, a, ss, true); err != nil {
		return out, err
	}
	paths, err := c.publishPaths(ctx, owner, d.Hostname)
	if i := slices.IndexFunc(paths, func(p apitypes.DomainPath) bool { return p.Path == path }); i >= 0 {
		out.Path = paths[i]
	}
	return out, err
}

// RemovePath ends a path that goes to a service: its requests go where a
// shorter path of the domain sends them, or to the domain's own service.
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
	n, err := c.store.DeleteDomainPath(ctx, store.DeleteDomainPathParams{DomainID: d.ID, Path: path, ServiceID: ss.svc.ID})
	if err != nil {
		return err
	}
	if n == 0 {
		return notFound("%s%s doesn't go to %s", d.Hostname, path, ss)
	}
	c.applyRoutesOf(ctx, []int64{ss.env.ServerID}, owner.svc.ID)
	c.pathChecks(ctx, owner, ss.svc.ID, d.Hostname, path)
	paths, err := c.publishPaths(ctx, owner, d.Hostname)
	next, longest := owner.svc.Name, 0
	for _, p := range paths {
		if strings.HasPrefix(path, p.Path+"/") && len(p.Path) > longest {
			next, longest = p.Service, len(p.Path)
		}
	}
	c.audit(ctx, a, "domain.path_remove", &ss.project, &ss.env, ss.String(), fmt.Sprintf("removed %s%s, which goes to %s now", d.Hostname, path, next))
	return err
}

// forwardPath has the servers that forward a domain's service since it
// moved away forward one that gets a path of the domain too.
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
		if err := q.CreateServerForward(ctx, store.CreateServerForwardParams{ServerID: f.ServerID, HostPort: port, ServiceID: serviceID, MoveID: f.MoveID, CreatedAt: now()}); err != nil {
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
		return svcScope{}, store.Domain{}, notFound("%s is not a domain in Dock; add it to the service that gets everything else on it first", host)
	case err != nil:
		return svcScope{}, store.Domain{}, err
	case of.EnvironmentID != ss.env.ID:
		return svcScope{}, store.Domain{}, invalid("%s isn't a domain of %s; a path goes to a service in the environment of its domain", host, ss.envScope)
	case of.RedirectTo != "":
		return svcScope{}, store.Domain{}, invalid("%s redirects to %s, so it has no paths; add the path to %s", host, of.RedirectTo, of.RedirectTo)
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
// returns them.
func (c *Core) publishPaths(ctx context.Context, owner svcScope, hostname string) ([]apitypes.DomainPath, error) {
	doms, err := c.domainsOf(ctx, owner)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(doms, func(d apitypes.Domain) bool { return d.Hostname == hostname })
	if i < 0 {
		return nil, nil
	}
	c.publish(owner, apitypes.Event{Type: apitypes.EventDomain, Domain: &doms[i]})
	return doms[i].Paths, nil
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
		address := r.Hostname + r.Path
		if _, ok := live[address]; !ok || inFile[address] || !planned[r.ServiceName] {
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
