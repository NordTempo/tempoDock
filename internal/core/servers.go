package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/core/builders"
	"github.com/NordTempo/tempoDock/internal/hostnames"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/registry"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/update"
	"github.com/NordTempo/tempoDock/internal/version"
)

// ListServers returns every server with its link status, facts,
// placement settings, load and latest resource sample (from memory),
// those still joining too (an unused join token, listed with ID 0).
// Operators only: servers are the platform's (seesServers), and org
// members get their environment's server status on the environment.
func (c *Core) ListServers(ctx context.Context, a Actor) ([]apitypes.Server, error) {
	if err := a.requirePlatform(PlatformView, "listing servers"); err != nil {
		return nil, err
	}
	return c.listServers(ctx, true)
}

func (c *Core) listServers(ctx context.Context, usage bool) ([]apitypes.Server, error) {
	rows, err := c.store.ListServerLoads(ctx, int64(c.cfg.Defaults.MemoryMB))
	if err != nil {
		return nil, err
	}
	pending, err := c.store.ListPendingJoinTokens(ctx, now())
	if err != nil {
		return nil, err
	}
	tunnels, err := c.serverTunnels(ctx)
	if err != nil {
		return nil, err
	}
	drains, err := c.drainProgress(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.Server, 0, len(rows)+len(pending))
	for _, r := range rows {
		s := c.toServer(r, usage, tunnels)
		s.Drain = drains[s.ID]
		out = append(out, s)
	}

	for _, t := range pending {
		i := slices.IndexFunc(out, func(s apitypes.Server) bool { return s.Name == t.ServerName })
		switch {
		case i < 0:
			out = append(out, joiningServer(t))
		case out[i].Status == apitypes.ServerRevoked || out[i].Status == apitypes.ServerJoining:

			out[i].Status, out[i].JoinExpiresAt = apitypes.ServerJoining, &t.ExpiresAt
		}
	}
	return out, nil
}

func joiningServer(t store.JoinToken) apitypes.Server {
	return apitypes.Server{
		Name: t.ServerName, Status: apitypes.ServerJoining, JoinExpiresAt: &t.ExpiresAt, Builder: t.Builder,
		BuildsProduction: t.AcceptsProduction, BuildsNonProduction: true,
		ScansProduction: t.AcceptsProduction, ScansNonProduction: true,
		AcceptsProduction: t.AcceptsProduction, AcceptsNonProduction: t.AcceptsNonProduction, AllOrgs: true,
		Ingress: apitypes.IngressDirect, PublicIPs: []string{},
	}
}

func (c *Core) serverByID(ctx context.Context, id int64) (apitypes.Server, bool, error) {
	all, err := c.listServers(ctx, false)
	if err != nil {
		return apitypes.Server{}, false, err
	}
	for _, s := range all {
		if s.ID == id {
			return s, true, nil
		}
	}
	return apitypes.Server{}, false, nil
}

// GetServer returns one server with its latest resource sample, what is
// placed on it and its services with their usage. A joining server has
// nothing placed yet.
func (c *Core) GetServer(ctx context.Context, a Actor, name string) (apitypes.ServerDetail, error) {
	if err := a.requirePlatform(ServersManage, "managing servers"); err != nil {
		return apitypes.ServerDetail{}, err
	}
	all, err := c.listServers(ctx, true)
	if err != nil {
		return apitypes.ServerDetail{}, err
	}
	i := slices.IndexFunc(all, func(s apitypes.Server) bool { return s.Name == name })
	if i < 0 {
		return apitypes.ServerDetail{}, notFound("server %q not found", name)
	}
	d := apitypes.ServerDetail{Server: all[i], Placements: []apitypes.ServerPlacement{}, Services: []apitypes.ServerService{}}
	srv := all[i]
	if srv.ID == 0 {
		return d, nil
	}
	if d.Server.Tunnel != nil && d.Server.Tunnel.Status == apitypes.TunnelReady {

		d.Server.Tunnel.Connectors = c.tunnelConnectors(ctx, srv.ID)
	}
	if d.Services, err = c.serverServices(ctx, srv.ID, serverLink{name: srv.Name, status: srv.Status, updating: c.updates.Updating(srv.ID)}); err != nil {
		return d, err
	}
	pls, err := c.store.ListServerPlacements(ctx, srv.ID)
	if err != nil {
		return d, err
	}
	envs, err := c.store.ListServerEnvironments(ctx, srv.ID)
	if err != nil {
		return d, err
	}
	for _, pl := range pls {
		sp := apitypes.ServerPlacement{
			Project: pl.ProjectName, Kind: apitypes.EnvironmentKind(pl.ProjectPlacement.Kind),
			Pinned: pl.ProjectPlacement.Pinned, Environments: []string{},
		}
		for _, e := range envs {
			if e.ProjectID == pl.ProjectPlacement.ProjectID && e.Kind == pl.ProjectPlacement.Kind {
				sp.Environments = append(sp.Environments, e.Name)
			}
		}
		d.Placements = append(d.Placements, sp)
	}
	return d, nil
}

func (c *Core) serverServices(ctx context.Context, serverID int64, link serverLink) ([]apitypes.ServerService, error) {
	rows, err := c.store.ListServerServices(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.ServerService, len(rows))
	for i, r := range rows {
		s := apitypes.ServerService{
			Project: r.ProjectName, Environment: r.EnvironmentName, Name: r.Name,
			ActiveRelease: r.ActiveRelease, Status: link.mark(c.getStatus(r.ID)), EffectiveLimits: c.limitsOf(r.MemoryMb, r.Cpus),
		}
		if r.ActiveRelease != nil {
			if u, ok := c.stats.serviceUsage(r.ID); ok {
				s.Usage = &u
			}
		}
		out[i] = s
	}
	memory := func(s apitypes.ServerService) int64 {
		if s.Usage == nil {
			return -1
		}
		return s.Usage.MemoryBytes
	}
	slices.SortStableFunc(out, func(a, b apitypes.ServerService) int { return cmp.Compare(memory(b), memory(a)) })
	return out, nil
}

// UpdateServer renames a server, or changes which environment kinds it
// accepts, whether it takes new placements, whether it builds (and for
// which kinds, apart from what it accepts), which kinds' images it scans
// (apart from what it builds) and its base domain. Environments already
// there stay; existing generated domains keep their hostnames. It also
// says which organizations may use the server. A rename changes only the name: everything refers to a
// server by ID. The local server's builder setting follows [buildkit]
// enabled on every start, and its base domain falls back to the config's
// base_domain while unset.
func (c *Core) UpdateServer(ctx context.Context, a Actor, name string, req apitypes.UpdateServerRequest) (apitypes.Server, error) {
	if err := a.requirePlatform(ServersManage, "managing servers"); err != nil {
		return apitypes.Server{}, err
	}
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return apitypes.Server{}, err
	}
	for {
		out, err := c.updateServer(ctx, a, srv, req)
		if !errors.Is(err, errServerChanged) {
			return out, err
		}
		// By ID: the name can belong to another server by now.
		if srv, err = c.store.GetServer(ctx, srv.ID); store.IsNotFound(err) {
			return apitypes.Server{}, notFound("server %q was removed meanwhile", name)
		} else if err != nil {
			return apitypes.Server{}, err
		}
	}
}

// errServerChanged is a server whose settings changed while an update of
// it was worked out from them.
var errServerChanged = errors.New("the server's settings changed meanwhile")

func serverSettings(srv store.Server) store.UpdateServerSettingsParams {
	return store.UpdateServerSettingsParams{
		BaseDomain: srv.BaseDomain, Builder: srv.Builder, ThroughTunnel: srv.ThroughTunnel,
		BuildsProduction: srv.BuildsProduction, BuildsNonProduction: srv.BuildsNonProduction,
		BuildsPreviews:  srv.BuildsPreviews,
		ScansProduction: srv.ScansProduction, ScansNonProduction: srv.ScansNonProduction,
		ParallelBuilds: srv.ParallelBuilds, Shell: srv.Shell, ID: srv.ID,
	}
}

func serverPlacement(srv store.Server) store.UpdateServerPlacementParams {
	return store.UpdateServerPlacementParams{
		AcceptsProduction: srv.AcceptsProduction, AcceptsNonProduction: srv.AcceptsNonProduction,
		DisabledForPlacement: srv.DisabledForPlacement, ID: srv.ID,
	}
}

func (c *Core) updateServer(ctx context.Context, a Actor, srv store.Server, req apitypes.UpdateServerRequest) (apitypes.Server, error) {
	rename := req.Name != nil && *req.Name != srv.Name
	if rename {
		if err := validName("server", *req.Name); err != nil {
			return apitypes.Server{}, err
		}
	}
	settings, params := serverSettings(srv), serverPlacement(srv)
	if req.BaseDomain != nil {
		base := strings.TrimPrefix(strings.TrimSpace(*req.BaseDomain), "*.")
		if base != "" {
			var err error
			if base, err = hostnames.Normalize(base); err != nil {
				return apitypes.Server{}, err
			}
		}
		settings.BaseDomain = base
	}
	var changes []string
	set := func(field *bool, to *bool, on, off string) {
		if to == nil || *to == *field {
			return
		}
		*field = *to
		if *to {
			changes = append(changes, on)
		} else {
			changes = append(changes, off)
		}
	}
	set(&params.AcceptsProduction, req.AcceptsProduction, "accepts production", "no longer accepts production")
	set(&params.AcceptsNonProduction, req.AcceptsNonProduction, "accepts non-production", "no longer accepts non-production")
	set(&params.DisabledForPlacement, req.DisabledForPlacement, "disabled for new placements", "enabled for new placements")
	placement := len(changes) > 0
	set(&settings.Builder, req.Builder, "builds", "no longer builds")
	set(&settings.BuildsProduction, req.BuildsProduction, "builds production", "no longer builds production")
	set(&settings.BuildsNonProduction, req.BuildsNonProduction, "builds non-production", "no longer builds non-production")
	// --builds predates previews as a kind of their own (ADR 0113): they
	// follow non-production here.
	set(&settings.BuildsPreviews, req.BuildsNonProduction, "builds previews", "no longer builds previews")
	if settings.Builder && !settings.BuildsProduction && !settings.BuildsNonProduction && !settings.BuildsPreviews {
		return apitypes.Server{}, invalid("a builder builds production, non-production or previews; to build nothing here, turn it off with `dock builder remove %s`", srv.Name)
	}
	set(&settings.ScansProduction, req.ScansProduction, "scans production", "no longer scans production")
	set(&settings.ScansNonProduction, req.ScansNonProduction, "scans non-production", "no longer scans non-production")
	set(&settings.Shell, req.Shell, "lets operators open a root shell", "no longer lets operators open a root shell")
	if !settings.Builder && (deref(req.ScansProduction) || deref(req.ScansNonProduction)) {
		return apitypes.Server{}, invalid("only builders scan images (they have the network the vulnerability database downloads through); make %s one with `dock server update %s --builder`", srv.Name, srv.Name)
	}
	if n := req.ParallelBuilds; n != nil && int64(*n) != settings.ParallelBuilds {
		if *n < 1 || *n > builders.MaxParallel {
			return apitypes.Server{}, invalid("parallel builds go from 1 to %d; they share the builder's memory, so raise its memory with them", builders.MaxParallel)
		}
		if v, old := c.builders.TooOldToParallel(srv); old && *n > 1 {
			return apitypes.Server{}, invalid("server %s runs dock %s, which builds one at a time; upgrade dock on it first", srv.Name, v)
		}
		settings.ParallelBuilds = int64(*n)
		changes = append(changes, fmt.Sprintf("runs %d builds at once", *n))
	}
	orgs := deref(req.Orgs)
	switch {
	case req.Orgs != nil && deref(req.AllOrgs):
		return apitypes.Server{}, invalid("a server is open to every organization or limited to some, not both")
	case req.Orgs == nil && req.AllOrgs != nil && !*req.AllOrgs:
		return apitypes.Server{}, invalid("name the organizations that may use server %s", srv.Name)
	case deref(req.AllOrgs):
		changes = append(changes, "open to every organization")
	case req.Orgs != nil && len(orgs) == 0:
		changes = append(changes, "closed to every organization")
	case req.Orgs != nil:
		changes = append(changes, "only for "+strings.Join(orgs, ", "))
	}
	if settings.BaseDomain != srv.BaseDomain {
		changes = append(changes, fmt.Sprintf("base domain %q", settings.BaseDomain))
	}
	if req.Tunnel != nil && !*req.Tunnel {
		if err := c.checkThroughTunnel(ctx, srv, false); err != nil {
			return apitypes.Server{}, err
		}
	}
	if req.Tunnel != nil && c.installedIngress(srv).mode == apitypes.IngressDirect {
		set(&settings.ThroughTunnel, req.Tunnel, "goes through its Cloudflare tunnel",
			"no longer sends new generated hostnames through its Cloudflare tunnel (ones with records stay there)")
	}

	next := srv
	next.BaseDomain, next.ThroughTunnel = settings.BaseDomain, settings.ThroughTunnel
	baseChanged := settings.BaseDomain != srv.BaseDomain
	routeGenerated := next.ThroughTunnel && (req.Tunnel != nil || baseChanged)
	if routeGenerated {
		if err := c.checkThroughTunnel(ctx, next, true); err != nil {
			return apitypes.Server{}, err
		}
	}
	if len(changes) > 0 || rename {
		err := c.store.Tx(ctx, func(q *store.Queries) error {
			current, err := q.GetServer(ctx, srv.ID)
			if store.IsNotFound(err) {
				return errServerChanged
			}
			if err != nil {
				return err
			}
			if serverSettings(current) != serverSettings(srv) || serverPlacement(current) != serverPlacement(srv) {
				return errServerChanged
			}
			if rename {
				if err := renameServer(ctx, q, srv, *req.Name); err != nil {
					return err
				}
			}
			if req.Orgs != nil || deref(req.AllOrgs) {
				if err := setServerOrgs(ctx, q, srv.ID, req.Orgs == nil, orgs); err != nil {
					return err
				}
			}
			if placement {
				if _, err := q.UpdateServerPlacement(ctx, params); err != nil {
					return err
				}
			}
			_, err = q.UpdateServerSettings(ctx, settings)
			return err
		})
		if err != nil {
			return apitypes.Server{}, err
		}
		if rename {
			c.audit(ctx, a.platform(), "server.rename", nil, nil, "server "+*req.Name, fmt.Sprintf("renamed server %s to %s", srv.Name, *req.Name))
			if srv.Local {
				c.localNow.Store(req.Name)
			}
			if c.nodes != nil {
				c.nodes.Rename(srv.ID, *req.Name)
			}
			srv.Name = *req.Name
		}
		if len(changes) > 0 {
			c.audit(ctx, a.platform(), "server.update", nil, nil, "server "+srv.Name, fmt.Sprintf("server %s %s", srv.Name, strings.Join(changes, ", ")))
		}
		c.publishServer(ctx, srv.ID)
		if srv.Shell && !settings.Shell {
			c.hostShells.end(srv.ID)
		}
		if baseChanged && c.online(srv.ID) {
			// Its routes carry the new base domain's wildcard, if it has
			// one, and no longer the old one's (ADR 0090).
			if err := c.applyRoutes(ctx, srv.ID); err != nil {
				c.log.Warn("apply routes for a new base domain", "server", srv.Name, "err", err)
			}
		}
		if settings.BaseDomain != srv.BaseDomain {
			c.kickWildcards()
		}
		after := srv
		after.Builder, after.ScansProduction, after.ScansNonProduction = settings.Builder, settings.ScansProduction, settings.ScansNonProduction
		c.builders.Changed(ctx, srv, after)
		if srv.Local && settings.BaseDomain != srv.BaseDomain {
			c.publicSitesChanged(ctx)
			c.statusPagesChanged(ctx)
		}
	}
	if routeGenerated {

		if _, err := c.routeGeneratedDomains(ctx, next); err != nil {
			return apitypes.Server{}, err
		}
		if srv.Local {
			c.syncStatusRecords()
		}
	}
	return c.serverDetail(ctx, srv.ID)
}

func renameServer(ctx context.Context, q *store.Queries, srv store.Server, to string) error {
	pending, err := q.ListPendingJoinTokens(ctx, now())
	if err != nil {
		return err
	}
	for _, t := range pending {
		switch t.ServerName {
		case to:
			return conflict("server %s is joining; pick another name, or remove it with `dock server remove %s` first", to, to)
		case srv.Name:
			return conflict("server %s has a join token waiting to re-join it; rename it once it has joined", srv.Name)
		}
	}
	if _, err := q.RenameServer(ctx, store.RenameServerParams{Name: to, ID: srv.ID}); store.IsUnique(err) {
		return conflict("server %s already exists; pick another name", to)
	} else if err != nil {
		return err
	}
	return q.RenameServerTunnel(ctx, store.RenameServerTunnelParams{Name: to, ServerID: &srv.ID})
}

func (c *Core) serverDetail(ctx context.Context, id int64) (apitypes.Server, error) {
	rows, err := c.store.ListServerLoads(ctx, int64(c.cfg.Defaults.MemoryMB))
	if err != nil {
		return apitypes.Server{}, err
	}
	tunnels, err := c.serverTunnels(ctx)
	if err != nil {
		return apitypes.Server{}, err
	}
	drains, err := c.drainProgress(ctx)
	if err != nil {
		return apitypes.Server{}, err
	}
	for _, r := range rows {
		if r.Server.ID == id {
			s := c.toServer(r, true, tunnels)
			s.Drain = drains[id]
			return s, nil
		}
	}
	return apitypes.Server{}, notFound("server %d not found", id)
}

// AddServer starts adding a server (`dock server add`): it mints a
// one-time join token for it, valid for remote.JoinTokenTTL, and returns
// the token (shown only this once) and the install command to run on the
// new server. The server shows as joining until it joins. A revoked
// server joins again under its name and keeps its environments. With
// Tunnel, it installs in tunnel mode and Dock creates its Cloudflare
// tunnel once it joins (ADR 0036). Admin only.
func (c *Core) AddServer(ctx context.Context, a Actor, req apitypes.AddServerRequest) (apitypes.AddedServer, error) {
	if err := a.requirePlatform(ServersManage, "adding a server"); err != nil {
		return apitypes.AddedServer{}, err
	}
	if err := validName("server", req.Name); err != nil {
		return apitypes.AddedServer{}, err
	}
	if c.nodes == nil {
		return apitypes.AddedServer{}, invalid("this control plane doesn't accept other servers; set [node] listen in its config.toml (e.g. its Tailscale IP and port 7443) and restart dock")
	}
	if srv, err := c.store.GetServerByName(ctx, req.Name); err == nil && srv.RevokedAt == nil {
		return apitypes.AddedServer{}, conflict("server %s already exists; pick another name, or revoke it first to join it again", req.Name)
	} else if err != nil && !store.IsNotFound(err) {
		return apitypes.AddedServer{}, err
	}
	var cloudflareID *int64
	if req.Tunnel {
		conn, err := c.pickCloudflare(ctx, req.Cloudflare)
		if err != nil {
			return apitypes.AddedServer{}, err
		}
		cloudflareID = &conn.ID
	}
	tok, err := c.nodes.MintJoinToken()
	if err != nil {
		return apitypes.AddedServer{}, invalid("%v", err)
	}
	t := now()
	row, err := c.store.CreateJoinToken(ctx, store.CreateJoinTokenParams{
		Hash: tok.SecretHash(), ServerName: req.Name, AcceptsProduction: req.AcceptsProduction,
		AcceptsNonProduction: req.AcceptsNonProduction, Builder: req.Builder, CloudflareID: cloudflareID, CreatedBy: a.Name,
		CreatedAt: t, ExpiresAt: t.Add(remote.JoinTokenTTL),
	})
	if err != nil {
		return apitypes.AddedServer{}, err
	}
	c.audit(ctx, a.platform(), "server.add", nil, nil, "server "+req.Name, fmt.Sprintf("created a join token for server %s, valid until %s", req.Name, row.ExpiresAt.Format(time.RFC3339)))
	srv := joiningServer(row)
	if existing, ok, err := c.serverByName(ctx, req.Name); err == nil && ok {
		srv = existing
	}
	c.bus.publish(busEvent{ev: apitypes.Event{Type: apitypes.EventServer, Server: &srv}})
	token := tok.String()
	ingress := ""
	if req.Tunnel {
		// Dock creates the tunnel once the server joins (ADR 0036).
		ingress = "INGRESS=cloudflare_tunnel "
	}
	return apitypes.AddedServer{
		Server: srv, Token: token, ExpiresAt: row.ExpiresAt, Addrs: tok.Addrs,
		Command: nodeInstallCommand(token, ingress, version.Version),
	}, nil
}

func nodeInstallCommand(token, ingress, running string) string {
	pin := ""
	if update.IsRelease(running) {
		pin = "DOCK_VERSION=" + running + " "
	}
	return "export NODE_JOIN_TOKEN=" + token + " && curl -fsSL https://dock.nordtempo.com/install.sh | sudo --preserve-env=NODE_JOIN_TOKEN " + pin + ingress + "bash -s -- --yes"
}

func (c *Core) cancelJoins(ctx context.Context, name string) (int, error) {
	pending, err := c.store.ListPendingJoinTokens(ctx, now())
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range pending {
		if t.ServerName == name {
			if _, err := c.store.DeleteJoinToken(ctx, t.ID); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

func (c *Core) serverByName(ctx context.Context, name string) (apitypes.Server, bool, error) {
	all, err := c.listServers(ctx, false)
	if err != nil {
		return apitypes.Server{}, false, err
	}
	i := slices.IndexFunc(all, func(s apitypes.Server) bool { return s.Name == name })
	if i < 0 {
		return apitypes.Server{}, false, nil
	}
	return all[i], true, nil
}

func (c *Core) remoteServer(ctx context.Context, name, action string) (store.Server, error) {
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return srv, err
	}
	if srv.Local {
		return srv, invalid("server %s runs the control plane; %s only applies to other servers", srv.Name, action)
	}
	return srv, nil
}

// RevokeServer forgets a remote server's key and drops its connection:
// it can't connect again until it re-joins with a new token (AddServer
// under the same name). Its environments stay placed there, and their
// apps keep running on that machine. Operators only.
func (c *Core) RevokeServer(ctx context.Context, a Actor, name string) (apitypes.Server, error) {
	if err := a.requirePlatform(ServersManage, "revoking a server"); err != nil {
		return apitypes.Server{}, err
	}
	srv, err := c.remoteServer(ctx, name, "revoking")
	if err != nil {
		return apitypes.Server{}, err
	}
	if srv.RevokedAt == nil {

		c.setRevoked(srv.ID, true)
		t := now()
		if _, err := c.store.RevokeServer(ctx, store.RevokeServerParams{Now: &t, ID: srv.ID}); err != nil {
			c.setRevoked(srv.ID, false)
			return apitypes.Server{}, err
		}
		if c.nodes != nil {
			c.nodes.Disconnect(srv.ID)
		}
		c.audit(ctx, a.platform(), "server.revoke", nil, nil, "server "+srv.Name, fmt.Sprintf("revoked server %s; its apps keep running there until it joins again", srv.Name))
		c.publishServer(ctx, srv.ID)
	}
	return c.serverDetail(ctx, srv.ID)
}

// RotateServerKey has an online remote server switch to a new link key
// (ADR 0014 section 2); it reconnects with it at once. Operators only.
func (c *Core) RotateServerKey(ctx context.Context, a Actor, name string) (apitypes.Server, error) {
	if err := a.requirePlatform(ServersManage, "rotating a server's key"); err != nil {
		return apitypes.Server{}, err
	}
	srv, err := c.remoteServer(ctx, name, "rotating keys")
	if err != nil {
		return apitypes.Server{}, err
	}
	if _, err := c.runtimeFor(srv.ID); err != nil {
		return apitypes.Server{}, err
	}
	fp, err := c.nodes.RotateKey(ctx, srv.ID)
	if err != nil {
		return apitypes.Server{}, c.nodeErr(srv.ID, err)
	}
	c.audit(ctx, a.platform(), "server.rotate_key", nil, nil, "server "+srv.Name, fmt.Sprintf("server %s switches to key %s", srv.Name, fp))
	return c.serverDetail(ctx, srv.ID)
}

// RemoveServer removes a remote server no live project has environments
// on, or cancels the join tokens of a server that hasn't joined yet. Its
// project pins go with it, and archived projects' environments move to
// the local server (nothing of theirs runs; containers an unreachable
// server still had are left to it). Dock deletes the Cloudflare tunnel it
// made for the server. Operators only.
func (c *Core) RemoveServer(ctx context.Context, a Actor, name string) error {
	if err := a.requirePlatform(ServersManage, "removing a server"); err != nil {
		return err
	}
	srv, err := c.loadServer(ctx, name)
	if CodeOf(err) == apitypes.CodeNotFound {
		cancelled, err := c.cancelJoins(ctx, name)
		if err != nil {
			return err
		}
		if cancelled == 0 {
			return notFound("server %q not found", name)
		}
		c.audit(ctx, a.platform(), "server.remove", nil, nil, "server "+name, fmt.Sprintf("cancelled the join of server %s", name))
		c.bus.publish(busEvent{ev: apitypes.Event{Type: apitypes.EventServer, Server: &apitypes.Server{Name: name, Status: apitypes.ServerJoining}, Message: "removed"}})
		return nil
	}
	if err != nil {
		return err
	}
	if srv.Local {
		return invalid("server %s runs the control plane and can't be removed", srv.Name)
	}
	if st, err := c.store.GetAnalyticsSettings(ctx); err == nil && st.ServerID != nil && *st.ServerID == srv.ID {
		return conflict("server %s runs the analytics store; move it first with `dock analytics server <another server>`", srv.Name)
	}
	if open, err := c.store.ListOpenEnvironmentMoves(ctx); err != nil {
		return err
	} else if slices.ContainsFunc(open, func(m store.EnvironmentMove) bool { return m.FromServerID == srv.ID || m.ToServerID == srv.ID }) {
		return conflict("an environment is moving to or from server %s; remove it once the move ended", srv.Name)
	}
	if d, err := c.store.GetOpenServerDrain(ctx, srv.ID); err == nil && d.Status == string(apitypes.DrainRunning) {
		return conflict("server %s is draining; remove it once the drain ended (`dock server drain %s --status`)", srv.Name, srv.Name)
	}

	forwarded, err := c.store.ListServerForwards(ctx, srv.ID)
	if err != nil {
		return err
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		// Dock deletes the tunnel it made for it (ADR 0036); the row
		// outlives the server until then. Its domains went with their
		// archived services.
		if err := q.SetCloudflareTunnelAbsent(ctx, store.SetCloudflareTunnelAbsentParams{UpdatedAt: now(), ServerID: &srv.ID}); err != nil {
			return err
		}
		if err := q.DeleteServerPlacements(ctx, srv.ID); err != nil {
			return err
		}
		if err := q.ClearArchivedHostPorts(ctx, srv.ID); err != nil {
			return err
		}
		if err := q.MoveArchivedEnvironments(ctx, store.MoveArchivedEnvironmentsParams{LocalServerID: c.localID, ServerID: srv.ID}); err != nil {
			return err
		}
		// Its forwards end with it, and the history that names it goes:
		// drains, moves to and from it, and snapshots whose files were
		// on it (ADR 0063). The audit log keeps the record.
		if err := q.DeleteServerForwards(ctx, srv.ID); err != nil {
			return err
		}
		if err := q.DeleteServerDrainItems(ctx, srv.ID); err != nil {
			return err
		}
		if err := q.UnlinkServerMovesFromDrains(ctx, srv.ID); err != nil {
			return err
		}
		if err := q.DeleteServerMoveServices(ctx, srv.ID); err != nil {
			return err
		}
		if err := q.DeleteServerMoves(ctx, srv.ID); err != nil {
			return err
		}
		if err := q.DeleteServerDrains(ctx, srv.ID); err != nil {
			return err
		}
		if err := q.DeleteServerSnapshots(ctx, srv.ID); err != nil {
			return err
		}
		removed, err := q.DeleteServer(ctx, srv.ID)
		if err == nil && removed == 0 {
			return conflict("server %s still has environments; archive their projects first; `dock server show %s` lists them", srv.Name, srv.Name)
		}
		return err
	})
	if err != nil {
		return err
	}
	c.closeForwards(srv.ID)
	for _, f := range forwarded {
		svc, err := c.store.GetService(ctx, f.ServiceID)
		if err != nil {
			c.log.Warn("prune generated domains of a removed server", "service", f.ServiceID, "err", err)
			continue
		}
		es, err := c.envByID(ctx, svc.EnvironmentID)
		if err == nil {
			_, err = c.pruneGeneratedDomains(ctx, es, svc)
		}
		if err != nil {
			c.log.Warn("prune generated domains of a removed server", "service", f.ServiceID, "err", err)
		}
	}
	if _, err := c.cancelJoins(ctx, name); err != nil {
		c.log.Warn("cancel join tokens of removed server", "server", name, "err", err)
	}
	if rt := c.connected(srv.ID); rt != nil && c.managedTunnel(srv.ID) != "" {

		if err := rt.EnsureTunnel(ctx, nil); err != nil {
			c.log.Warn("stop the Cloudflare tunnel of a removed server", "server", name, "err", err)
		}
	}
	c.kickCloudflare()
	c.dnsConns.Kick()
	c.kickWildcards()
	if c.nodes != nil {
		c.nodes.Disconnect(srv.ID)
	}
	c.setManagedTunnel(srv.ID, "")
	c.forgetServer(srv.ID)
	c.hostShells.end(srv.ID)
	c.audit(ctx, a.platform(), "server.remove", nil, nil, "server "+srv.Name, "removed server "+srv.Name)
	gone := apitypes.Server{ID: srv.ID, Name: srv.Name}
	c.bus.publish(busEvent{ev: apitypes.Event{Type: apitypes.EventServer, Server: &gone, Message: "removed"}})
	return nil
}

func (c *Core) toServer(r store.ListServerLoadsRow, usage bool, tunnels map[int64]apitypes.ServerTunnel) apitypes.Server {
	s := r.Server
	ing := c.ingressOf(s)
	out := apitypes.Server{
		ID: s.ID, Name: s.Name, Builder: s.Builder, Local: s.Local, Status: c.serverStatus(s), Version: s.Version,
		LastSeenAt: s.LastSeenAt, ConnectedAt: s.ConnectedAt, DisconnectReason: s.DisconnectReason, RevokedAt: s.RevokedAt,
		KeyFingerprint: deref(s.KeyFingerprint), Ingress: ing.mode, PublicIPs: ing.publicIPs, TunnelHostname: ing.tunnel,
		DockerVersion: s.DockerVersion, BaseDomain: ing.baseDomain,
		AcceptsProduction: s.AcceptsProduction, AcceptsNonProduction: s.AcceptsNonProduction,
		BuildsProduction: s.BuildsProduction, BuildsNonProduction: s.BuildsNonProduction, BuildsPreviews: s.BuildsPreviews,
		ScansProduction: s.ScansProduction, ScansNonProduction: s.ScansNonProduction, ParallelBuilds: int(s.ParallelBuilds), Shell: s.Shell,
		DisabledForPlacement: s.DisabledForPlacement, AllOrgs: s.AllOrgs, Orgs: orgSlugs(r.Orgs), MemoryBytes: s.MemoryBytes, RunningServices: int(r.RunningServices), RunningLimitBytes: r.RunningLimitsMb << 20,
		Projects: int(r.Projects), Environments: int(r.Environments), ThroughTunnel: ing.listener,
	}
	if usage && out.Status == apitypes.ServerOnline {
		if u, ok := c.stats.serverUsage(s.ID); ok {
			out.Usage = &u
		}
	}
	if t, ok := tunnels[s.ID]; ok {
		out.Tunnel = &t
	}
	out.TunnelPort = c.tunnelPort(s)
	if !s.Local && c.nodes != nil && (out.Status == apitypes.ServerOnline || out.Status == apitypes.ServerIncompatible) {
		out.LinkVia = string(c.nodes.State(s.ID).Via)
	}
	return out
}

func orgSlugs(joined string) []string {
	if joined == "" {
		return nil
	}
	return slices.Sorted(strings.SplitSeq(joined, ","))
}

func (c *Core) serverStatus(s store.Server) apitypes.ServerStatus {
	switch {
	case s.Local:
		return apitypes.ServerOnline
	case s.RevokedAt != nil:
		return apitypes.ServerRevoked
	case c.nodes == nil:
		return apitypes.ServerOffline
	}
	switch c.nodes.State(s.ID).Status {
	case remote.StatusOnline:
		return apitypes.ServerOnline
	case remote.StatusIncompatible:
		return apitypes.ServerIncompatible
	default:
		return apitypes.ServerOffline
	}
}

// serverIngress is how the public reaches a server (ADR 0013 and 0014
// section 6).
type serverIngress struct {
	mode       apitypes.Ingress
	publicIPs  []string
	tunnel     string
	baseDomain string

	plainHTTP bool

	listener bool
}

func (i serverIngress) scheme() string {
	if i.plainHTTP {
		return "http://"
	}
	return "https://"
}

func (c *Core) ingressOf(s store.Server) serverIngress {
	ing := c.installedIngress(s)
	if s.ThroughTunnel && ing.mode == apitypes.IngressDirect && c.managedTunnel(s.ID) != "" {
		ing.mode, ing.listener, ing.publicIPs, ing.plainHTTP = apitypes.IngressCloudflareTunnel, true, []string{}, false
	}
	return ing
}

func (c *Core) installedIngress(s store.Server) serverIngress {
	ing := serverIngress{mode: apitypes.Ingress(s.Ingress), tunnel: s.TunnelHostname, baseDomain: s.BaseDomain, publicIPs: []string{}}
	_ = json.Unmarshal([]byte(s.PublicIps), &ing.publicIPs)
	if t := c.managedTunnel(s.ID); t != "" {
		ing.tunnel = t // the tunnel Dock runs for it (ADR 0036)
	}
	if !s.Local {
		ing.plainHTTP = ing.mode == apitypes.IngressDirect && s.PlainHttp
		return ing
	}
	ing.mode = apitypes.Ingress(c.cfg.Ingress.Mode)
	if ing.mode == "" {
		ing.mode = apitypes.IngressDirect
	}
	if t := strings.ToLower(c.cfg.Ingress.TunnelHostname); ing.tunnel == "" && ing.mode == apitypes.IngressCloudflareTunnel && config.ValidTunnelHostname(t) {
		ing.tunnel = t
	}
	if ing.baseDomain == "" {
		ing.baseDomain = strings.TrimPrefix(c.cfg.BaseDomain, "*.")
	}
	if len(ing.publicIPs) == 0 && c.cfg.PublicIP != "" && ing.mode == apitypes.IngressDirect {
		ing.publicIPs = []string{c.cfg.PublicIP}
	}
	ing.plainHTTP = ing.mode == apitypes.IngressDirect && c.cfg.Caddy.DisableTLS
	return ing
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func (c *Core) checkThroughTunnel(ctx context.Context, srv store.Server, on bool) error {
	if c.installedIngress(srv).mode == apitypes.IngressCloudflareTunnel {
		if on {
			return nil
		}
		return invalid("server %s was installed in tunnel mode and has no public IP to serve on; re-run install.sh on it with INGRESS=direct", srv.Name)
	}
	if !on {
		return nil
	}
	t, err := c.store.GetCloudflareTunnelByServer(ctx, &srv.ID)
	switch {
	case store.IsNotFound(err) || err == nil && t.Want == cfAbsent:
		return invalid("Dock runs no Cloudflare tunnel for server %s; create one with `dock server tunnel create %s` and switch once it is ready", srv.Name, srv.Name)
	case err != nil:
		return err
	case c.managedTunnel(srv.ID) == "":
		return invalid("server %s's tunnel isn't ready yet (%s); switch once it is (`dock server show %s`)", srv.Name, t.Status, srv.Name)
	}
	base := c.installedIngress(srv).baseDomain
	if base == "" {
		return nil
	}
	z, ok := c.zoneFor(0, base)
	if !ok {
		return invalid("%s isn't in a Cloudflare zone of a platform connection, so its generated hostnames couldn't get records to the tunnel; add the zone to the connection's token (`dock cloudflare set --platform`), or change the base domain", base)
	}
	zconn, err := c.store.GetCloudflareConnectionByID(ctx, z.ConnectionID)
	if err != nil {
		return err
	}
	tconn, err := c.store.GetCloudflareConnectionByID(ctx, t.ConnectionID)
	if err != nil {
		return err
	}
	if zconn.AccountID != tconn.AccountID {
		return invalid("server %s's tunnel is in Cloudflare account %s and %s in %s; a hostname can only go through a tunnel in its zone's account", srv.Name, tconn.AccountName, base, zconn.AccountName)
	}
	return nil
}

func (c *Core) routeGeneratedDomains(ctx context.Context, srv store.Server) (bool, error) {
	ing := c.ingressOf(srv)
	if ing.mode != apitypes.IngressCloudflareTunnel || ing.baseDomain == "" {
		return false, nil
	}
	doms, err := c.store.ListUnroutedGeneratedDomains(ctx, srv.ID)
	if err != nil {
		return false, err
	}
	saved := false
	for _, d := range doms {
		if !underBase(d.Hostname, ing.baseDomain) {
			continue
		}
		z, ok := c.zoneFor(0, d.Hostname)
		if !ok {
			continue
		}
		n, err := c.store.SaveCloudflareRecord(ctx, store.SaveCloudflareRecordParams{
			Hostname: d.Hostname, DomainID: &d.ID, ServerID: &srv.ID,
			ConnectionID: z.ConnectionID, ZoneID: z.ZoneID, UpdatedAt: now(),
		})
		if err != nil {
			return saved, err
		}
		saved = saved || n > 0
	}
	if saved {
		c.kickCloudflare()
	}
	return saved, nil
}

// Every container on a server (ADR 2026-12-16-server-containers): one
// list call and one cgroup read on the server per request, so the
// console can poll it while the list is open. CPU is a rate: each read
// is set against the one before it, kept here per server; a container
// without one is sampled again inventoryResample later.

const inventoryResample = 500 * time.Millisecond

// inventoryStale is how long ago a kept sample may have been read to
// rate against, by the control plane's clock.
const inventoryStale = 2 * time.Minute

type inventoryState struct {
	mu   sync.Mutex
	last map[int64]map[string]keptSample
	// forgets counts forget calls, so a read that overlapped one doesn't
	// put a removed server's samples back.
	forgets uint64
}

type keptSample struct {
	stats node.ContainerStats
	at    time.Time
}

// ServerContainers lists every container on a server: services', Dock's
// own and every other, with usage for the running ones. Operators only,
// as the server page is.
func (c *Core) ServerContainers(ctx context.Context, a Actor, name string) (apitypes.ServerContainers, error) {
	srv, err := c.containersServer(ctx, a, name)
	if err != nil {
		return apitypes.ServerContainers{}, err
	}
	return c.readContainers(ctx, a, srv)
}

// inventoryEvery is how often ServerContainersLive reads the list again.
const inventoryEvery = 10 * time.Second

// ServerContainersLive streams ServerContainers' list now and every
// inventoryEvery while the client watches, with the server read again
// each time so a change to its shell shows. A read that fails ends it;
// the first one fails the request.
func (c *Core) ServerContainersLive(ctx context.Context, a Actor, name string) (Stream[apitypes.ServerContainers], error) {
	srv, err := c.containersServer(ctx, a, name)
	if err != nil {
		return nil, err
	}
	return held(c, a, counted(c, a, func(ctx context.Context, ready func(), send func(...apitypes.ServerContainers) error) error {
		tick := time.NewTicker(inventoryEvery)
		defer tick.Stop()
		for first := true; ; first = false {
			cur, err := c.store.GetServer(ctx, srv.ID)
			if err != nil {
				return err
			}
			l, err := c.readContainers(ctx, a, cur)
			if err != nil {
				return err
			}
			if first {
				ready()
			}
			if err := send(l); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return nil
			case <-c.ctx.Done():
				return nil
			case <-tick.C:
			}
		}
	})), nil
}

func (c *Core) containersServer(ctx context.Context, a Actor, name string) (store.Server, error) {
	if err := a.requirePlatform(ServersManage, "managing servers"); err != nil {
		return store.Server{}, err
	}
	return c.loadServer(ctx, name)
}

func (c *Core) readContainers(ctx context.Context, a Actor, srv store.Server) (apitypes.ServerContainers, error) {
	rt := c.connected(srv.ID)
	if rt == nil {
		return apitypes.ServerContainers{}, errf(apitypes.CodeServerOffline, "server %s is offline; its containers can be listed once it is back", srv.Name)
	}
	if err := c.nodeTooOld(srv, remote.AllContainersProtocol, "list every container on it"); err != nil {
		return apitypes.ServerContainers{}, err
	}
	hcs, err := rt.AllContainers(ctx)
	if err != nil {
		return apitypes.ServerContainers{}, c.nodeErr(srv.ID, err)
	}
	rows, err := c.store.ListServerServices(ctx, srv.ID)
	if err != nil {
		return apitypes.ServerContainers{}, err
	}
	services := make(map[string]int, len(rows))
	for i, r := range rows {
		services[strconv.FormatInt(r.ID, 10)] = i
	}
	out := apitypes.ServerContainers{Server: srv.Name, Containers: make([]apitypes.ServerContainer, len(hcs)), ReadAt: now()}
	var running []string
	for i, h := range hcs {
		sc := apitypes.ServerContainer{
			ID: h.ID, Name: h.Name, Image: h.Image, State: h.State, Status: h.Status, CreatedAt: h.Created.UTC(),
			Ports: make([]apitypes.ContainerPort, len(h.Ports)),
		}
		sc.Owner, sc.Role = c.containerOwner(h, srv.Local)
		if j, ok := services[h.Labels.Service]; ok && sc.Owner == apitypes.OwnerService {
			sc.Project, sc.Environment, sc.Service = rows[j].ProjectName, rows[j].EnvironmentName, rows[j].Name
		}
		for k, p := range h.Ports {
			sc.Ports[k] = apitypes.ContainerPort{HostIP: p.IP, HostPort: int(p.Public), ContainerPort: int(p.Private), Protocol: p.Proto}
		}
		if h.State == string(node.StateRunning) {
			running = append(running, h.ID)
		}
		out.Containers[i] = sc
	}
	usage, err := c.inventoryUsage(ctx, srv.ID, rt, running)
	if err != nil {
		c.log.Warn("read container usage", "server", srv.Name, "err", err)
	}
	for i := range out.Containers {
		if u, ok := usage[out.Containers[i].ID]; ok {
			out.Containers[i].Usage = &u
		}
	}
	slices.SortStableFunc(out.Containers, func(a, b apitypes.ServerContainer) int {
		return cmp.Or(cmp.Compare(ownerOrder[a.Owner], ownerOrder[b.Owner]), cmp.Compare(a.Name, b.Name))
	})
	if err := cmp.Or(mayActOnContainers(a, srv), c.nodeTooOld(srv, remote.ControlContainerProtocol, "act on containers Dock doesn't manage")); err != nil {
		out.ActionsBlocked = err.Error()
	} else {
		out.Actions = true
	}
	return out, nil
}

var ownerOrder = map[apitypes.ContainerOwner]int{
	apitypes.OwnerService: 0, apitypes.OwnerDock: 1, apitypes.OwnerAnotherInstall: 2, apitypes.OwnerNone: 3,
}

var roleNames = map[string]string{
	node.RoleBuildKit:    "BuildKit",
	node.RoleAnalytics:   node.MemoryAnalyticsStore,
	node.RoleTraces:      node.MemoryTraceStore,
	node.RoleCloudflared: "cloudflared",
	node.RoleRegistryGC:  "registry",
	node.RoleJob:         "job",
	node.RoleSidecar:     "sidecar",
}

// containerOwner says whose a container is and, for Dock's own, what.
// local is whether it runs on the control plane's server, the only one
// with Dock's registry.
func (c *Core) containerOwner(h node.HostContainer, local bool) (apitypes.ContainerOwner, string) {
	switch {
	case local && !h.Managed && h.Name == registry.ContainerName:
		return apitypes.OwnerDock, "registry"
	case !h.Managed:
		return apitypes.OwnerNone, ""
	case h.Labels.ControlPlane != "" && h.Labels.ControlPlane != c.install:
		return apitypes.OwnerAnotherInstall, ""
	case h.Labels.Service != "" && (h.Role == "" || h.Role == node.RoleSidecar):
		return apitypes.OwnerService, roleNames[h.Role]
	}
	return apitypes.OwnerDock, cmp.Or(roleNames[h.Role], "Dock")
}

// nodeTooOld refuses a server whose dock predates protocol, the one that
// lets Dock do what to it.
func (c *Core) nodeTooOld(srv store.Server, protocol int, what string) error {
	if srv.Local || c.nodes == nil {
		return nil
	}
	if st := c.nodes.State(srv.ID); st.Hello.Protocol < protocol {
		return invalid("server %s runs dock %s; upgrade dock on it to %s", srv.Name, cmp.Or(st.Hello.Version, "of an older version"), what)
	}
	return nil
}

// inventoryUsage samples ids, rated against the server's last read. The
// ones with no sample to rate against (new, or restarted since) are
// sampled once more after inventoryResample. What it read becomes the
// server's last read.
func (c *Core) inventoryUsage(ctx context.Context, serverID int64, rt node.Runtime, ids []string) (map[string]apitypes.ServiceUsage, error) {
	forgets := c.inventory.forgetCount()
	if len(ids) == 0 {
		c.inventory.keep(serverID, nil, forgets)
		return nil, nil
	}
	cur, err := rt.ContainerStats(ctx, ids)
	if err != nil {
		return nil, err
	}
	prev := c.inventory.prev(serverID)
	out := make(map[string]apitypes.ServiceUsage, len(cur))
	first := map[string]node.ContainerStats{}
	for _, s := range cur {
		p, have := prev[s.ID]
		if u, ok := usageBetween(p, s, have); ok {
			out[s.ID] = u
		} else {
			first[s.ID] = s
		}
	}
	if len(first) > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(inventoryResample):
		}
		again, err := rt.ContainerStats(ctx, slices.Collect(maps.Keys(first)))
		if err != nil {
			return nil, err
		}
		for _, s := range again {
			if u, ok := usageBetween(first[s.ID], s, true); ok {
				out[s.ID] = u
			}
		}
		cur = append(cur, again...)
	}
	c.inventory.keep(serverID, cur, forgets)
	return out, nil
}

// prev returns the server's last read, without samples older than
// inventoryStale.
func (s *inventoryState) prev(serverID int64) map[string]node.ContainerStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]node.ContainerStats{}
	for id, k := range s.last[serverID] {
		if time.Since(k.at) < inventoryStale {
			out[id] = k.stats
		}
	}
	return out
}

func (s *inventoryState) forgetCount() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.forgets
}

// forget drops a removed server's samples.
func (s *inventoryState) forget(serverID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgets++
	delete(s.last, serverID)
}

// keep makes cur the server's last read, unless a server was forgotten
// since forgets was read. A kept sample newer than cur's for the same
// container (from a request that overlapped) stays.
func (s *inventoryState) keep(serverID int64, cur []node.ContainerStats, forgets uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.forgets != forgets {
		return
	}
	if s.last == nil {
		s.last = map[int64]map[string]keptSample{}
	}
	if len(cur) == 0 {
		delete(s.last, serverID)
		return
	}
	at := time.Now()
	old := s.last[serverID]
	m := make(map[string]keptSample, len(cur))
	for _, st := range cur {
		k := keptSample{stats: st, at: at}
		if o, ok := old[st.ID]; ok && o.stats.Time.After(k.stats.Time) {
			k = o
		}
		if p, ok := m[st.ID]; ok && p.stats.Time.After(k.stats.Time) {
			k = p
		}
		m[st.ID] = k
	}
	s.last[serverID] = m
}

// Acting on containers Dock doesn't manage: the root shell's rules
// (mayHostShell, the server's switch), audited as server.container.*.

const actionContainers = "managing containers Dock doesn't manage"

const containerStopTimeout = 10 * time.Second

func mayActOnContainers(a Actor, srv store.Server) error {
	if err := mayHostShell(a); err != nil {
		return err
	}
	if !srv.Shell {
		return conflict("the root shell is off; an operator turns it on to act on containers Dock doesn't manage: dock server update %s --shell", srv.Name)
	}
	return nil
}

// ControlServerContainer starts, stops, restarts or removes a container
// Dock doesn't manage on a server, by name or ID: a person holding
// servers.shell, recently confirmed, on a server whose root shell is on.
func (c *Core) ControlServerContainer(ctx context.Context, a Actor, server, container string, action node.ContainerAction) error {
	if err := a.requireRecent(actionContainers); err != nil {
		return err
	}
	srv, rt, h, err := c.foreignContainer(ctx, a, server, container)
	if err != nil {
		return err
	}
	if action == node.ContainerRemove && !slices.Contains(removable, h.State) {
		return conflict("container %s is %s; stop it first", h.Name, h.State)
	}
	if err := rt.ControlContainer(ctx, node.ContainerControl{ID: h.ID, Action: action, Timeout: containerStopTimeout}); err != nil {
		return c.dockerRefused(srv.ID, err)
	}
	audit := containerAudit[action]
	c.audit(ctx, a.platform(), audit.action, nil, nil, "server "+srv.Name,
		fmt.Sprintf("%s container %s (%s) on server %s", audit.verb, h.Name, h.Image, srv.Name))
	return nil
}

// removable are the states Docker removes a container in without force.
var removable = []string{"created", "exited", "dead"}

// dockerRefused says why a server refused an action on a container: it
// went offline, the container is gone (or turned out to be Dock's), or
// Docker's own reason, such as a port already taken.
func (c *Core) dockerRefused(serverID int64, err error) error {
	err = c.nodeErr(serverID, err)
	switch {
	case CodeOf(err) != apitypes.CodeInternal:
		return err
	case errors.Is(err, node.ErrNotFound):
		return notFound("%v", err)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	}
	return conflict("%v", err)
}

var containerAudit = map[node.ContainerAction]struct{ action, verb string }{
	node.ContainerStart:   {"server.container.start", "started"},
	node.ContainerStop:    {"server.container.stop", "stopped"},
	node.ContainerRestart: {"server.container.restart", "restarted"},
	node.ContainerRemove:  {"server.container.remove", "removed"},
}

// ServerContainerLogs streams the logs of a container Dock doesn't
// manage, with the same rules as ControlServerContainer, except that
// reading needs no recent confirmation. Opening it is audited.
func (c *Core) ServerContainerLogs(ctx context.Context, a Actor, server, container string, q LogQuery) (Stream[apitypes.LogLine], error) {
	srv, rt, h, err := c.foreignContainer(ctx, a, server, container)
	if err != nil {
		return nil, err
	}
	c.audit(ctx, a.platform(), "server.container.logs", nil, nil, "server "+srv.Name,
		fmt.Sprintf("read the logs of container %s (%s) on server %s", h.Name, h.Image, srv.Name))
	return held(c, a, counted(c, a, func(ctx context.Context, ready func(), send func(...apitypes.LogLine) error) error {
		ctx, unhold := c.hostShells.hold(ctx, srv.ID)
		defer unhold()
		now, err := c.store.GetServer(ctx, srv.ID)
		if err != nil {
			return err
		}
		if err := mayActOnContainers(a, now); err != nil {
			return err
		}
		lines, err := rt.ForeignLogs(ctx, h.ID, node.LogOptions{Follow: q.Follow, Tail: q.Tail, Since: q.Since})
		if err != nil {
			return c.dockerRefused(srv.ID, err)
		}
		ready()
		err = c.nodeErr(srv.ID, sendLogs(lines, nil, q, send))
		if errors.Is(context.Cause(ctx), errHostShellOff) {
			return errHostShellOff
		}
		return err
	})), nil
}

// foreignContainer finds a container Dock doesn't manage on a server the
// actor may act on, by name, full ID or an ID prefix of 12 or more.
func (c *Core) foreignContainer(ctx context.Context, a Actor, server, ref string) (store.Server, node.Runtime, node.HostContainer, error) {
	if err := mayHostShell(a); err != nil {
		return store.Server{}, nil, node.HostContainer{}, err
	}
	srv, err := c.loadServer(ctx, server)
	if err != nil {
		return srv, nil, node.HostContainer{}, err
	}
	if err := mayActOnContainers(a, srv); err != nil {
		return srv, nil, node.HostContainer{}, err
	}
	rt := c.connected(srv.ID)
	if rt == nil {
		return srv, nil, node.HostContainer{}, errf(apitypes.CodeServerOffline, "server %s is offline", srv.Name)
	}
	if err := c.nodeTooOld(srv, remote.ControlContainerProtocol, "act on containers Dock doesn't manage"); err != nil {
		return srv, nil, node.HostContainer{}, err
	}
	all, err := rt.AllContainers(ctx)
	if err != nil {
		return srv, nil, node.HostContainer{}, c.nodeErr(srv.ID, err)
	}
	h, err := findContainer(srv.Name, all, ref)
	if err != nil {
		return srv, nil, node.HostContainer{}, err
	}
	if owner, _ := c.containerOwner(h, srv.Local); owner != apitypes.OwnerNone {
		return srv, nil, node.HostContainer{}, conflict("container %s is %s; Dock acts here only on containers it doesn't manage", h.Name, ownerWords[owner])
	}
	return srv, rt, h, nil
}

// findContainer finds ref as Docker does: a full ID, then a name, then
// the one ID starting with it (12 characters or more).
func findContainer(server string, all []node.HostContainer, ref string) (node.HostContainer, error) {
	for _, match := range []func(node.HostContainer) bool{
		func(h node.HostContainer) bool { return h.ID == ref },
		func(h node.HostContainer) bool { return h.Name == ref },
	} {
		if i := slices.IndexFunc(all, match); i >= 0 {
			return all[i], nil
		}
	}
	var found []node.HostContainer
	if len(ref) >= 12 {
		for _, h := range all {
			if strings.HasPrefix(h.ID, ref) {
				found = append(found, h)
			}
		}
	}
	switch len(found) {
	case 0:
		return node.HostContainer{}, notFound("server %s has no container %q", server, ref)
	case 1:
		return found[0], nil
	}
	return node.HostContainer{}, invalid("%q starts the IDs of %d containers on server %s; give more of it", ref, len(found), server)
}

var ownerWords = map[apitypes.ContainerOwner]string{
	apitypes.OwnerService: "a service's (manage it from its service)", apitypes.OwnerDock: "Dock's own",
	apitypes.OwnerAnotherInstall: "another Dock install's", apitypes.OwnerNone: "not Dock's",
}
