package builders

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

const MaxParallel = 16

const statusTimeout = 3 * time.Second

// List lists the builders with BuildKit's state on each, asked of them side
// by side.
func (b *Service) List(ctx context.Context) (apitypes.Builders, error) {
	servers, err := b.d.Store.ListServers(ctx)
	if err != nil {
		return apitypes.Builders{}, err
	}
	scopes, err := b.loadScopes(ctx)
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
	b.d.Host.FanOut(ctx, len(builders), statusTimeout, func(ctx context.Context, i int) {
		if rt := b.d.Host.Connected(builders[i].ID); rt != nil {
			st, err := rt.BuilderStatus(ctx)
			answers[i] = answer{st, err == nil}
		}
	})
	out := apitypes.Builders{Registry: b.d.Registry, Builders: make([]apitypes.Builder, 0, len(builders))}
	for i, s := range builders {
		row := toBuilder(s, scopes[s.ID], b.d.Host.Status(s))
		row.Parallel = b.Parallel(s)
		if an := answers[i]; an.ok {
			row.BuildKit = apitypes.BuildKitStopped
			if an.st.Running {
				row.BuildKit = apitypes.BuildKitRunning
			}
			row.EffectiveCPUs, row.Cores, row.Pending = an.st.CPUs, an.st.Cores, an.st.Pending
		}
		out.Builders = append(out.Builders, row)
	}
	return out, nil
}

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

// Add makes a server a builder: Dock turns building on there, with
// req's settings, and memory sized from the server when unset (and not
// kept from when it built before).
func (b *Service) Add(ctx context.Context, srv store.Server, req apitypes.UpdateBuilderRequest, audit Audit) (apitypes.Builder, error) {
	switch {
	case srv.Builder:
		return apitypes.Builder{}, datapanel.Errorf(apitypes.CodeConflict, "server %s is a builder already; change it with `dock builder update %s`", srv.Name, srv.Name)
	case srv.RevokedAt != nil:
		return apitypes.Builder{}, datapanel.Errorf(apitypes.CodeValidation, "server %s is revoked; join it again before it builds", srv.Name)
	}
	if !srv.Local && b.d.Host.Remote() {
		if st := b.d.Host.State(srv.ID); st.Hello.Protocol > 0 && !st.Hello.Builder {
			return apitypes.Builder{}, datapanel.Errorf(apitypes.CodeValidation, "server %s runs dock %s, whose config file turns building off ([buildkit] enabled = false); upgrade dock on it, and Dock decides from then on", srv.Name, st.Hello.Version)
		}
	}
	u := req
	if u.MemoryMB == nil && srv.BuildFromFile {
		mb := sizedBuildMemory(srv.MemoryBytes)
		u.MemoryMB = &mb
	}
	if u.BuildsProduction == nil && u.BuildsNonProduction == nil && u.BuildsPreviews == nil {
		on := true
		u.BuildsProduction, u.BuildsNonProduction, u.BuildsPreviews = &on, &on, &on
	}
	return b.set(ctx, srv, true, u, "builder.add", audit)
}

func sizedBuildMemory(serverBytes int64) int {
	mb := int(serverBytes>>20) / 4 / 512 * 512
	return min(max(mb, 2048), 8192)
}

// Update changes a builder's settings.
func (b *Service) Update(ctx context.Context, srv store.Server, req apitypes.UpdateBuilderRequest, audit Audit) (apitypes.Builder, error) {
	if !srv.Builder {
		return apitypes.Builder{}, datapanel.Errorf(apitypes.CodeValidation, "server %s isn't a builder; add it with `dock builder add %s`", srv.Name, srv.Name)
	}
	return b.set(ctx, srv, true, req, "builder.update", audit)
}

// Remove stops a server building: builds running there finish,
// new ones go to other builders. Its settings stay for if it builds
// again.
func (b *Service) Remove(ctx context.Context, srv store.Server, audit Audit) error {
	if !srv.Builder {
		return nil
	}
	_, err := b.set(ctx, srv, false, apitypes.UpdateBuilderRequest{}, "builder.remove", audit)
	return err
}

type builderLimits struct {
	rows  []store.AddBuilderScopeParams
	names []string
}

func (b *Service) set(ctx context.Context, srv store.Server, builder bool, req apitypes.UpdateBuilderRequest, action string, audit Audit) (apitypes.Builder, error) {
	var limits *builderLimits
	if req.Only != nil {
		rows, names, err := b.limits(ctx, srv.ID, *req.Only)
		if err != nil {
			return apitypes.Builder{}, err
		}
		limits = &builderLimits{rows, names}
	}
	var before, next store.Server
	var changes []string
	err := b.d.Store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if before, err = q.GetServer(ctx, srv.ID); err != nil {
			return err
		}

		switch {
		case action == "builder.update" && !before.Builder:
			return datapanel.Errorf(apitypes.CodeValidation, "server %s isn't a builder; add it with `dock builder add %s`", srv.Name, srv.Name)
		case action == "builder.add" && before.Builder:
			return datapanel.Errorf(apitypes.CodeConflict, "server %s is a builder already; change it with `dock builder update %s`", srv.Name, srv.Name)
		}
		var p store.UpdateBuilderSettingsParams
		if p, changes, err = b.params(before, builder, req, limits); err != nil {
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
					return datapanel.Errorf(apitypes.CodeValidation, "%s is in the list twice", limits.names[i])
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
		return b.row(ctx, next)
	}
	if len(changes) > 0 {
		audit(action, fmt.Sprintf("server %s %s", srv.Name, strings.Join(changes, ", ")))
	}
	b.d.Host.Publish(ctx, srv.ID)
	b.Changed(ctx, before, next)
	return b.row(ctx, next)
}

func (b *Service) params(srv store.Server, builder bool, req apitypes.UpdateBuilderRequest, limits *builderLimits) (store.UpdateBuilderSettingsParams, []string, error) {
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
		return store.UpdateBuilderSettingsParams{}, nil, datapanel.Errorf(apitypes.CodeValidation, "a builder builds production, non-production or previews; to build nothing on %s, remove it with `dock builder remove %s`", srv.Name, srv.Name)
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
			return store.UpdateBuilderSettingsParams{}, nil, datapanel.Errorf(apitypes.CodeValidation, "a builder needs at least 512 MB; most builds want 1 GB or more each")
		}
		p.BuildMemoryMb = int64(*n)
		changes = append(changes, fmt.Sprintf("memory %d MB", *n))
	}
	if n := req.CPUs; n != nil && *n != p.BuildCpus {
		if *n < 0 {
			return store.UpdateBuilderSettingsParams{}, nil, datapanel.Errorf(apitypes.CodeValidation, "CPUs can't be negative; 0 is half the server's cores, at least two")
		}
		p.BuildCpus = *n
		changes = append(changes, fmt.Sprintf("%g CPUs", *n))
	}
	if n := req.Parallel; n != nil && int64(*n) != p.ParallelBuilds {
		if *n < 1 || *n > MaxParallel {
			return store.UpdateBuilderSettingsParams{}, nil, datapanel.Errorf(apitypes.CodeValidation, "parallel builds go from 1 to %d; they share the builder's memory, so raise its memory with them", MaxParallel)
		}
		if v, old := b.TooOldToParallel(srv); old && *n > 1 {
			return store.UpdateBuilderSettingsParams{}, nil, datapanel.Errorf(apitypes.CodeValidation, "server %s runs dock %s, which builds one at a time; upgrade dock on it first", srv.Name, v)
		}
		p.ParallelBuilds = int64(*n)
		changes = append(changes, fmt.Sprintf("runs %d builds at once", *n))
	}
	if n := req.TimeoutMinutes; n != nil && int64(*n) != p.BuildTimeoutMinutes {
		if *n < 1 {
			return store.UpdateBuilderSettingsParams{}, nil, datapanel.Errorf(apitypes.CodeValidation, "a build timeout is at least a minute")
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

func (b *Service) limits(ctx context.Context, server int64, only []apitypes.BuilderScope) ([]store.AddBuilderScopeParams, []string, error) {
	if len(only) == 0 {
		return nil, nil, nil
	}
	slugs := make([]string, 0, len(only))
	for _, sc := range only {
		slugs = append(slugs, sc.Org)
	}
	rows, err := b.d.Store.ListScopeTargets(ctx, slugs)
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
			return nil, nil, datapanel.Errorf(apitypes.CodeNotFound, "no org %s; see `dock org list`", sc.Org)
		}
		l := store.AddBuilderScopeParams{ServerID: server, OrgID: org}
		name := sc.Org
		if sc.Project != "" {
			id, ok := projects[target{sc.Org, sc.Project}]
			if !ok {
				return nil, nil, datapanel.Errorf(apitypes.CodeNotFound, "no project %s in org %s", sc.Project, sc.Org)
			}
			l.ProjectID, name = &id, sc.Org+"/"+sc.Project
		}
		out, names = append(out, l), append(names, name)
	}
	return out, names, nil
}

func (b *Service) row(ctx context.Context, srv store.Server) (apitypes.Builder, error) {
	scopes, err := b.loadScopes(ctx)
	if err != nil {
		return apitypes.Builder{}, err
	}
	out := toBuilder(srv, scopes[srv.ID], b.d.Host.Status(srv))
	out.Parallel = b.Parallel(srv)
	return out, nil
}

// Changed has a server whose builder settings went from before to after
// follow them: it gets its settings, fetches what builds need, and queued
// scans look again for a server.
func (b *Service) Changed(ctx context.Context, before, after store.Server) {
	if after.Builder {
		b.Configure(ctx, after.ID)
	}
	if after.Builder && !before.Builder {
		b.Warm(ctx, after.ID)
	}
	if after.Builder != before.Builder || after.ScansProduction != before.ScansProduction || after.ScansNonProduction != before.ScansNonProduction {
		if err := b.d.Store.UnparkImageScans(ctx); err != nil {
			b.d.Log.Warn("make queued scans due", "err", err)
		}
		b.d.Host.ScansChanged()
	}
}
