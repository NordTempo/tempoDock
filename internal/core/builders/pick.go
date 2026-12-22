package builders

import (
	"context"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// CanBuild reports whether s is a builder that can take builds: not
// revoked, and not known to have building off in its config file.
func (b *Service) CanBuild(s store.Server) bool {
	if !s.Builder || s.RevokedAt != nil {
		return false
	}
	if s.Local || !b.d.Host.Remote() {
		return s.Local
	}
	st := b.d.Host.State(s.ID)
	return st.Status != remote.StatusOnline || st.Hello.Builder
}

// scopes are the builders' limits to orgs and projects (ADR 0113),
// by server ID: a builder without any builds for every org.
type scopes map[int64][]store.ListBuilderScopesRow

func (b *Service) loadScopes(ctx context.Context) (scopes, error) {
	rows, err := b.d.Store.ListBuilderScopes(ctx)
	if err != nil {
		return nil, err
	}
	out := scopes{}
	for _, r := range rows {
		out[r.ServerID] = append(out[r.ServerID], r)
	}
	return out, nil
}

// kindOf is what a builder must build for env: production, preview or
// non-production (ADR 0113 adds previews apart from other non-production).
func kindOf(env scope.Env) string {
	switch {
	case env.Env.Kind == string(apitypes.KindProduction):
		return "production"
	case env.Env.Preview:
		return "preview"
	}
	return "non-production"
}

// buildsKind reports whether an operator lets s build images for env's
// kind (ADR 0014 amendment): a production build gets the environment's
// variables, so it runs only where that was chosen, apart from where
// production is placed.
func buildsKind(s store.Server, env scope.Env) bool {
	switch kindOf(env) {
	case "production":
		return s.BuildsProduction
	case "preview":
		return s.BuildsPreviews
	}
	return s.BuildsNonProduction
}

func (l scopes) allow(s store.Server, env scope.Env) bool {
	if !s.BuildsLimited {
		return true
	}
	for _, only := range l[s.ID] {
		if only.OrgID == env.Project.OrgID && (only.ProjectID == nil || *only.ProjectID == env.Project.ID) {
			return true
		}
	}
	return false
}

// Pick picks the server that builds source for env on target (ADR
// 0010): target itself when it is an online builder for env, else the
// oldest online builder for env, which pushes the image to the registry
// for target to pull. The control plane builds last: only when no other
// builder for env is online, so its server keeps its CPU and memory for
// the platform and the apps on it. Without a registry an image can't
// move between servers, so target builds, as on single-server installs.
// A builder is for env when it builds its kind (production, preview or
// other non-production) and its limit, if any, takes env's project.
//
// A build receives the environment's variables (build args and secrets),
// so it only runs on a builder an operator lets build that kind
// (buildsKind): a server that builds only non-production never sees
// production secrets (ADR 0014 amendment, compromised node).
func (b *Service) Pick(ctx context.Context, target store.Server, env scope.Env) (store.Server, node.Runtime, error) {
	kind := kindOf(env)
	scopes, err := b.loadScopes(ctx)
	if err != nil {
		return store.Server{}, nil, err
	}
	if !b.d.Registry {
		rt, err := b.d.Host.Runtime(target.ID)
		switch {
		case err != nil:
		case !target.Local && !b.CanBuild(target):
			err = datapanel.Errorf(apitypes.CodeValidation, "server %s doesn't build images, and without the registry ([registry] enabled on the control plane) they can't come from another server; deploy a prebuilt image (--image) or make %s a builder (`dock builder add %s`)", target.Name, target.Name, target.Name)
		case !buildsKind(target, env):
			err = datapanel.Errorf(apitypes.CodeValidation, "server %s doesn't build %s images, and without the registry ([registry] enabled on the control plane) they can't come from another server; let it with `dock builder update %s --builds all`, or deploy a prebuilt image (--image)", target.Name, kind, target.Name)
		case !scopes.allow(target, env):
			err = datapanel.Errorf(apitypes.CodeValidation, "server %s builds only for some orgs or projects, not this one, and without the registry they can't come from another server; widen it with `dock builder update %s --only \"\"`, or deploy a prebuilt image (--image)", target.Name, target.Name)
		}
		return target, rt, err
	}
	fits := func(s store.Server) bool { return buildsKind(s, env) && scopes.allow(s, env) }
	if !target.Local && b.CanBuild(target) && fits(target) {
		if rt := b.d.Host.Connected(target.ID); rt != nil {
			return target, rt, nil
		}
	}
	servers, err := b.d.Store.ListServers(ctx)
	if err != nil {
		return store.Server{}, nil, err
	}
	var offline, otherKind, otherScope []string
	var local *store.Server
	for _, s := range servers {
		switch {
		case !b.CanBuild(s):
			continue
		case !buildsKind(s, env):
			otherKind = append(otherKind, s.Name)
			continue
		case !scopes.allow(s, env):
			otherScope = append(otherScope, s.Name)
			continue
		case s.Local:
			local = &s
			continue
		}
		if rt := b.d.Host.Connected(s.ID); rt != nil {
			return s, rt, nil
		}
		offline = append(offline, s.Name)
	}
	if local != nil {
		if rt := b.d.Host.Connected(local.ID); rt != nil {
			return *local, rt, nil
		}
		offline = append(offline, local.Name)
	}
	switch {
	case len(offline) > 0:
		return store.Server{}, nil, datapanel.Errorf(apitypes.CodeServerOffline, "no builder for %s is online (builders: %s); try again when one is back, or deploy a prebuilt image (--image)", kind, strings.Join(offline, ", "))
	case len(otherKind) > 0 && kind == "production":
		return store.Server{}, nil, datapanel.Errorf(apitypes.CodeValidation, "production builds only run on servers that build production, so production secrets reach only servers you chose, and no builder does (builders: %s); let one with `dock builder update <name> --builds all`, or deploy an image built in CI (--image)", strings.Join(otherKind, ", "))
	case len(otherKind) > 0:
		return store.Server{}, nil, datapanel.Errorf(apitypes.CodeValidation, "no builder builds %s images (builders: %s); let one with `dock builder update <name> --builds all`, or deploy a prebuilt image (--image)", kind, strings.Join(otherKind, ", "))
	case len(otherScope) > 0:
		return store.Server{}, nil, datapanel.Errorf(apitypes.CodeValidation, "no builder builds for this project: the ones for %s are limited to other orgs or projects (%s); widen one with `dock builder update <name> --only`, or deploy a prebuilt image (--image)", kind, strings.Join(otherScope, ", "))
	}
	return store.Server{}, nil, datapanel.Errorf(apitypes.CodeValidation, "no server builds images; make one a builder with `dock builder add <name>`, or deploy a prebuilt image (--image)")
}
