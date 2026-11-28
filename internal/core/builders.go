package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Builders set from Dock (ADR 0113): the console's Builders page and
// `dock builder`. A builder is a server with builder set; its caps, build
// timeout, parallel builds, kinds, limit to orgs or projects and scans
// are its row in Dock's database, sent to it over the node link
// (configureBuilder). Servers' names are the platform's (ADR 0027), so
// every operation here is a platform one.

// builderStatusTimeout bounds asking each builder for BuildKit's state
// when the Builders page lists them; one that doesn't answer is unknown.
const builderStatusTimeout = 3 * time.Second

// ListBuilders lists the builders with BuildKit's state on each, asked of
// them side by side. Platform viewers and operators.
func (c *Core) ListBuilders(ctx context.Context, a Actor) (apitypes.Builders, error) {
	if err := a.requirePlatform(PlatformView, "listing servers"); err != nil {
		return apitypes.Builders{}, err
	}
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return apitypes.Builders{}, err
	}
	scopes, err := c.loadBuildScopes(ctx)
	if err != nil {
		return apitypes.Builders{}, err
	}
	var builders []store.Server
	for _, s := range servers {
		if s.Builder && s.RevokedAt == nil {
			builders = append(builders, s)
		}
	}
	type answer struct {
		st node.BuilderStatus
		ok bool
	}
	answers := make([]answer, len(builders))
	fanOut(ctx, len(builders), builderStatusTimeout, func(ctx context.Context, i int) {
		if rt := c.connected(builders[i].ID); rt != nil {
			st, err := rt.BuilderStatus(ctx)
			answers[i] = answer{st, err == nil}
		}
	})
	out := apitypes.Builders{Registry: c.reg != nil, Builders: make([]apitypes.Builder, 0, len(builders))}
	for i, s := range builders {
		b := toBuilder(s, scopes[s.ID], c.serverStatus(s))
		b.Parallel = c.parallelBuilds(s)
		if an := answers[i]; an.ok {
			b.BuildKit = apitypes.BuildKitStopped
			if an.st.Running {
				b.BuildKit = apitypes.BuildKitRunning
			}
			b.EffectiveCPUs, b.Cores, b.Pending = an.st.CPUs, an.st.Cores, an.st.Pending
		}
		out.Builders = append(out.Builders, b)
	}
	return out, nil
}

// toBuilder converts a builder's row and its limits.
func toBuilder(s store.Server, limits []store.ListBuilderScopesRow, status apitypes.ServerStatus) apitypes.Builder {
	only := make([]apitypes.BuilderScope, 0, len(limits))
	for _, l := range limits {
		only = append(only, apitypes.BuilderScope{Org: l.Org, Project: l.Project})
	}
	return apitypes.Builder{
		Server: s.Name, Local: s.Local, Status: status, BuildKit: apitypes.BuildKitUnknown,
		MemoryMB: int(s.BuildMemoryMb), CPUs: s.BuildCpus, MemoryBytes: s.MemoryBytes,
		Parallel: max(int(s.ParallelBuilds), 1), TimeoutMinutes: int(s.BuildTimeoutMinutes),
		BuildsProduction: s.BuildsProduction, BuildsNonProduction: s.BuildsNonProduction, BuildsPreviews: s.BuildsPreviews,
		Only: only, Limited: s.BuildsLimited, ScansProduction: s.ScansProduction, ScansNonProduction: s.ScansNonProduction, FromFile: s.BuildFromFile,
	}
}

// AddBuilder makes a server a builder: Dock turns building on there, with
// req's settings, and memory sized from the server when unset (and not
// kept from when it built before). Operators.
func (c *Core) AddBuilder(ctx context.Context, a Actor, req apitypes.AddBuilderRequest) (apitypes.Builder, error) {
	if err := a.requirePlatform(ServersManage, "managing servers"); err != nil {
		return apitypes.Builder{}, err
	}
	srv, err := c.loadServer(ctx, req.Server)
	if err != nil {
		return apitypes.Builder{}, err
	}
	switch {
	case srv.Builder:
		return apitypes.Builder{}, conflict("server %s is a builder already; change it with `dock builder update %s`", srv.Name, srv.Name)
	case srv.RevokedAt != nil:
		return apitypes.Builder{}, invalid("server %s is revoked; join it again before it builds", srv.Name)
	}
	if !srv.Local && c.nodes != nil {
		if st := c.nodes.State(srv.ID); st.Hello.Protocol > 0 && !st.Hello.Builder {
			return apitypes.Builder{}, invalid("server %s runs dock %s, whose config file turns building off ([buildkit] enabled = false); upgrade dock on it, and Dock decides from then on", srv.Name, st.Hello.Version)
		}
	}
	u := req.UpdateBuilderRequest
	if u.MemoryMB == nil && srv.BuildFromFile {
		mb := sizedBuildMemory(srv.MemoryBytes)
		u.MemoryMB = &mb
	}
	if u.BuildsProduction == nil && u.BuildsNonProduction == nil && u.BuildsPreviews == nil {
		on := true
		u.BuildsProduction, u.BuildsNonProduction, u.BuildsPreviews = &on, &on, &on
	}
	return c.setBuilder(ctx, a, srv, true, u, "builder.add")
}

// sizedBuildMemory is a new builder's memory cap from its server's: a
// quarter, 2 to 8 GB, in 512 MB steps (2 GB when it hasn't reported it).
func sizedBuildMemory(serverBytes int64) int {
	mb := int(serverBytes>>20) / 4 / 512 * 512
	return min(max(mb, 2048), 8192)
}

// UpdateBuilder changes a builder's settings. Operators.
func (c *Core) UpdateBuilder(ctx context.Context, a Actor, name string, req apitypes.UpdateBuilderRequest) (apitypes.Builder, error) {
	if err := a.requirePlatform(ServersManage, "managing servers"); err != nil {
		return apitypes.Builder{}, err
	}
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return apitypes.Builder{}, err
	}
	if !srv.Builder {
		return apitypes.Builder{}, invalid("server %s isn't a builder; add it with `dock builder add %s`", srv.Name, srv.Name)
	}
	return c.setBuilder(ctx, a, srv, true, req, "builder.update")
}

// RemoveBuilder stops a server building: builds running there finish,
// new ones go to other builders. Its settings stay for if it builds
// again. Operators.
func (c *Core) RemoveBuilder(ctx context.Context, a Actor, name string) error {
	if err := a.requirePlatform(ServersManage, "managing servers"); err != nil {
		return err
	}
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return err
	}
	if !srv.Builder {
		return nil
	}
	_, err = c.setBuilder(ctx, a, srv, false, apitypes.UpdateBuilderRequest{}, "builder.remove")
	return err
}

// builderLimits is a builder's limit resolved: rows to write, and each
// org or org/project as it was given.
type builderLimits struct {
	rows  []store.AddBuilderScopeParams
	names []string
}

// setBuilder validates and writes srv's builder settings with req applied,
// records them, and tells the server and the queues (builderChanged). The
// row is read again inside the write's transaction, so a change made
// meanwhile (another operator's limit) is built on, never undone.
func (c *Core) setBuilder(ctx context.Context, a Actor, srv store.Server, builder bool, req apitypes.UpdateBuilderRequest, action string) (apitypes.Builder, error) {
	var limits *builderLimits
	if req.Only != nil {
		rows, names, err := c.builderScopes(ctx, srv.ID, *req.Only)
		if err != nil {
			return apitypes.Builder{}, err
		}
		limits = &builderLimits{rows, names}
	}
	var before, next store.Server
	var changes []string
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if before, err = q.GetServer(ctx, srv.ID); err != nil {
			return err
		}
		// What the caller checked on its earlier read, again on this one:
		// a builder removed meanwhile isn't brought back by an update,
		// and one added meanwhile isn't added twice.
		switch {
		case action == "builder.update" && !before.Builder:
			return invalid("server %s isn't a builder; add it with `dock builder add %s`", srv.Name, srv.Name)
		case action == "builder.add" && before.Builder:
			return conflict("server %s is a builder already; change it with `dock builder update %s`", srv.Name, srv.Name)
		}
		var p store.UpdateBuilderSettingsParams
		if p, changes, err = c.builderParams(before, builder, req, limits); err != nil {
			return err
		}
		if len(changes) == 0 && !before.BuildFromFile {
			next = before
			return nil
		}
		if next, err = q.UpdateBuilderSettings(ctx, p); err != nil {
			return err
		}
		if limits == nil {
			return nil
		}
		if err := q.DeleteBuilderScopes(ctx, srv.ID); err != nil {
			return err
		}
		for i, l := range limits.rows {
			if err := q.AddBuilderScope(ctx, l); err != nil {
				if store.IsUnique(err) {
					return invalid("%s is in the list twice", limits.names[i])
				}
				return err
			}
		}
		return nil
	})
	if err != nil {
		return apitypes.Builder{}, err
	}
	if len(changes) == 0 && !before.BuildFromFile {
		return c.builderOf(ctx, next)
	}
	if len(changes) > 0 {
		c.audit(ctx, a.platform(), action, nil, nil, "server "+srv.Name, fmt.Sprintf("server %s %s", srv.Name, strings.Join(changes, ", ")))
	}
	c.publishServer(ctx, srv.ID)
	c.builderChanged(ctx, before, next)
	return c.builderOf(ctx, next)
}

// builderParams is the write that applies req to srv, the server's row
// as it is now, and what it changes in words. limits is req.Only resolved,
// nil when req leaves the limit as it is.
func (c *Core) builderParams(srv store.Server, builder bool, req apitypes.UpdateBuilderRequest, limits *builderLimits) (store.UpdateBuilderSettingsParams, []string, error) {
	p := store.UpdateBuilderSettingsParams{
		Builder: builder, BuildsProduction: srv.BuildsProduction, BuildsNonProduction: srv.BuildsNonProduction,
		BuildsPreviews: srv.BuildsPreviews, ScansProduction: srv.ScansProduction, ScansNonProduction: srv.ScansNonProduction,
		ParallelBuilds: max(srv.ParallelBuilds, 1), BuildMemoryMb: srv.BuildMemoryMb, BuildCpus: srv.BuildCpus,
		BuildTimeoutMinutes: srv.BuildTimeoutMinutes, BuildsLimited: srv.BuildsLimited, ID: srv.ID,
	}
	var changes []string
	if builder != srv.Builder {
		changes = append(changes, map[bool]string{true: "builds", false: "no longer builds"}[builder])
	}
	flag := func(field *bool, to *bool, what string) {
		if to != nil && *to != *field {
			*field = *to
			changes = append(changes, map[bool]string{true: "builds ", false: "no longer builds "}[*to]+what)
		}
	}
	flag(&p.BuildsProduction, req.BuildsProduction, "production")
	flag(&p.BuildsNonProduction, req.BuildsNonProduction, "non-production")
	flag(&p.BuildsPreviews, req.BuildsPreviews, "previews")
	if builder && !p.BuildsProduction && !p.BuildsNonProduction && !p.BuildsPreviews {
		return store.UpdateBuilderSettingsParams{}, nil, invalid("a builder builds production, non-production or previews; to build nothing on %s, remove it with `dock builder remove %s`", srv.Name, srv.Name)
	}
	scan := func(field *bool, to *bool, what string) {
		if to != nil && *to != *field {
			*field = *to
			changes = append(changes, map[bool]string{true: "scans ", false: "no longer scans "}[*to]+what)
		}
	}
	scan(&p.ScansProduction, req.ScansProduction, "production")
	scan(&p.ScansNonProduction, req.ScansNonProduction, "non-production")
	if n := req.MemoryMB; n != nil && int64(*n) != p.BuildMemoryMb {
		if *n < 512 {
			return store.UpdateBuilderSettingsParams{}, nil, invalid("a builder needs at least 512 MB; most builds want 1 GB or more each")
		}
		p.BuildMemoryMb = int64(*n)
		changes = append(changes, fmt.Sprintf("memory %d MB", *n))
	}
	if n := req.CPUs; n != nil && *n != p.BuildCpus {
		if *n < 0 {
			return store.UpdateBuilderSettingsParams{}, nil, invalid("CPUs can't be negative; 0 is half the server's cores, at least two")
		}
		p.BuildCpus = *n
		changes = append(changes, fmt.Sprintf("%g CPUs", *n))
	}
	if n := req.Parallel; n != nil && int64(*n) != p.ParallelBuilds {
		if *n < 1 || *n > maxParallelBuilds {
			return store.UpdateBuilderSettingsParams{}, nil, invalid("parallel builds go from 1 to %d; they share the builder's memory, so raise its memory with them", maxParallelBuilds)
		}
		if v, old := c.tooOldToParallel(srv); old && *n > 1 {
			return store.UpdateBuilderSettingsParams{}, nil, invalid("server %s runs dock %s, which builds one at a time; upgrade dock on it first", srv.Name, v)
		}
		p.ParallelBuilds = int64(*n)
		changes = append(changes, fmt.Sprintf("runs %d builds at once", *n))
	}
	if n := req.TimeoutMinutes; n != nil && int64(*n) != p.BuildTimeoutMinutes {
		if *n < 1 {
			return store.UpdateBuilderSettingsParams{}, nil, invalid("a build timeout is at least a minute")
		}
		p.BuildTimeoutMinutes = int64(*n)
		changes = append(changes, fmt.Sprintf("build timeout %d min", *n))
	}
	if limits != nil {
		p.BuildsLimited = len(limits.rows) > 0
		if len(limits.names) == 0 {
			changes = append(changes, "builds for every org")
		} else {
			changes = append(changes, "builds only for "+strings.Join(limits.names, ", "))
		}
	}
	return p, changes, nil
}

// builderScopes resolves a builder's limit, org or org/project names,
// in one query, and names each as it was given.
func (c *Core) builderScopes(ctx context.Context, server int64, only []apitypes.BuilderScope) ([]store.AddBuilderScopeParams, []string, error) {
	if len(only) == 0 {
		return nil, nil, nil
	}
	slugs := make([]string, 0, len(only))
	for _, sc := range only {
		slugs = append(slugs, sc.Org)
	}
	rows, err := c.store.ListScopeTargets(ctx, slugs)
	if err != nil {
		return nil, nil, err
	}
	type target struct{ org, project string }
	orgs := map[string]int64{}
	projects := map[target]int64{}
	for _, r := range rows {
		orgs[r.Slug] = r.OrgID
		if r.ProjectID != nil {
			projects[target{r.Slug, r.Project}] = *r.ProjectID
		}
	}
	out := make([]store.AddBuilderScopeParams, 0, len(only))
	names := make([]string, 0, len(only))
	for _, sc := range only {
		org, ok := orgs[sc.Org]
		if !ok {
			return nil, nil, notFound("no org %s; see `dock org list`", sc.Org)
		}
		l := store.AddBuilderScopeParams{ServerID: server, OrgID: org}
		name := sc.Org
		if sc.Project != "" {
			id, ok := projects[target{sc.Org, sc.Project}]
			if !ok {
				return nil, nil, notFound("no project %s in org %s", sc.Project, sc.Org)
			}
			l.ProjectID, name = &id, sc.Org+"/"+sc.Project
		}
		out, names = append(out, l), append(names, name)
	}
	return out, names, nil
}

// builderOf is srv as a builder, without asking it for BuildKit's state.
func (c *Core) builderOf(ctx context.Context, srv store.Server) (apitypes.Builder, error) {
	scopes, err := c.loadBuildScopes(ctx)
	if err != nil {
		return apitypes.Builder{}, err
	}
	b := toBuilder(srv, scopes[srv.ID], c.serverStatus(srv))
	b.Parallel = c.parallelBuilds(srv)
	return b, nil
}

// builderChanged follows a change to whether srv builds, what, and how:
// the server gets its settings and slots, a new builder fetches what
// builds need, and queued scans may have a scanner now, or another one.
func (c *Core) builderChanged(ctx context.Context, before, after store.Server) {
	if after.Builder {
		c.configureBuilder(ctx, after.ID)
	}
	if after.Builder && !before.Builder {
		c.warmBuilder(ctx, after.ID)
	}
	if after.Builder != before.Builder || after.ScansProduction != before.ScansProduction || after.ScansNonProduction != before.ScansNonProduction {
		if err := c.store.UnparkImageScans(ctx); err != nil {
			c.log.Warn("make queued scans due", "err", err)
		}
		c.kickScans()
	}
}
