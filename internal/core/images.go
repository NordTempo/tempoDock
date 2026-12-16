package core

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/distribution/reference"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Images across servers (ADR 0014 section 4). Source builds run on
// builder servers. With the registry, every build is pushed to it as
// <host>/dock/p<project>_e<env>_s<service>:<release>, the release records
// the manifest digest, and any other server pulls <host>/<repo>@<digest>
// with a pull token minted for that one repository. Without a registry
// (single-server installs) images stay where they were built.
//
// Upkeep runs after deploys and archives, never on a timer: a service's
// images past its rollback window are removed from its server (and its
// builder), and at most once per registryPruneEvery the registry drops
// manifests no release keeps, then collects their blobs. Archived
// services keep no release (they can't be rolled back or restored), so
// their images leave the registry with the next prune. Both only touch
// images the platform made (build tags and registry references), never
// CI images.

const registryPruneEvery = time.Hour

const imageSweep = 3

const buildTagPrefix = node.BuildTagPrefix

type imageUpkeep struct {
	gate registryGate

	mu        sync.Mutex
	pruning   bool
	lastPrune time.Time

	collect bool

	lastPruned int
	lastErr    string

	lastSkipped []string

	migration  *apitypes.RegistryMigration
	migrateIDs [2]*int64
}

func (u *imageUpkeep) migrating() bool { return u.migration != nil && u.migration.Running }

func (c *Core) useRegistry(ctx context.Context) (release func(), err error) {
	return c.images.gate.use(ctx)
}

func repoOf(ref, host string) string {
	ref = strings.TrimPrefix(ref, host+"/")
	if i := strings.IndexByte(ref, '@'); i >= 0 {
		return ref[:i]
	}
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		return ref[:i]
	}
	return ref
}

func pullAllowed(ss svcScope, repo string) bool {
	project, ok := buildTagProject(repo)
	return ok && project == ss.project.ID
}

func (c *Core) registryRef(ref, digest string) string {
	host := c.reg.Host()
	return host + "/" + repoOf(ref, host) + "@" + digest
}

func (c *Core) inRegistry(ref string) (repo string, ok bool) {
	if c.reg == nil || !strings.HasPrefix(ref, c.reg.Host()+"/") {
		return "", false
	}
	return repoOf(ref, c.reg.Host()), true
}

var buildTagRef = regexp.MustCompile(`^(?i:(?:(?:index\.|registry-1\.)?docker\.io/)?)dock/p([0-9]+)_e[0-9]+_s[0-9]+(?:[:@].*)?$`)

func buildTagProject(ref string) (project int64, ok bool) {
	m := buildTagRef.FindStringSubmatch(ref)
	if m == nil {
		return 0, false
	}
	project, err := strconv.ParseInt(m[1], 10, 64)
	return project, err == nil
}

func (c *Core) dockNamed(ref string) bool {
	_, inReg := c.inRegistry(ref)
	_, tag := buildTagProject(ref)
	return inReg || tag
}

func (c *Core) ownImage(projectID int64, ref string) bool {
	if repo, ok := c.inRegistry(ref); ok {
		p, ok := buildTagProject(repo)
		return ok && p == projectID
	}
	p, ok := buildTagProject(ref)
	return ok && p == projectID
}

func (c *Core) canBuild(s store.Server) bool {
	if !s.Builder || s.RevokedAt != nil {
		return false
	}
	if s.Local || c.nodes == nil {
		return s.Local
	}
	st := c.nodes.State(s.ID)
	return st.Status != remote.StatusOnline || st.Hello.Builder
}

// warmBuilder has a builder fetch what builds need before its first one
// (Railpack's images, ADR 0089 amendment), in the background. It is
// called whenever a server may have become a builder that can (the
// control plane at start, a server on connect, one set to build); the
// server skips what it has fetched already. Failures only cost the first
// Railpack build the fetch.
func (c *Core) warmBuilder(ctx context.Context, serverID int64) {
	srv, err := c.store.GetServer(ctx, serverID)
	if err != nil || !c.canBuild(srv) {
		return
	}
	rt := c.connected(serverID)
	if rt == nil {
		return
	}
	c.goCounted("warming a builder", func() {
		if err := rt.WarmBuilder(c.ctx); err != nil && c.ctx.Err() == nil {
			c.log.Warn("fetch Railpack's images ahead of builds; the first Railpack build fetches them", "server", srv.Name, "err", c.nodeErr(serverID, err))
		}
	})
}

// buildScopes are the builders' limits to orgs and projects (ADR 0113),
// by server ID: a builder without any builds for every org.
type buildScopes map[int64][]store.ListBuilderScopesRow

func (c *Core) loadBuildScopes(ctx context.Context) (buildScopes, error) {
	rows, err := c.store.ListBuilderScopes(ctx)
	if err != nil {
		return nil, err
	}
	out := buildScopes{}
	for _, r := range rows {
		out[r.ServerID] = append(out[r.ServerID], r)
	}
	return out, nil
}

// buildKind is what a builder must build for es: production, preview or
// non-production (ADR 0113 adds previews apart from other non-production).
func buildKind(es envScope) string {
	switch {
	case es.env.Kind == string(apitypes.KindProduction):
		return "production"
	case es.env.Preview:
		return "preview"
	}
	return "non-production"
}

// buildsKind reports whether an operator lets s build images for es's
// kind (ADR 0014 amendment): a production build gets the environment's
// variables, so it runs only where that was chosen, apart from where
// production is placed.
func buildsKind(s store.Server, es envScope) bool {
	switch buildKind(es) {
	case "production":
		return s.BuildsProduction
	case "preview":
		return s.BuildsPreviews
	}
	return s.BuildsNonProduction
}

func (b buildScopes) buildsFor(s store.Server, es envScope) bool {
	if !s.BuildsLimited {
		return true
	}
	for _, l := range b[s.ID] {
		if l.OrgID == es.project.OrgID && (l.ProjectID == nil || *l.ProjectID == es.project.ID) {
			return true
		}
	}
	return false
}

// builderFor picks the server that builds source for es on target (ADR
// 0010): target itself when it is an online builder for es, else the
// oldest online builder for es, which pushes the image to the registry
// for target to pull. The control plane builds last: only when no other
// builder for es is online, so its server keeps its CPU and memory for
// the platform and the apps on it. Without a registry an image can't
// move between servers, so target builds, as on single-server installs.
// A builder is for es when it builds its kind (production, preview or
// other non-production) and its limit, if any, takes es's project.
//
// A build receives the environment's variables (build args and secrets),
// so it only runs on a builder an operator lets build that kind
// (buildsKind): a server that builds only non-production never sees
// production secrets (ADR 0014 amendment, compromised node).
func (c *Core) builderFor(ctx context.Context, target store.Server, es envScope) (store.Server, node.Runtime, error) {
	kind := buildKind(es)
	scopes, err := c.loadBuildScopes(ctx)
	if err != nil {
		return store.Server{}, nil, err
	}
	if c.reg == nil {
		rt, err := c.runtimeFor(target.ID)
		switch {
		case err != nil:
		case !target.Local && !c.canBuild(target):
			err = invalid("server %s doesn't build images, and without the registry ([registry] enabled on the control plane) they can't come from another server; deploy a prebuilt image (--image) or make %s a builder (`dock builder add %s`)", target.Name, target.Name, target.Name)
		case !buildsKind(target, es):
			err = invalid("server %s doesn't build %s images, and without the registry ([registry] enabled on the control plane) they can't come from another server; let it with `dock builder update %s --builds all`, or deploy a prebuilt image (--image)", target.Name, kind, target.Name)
		case !scopes.buildsFor(target, es):
			err = invalid("server %s builds only for some orgs or projects, not this one, and without the registry they can't come from another server; widen it with `dock builder update %s --only \"\"`, or deploy a prebuilt image (--image)", target.Name, target.Name)
		}
		return target, rt, err
	}
	fits := func(s store.Server) bool { return buildsKind(s, es) && scopes.buildsFor(s, es) }
	if !target.Local && c.canBuild(target) && fits(target) {
		if rt := c.connected(target.ID); rt != nil {
			return target, rt, nil
		}
	}
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return store.Server{}, nil, err
	}
	var offline, otherKind, otherScope []string
	var local *store.Server
	for _, s := range servers {
		switch {
		case !c.canBuild(s):
			continue
		case !buildsKind(s, es):
			otherKind = append(otherKind, s.Name)
			continue
		case !scopes.buildsFor(s, es):
			otherScope = append(otherScope, s.Name)
			continue
		case s.Local:
			local = &s
			continue
		}
		if rt := c.connected(s.ID); rt != nil {
			return s, rt, nil
		}
		offline = append(offline, s.Name)
	}
	if local != nil {
		if rt := c.connected(local.ID); rt != nil {
			return *local, rt, nil
		}
		offline = append(offline, local.Name)
	}
	switch {
	case len(offline) > 0:
		return store.Server{}, nil, errf(apitypes.CodeServerOffline, "no builder for %s is online (builders: %s); try again when one is back, or deploy a prebuilt image (--image)", kind, strings.Join(offline, ", "))
	case len(otherKind) > 0 && kind == "production":
		return store.Server{}, nil, invalid("production builds only run on servers that build production, so production secrets reach only servers you chose, and no builder does (builders: %s); let one with `dock builder update <name> --builds all`, or deploy an image built in CI (--image)", strings.Join(otherKind, ", "))
	case len(otherKind) > 0:
		return store.Server{}, nil, invalid("no builder builds %s images (builders: %s); let one with `dock builder update <name> --builds all`, or deploy a prebuilt image (--image)", kind, strings.Join(otherKind, ", "))
	case len(otherScope) > 0:
		return store.Server{}, nil, invalid("no builder builds for this project: the ones for %s are limited to other orgs or projects (%s); widen one with `dock builder update <name> --only`, or deploy a prebuilt image (--image)", kind, strings.Join(otherScope, ", "))
	}
	return store.Server{}, nil, invalid("no server builds images; make one a builder with `dock builder add <name>`, or deploy a prebuilt image (--image)")
}

func (c *Core) removeOldImages(ctx context.Context, ss svcScope) {
	keep := max(c.cfg.Defaults.KeepReleases, 1)
	rows, err := c.store.ListReleases(ctx, store.ListReleasesParams{ServiceID: ss.svc.ID, Limit: int64(keep + imageSweep)})
	if err != nil || len(rows) <= keep {
		return
	}
	keptRef, keptID := map[string]bool{}, map[string]bool{}
	for i, r := range rows {
		if i < keep || !apitypes.ReleaseStatus(r.Status).Done() || r.Status == string(apitypes.ReleaseActive) {
			for _, ref := range c.imageNames(r) {
				keptRef[ref] = true
			}
			keptID[r.ImageID] = true
		}
	}
	type removal struct {
		server int64
		ref    string
	}
	seen := map[removal]bool{}
	var todo []removal
	add := func(server int64, ref string) {
		if rm := (removal{server, ref}); c.ownImage(ss.project.ID, ref) && !keptRef[ref] && !seen[rm] {
			seen[rm] = true
			todo = append(todo, rm)
		}
	}
	for _, r := range rows[keep:] {
		if keptRef[r.ImageRef] || (r.ImageID != "" && keptID[r.ImageID]) {
			continue
		}
		for _, ref := range c.imageNames(r) {
			add(ss.env.ServerID, ref)
		}
		if b := r.BuiltOnServerID; b != nil && *b != ss.env.ServerID {
			add(*b, r.ImageRef)
		}
	}
	for _, rm := range todo {
		rt := c.connected(rm.server)
		if rt == nil {
			continue
		}
		if err := rt.RemoveImage(ctx, rm.ref); err != nil && !errors.Is(err, node.ErrNotFound) {
			c.log.Debug("remove old image", "image", rm.ref, "err", err)
		}
	}
}

func (c *Core) imageNames(r store.Release) []string {
	names := []string{r.ImageRef}
	if r.ImageDigest != "" && c.reg != nil {
		if rr := c.registryRef(r.ImageRef, r.ImageDigest); rr != r.ImageRef {
			names = append(names, rr)
		}
	}
	return names
}

var errPruneYielded = errors.New("the prune stopped early for a build or pull that needs the registry; the next prune goes on")

func (c *Core) maybePruneRegistry() {
	if c.reg == nil {
		return
	}
	ctx, yield := context.WithCancel(c.ctx)
	u := &c.images
	u.mu.Lock()
	due := !u.pruning && time.Since(u.lastPrune) >= registryPruneEvery && u.gate.tryHold(yield)
	u.pruning = u.pruning || due
	u.mu.Unlock()
	if !due {
		yield()
		return
	}
	c.wg.Add(1)
	c.goCaught("pruning the registry", func() {
		defer c.wg.Done()
		defer yield()
		_, _ = c.pruneRegistry(ctx)
	})
}

func (c *Core) pruneRegistry(ctx context.Context) (n int, err error) {
	u := &c.images
	var skipped []error
	defer func() {
		if err != nil && ctx.Err() != nil && c.ctx.Err() == nil {
			err = errPruneYielded
		}
		u.gate.release()
		if errors.Is(err, errPruneYielded) {
			u.mu.Lock()
			u.pruning, u.lastPruned = false, n
			u.mu.Unlock()
			c.log.Info("registry prune stopped early: a build or pull needs the registry; the next prune goes on")
			return
		}
		if err != nil {
			c.log.Warn("registry prune", "err", err)
		}
		for _, e := range skipped {
			c.log.Warn("registry prune skipped an image", "err", e)
		}
		u.mu.Lock()
		u.pruning, u.lastPruned, u.lastErr = false, n, ""
		if err != nil {
			u.lastErr = err.Error()
		} else {
			u.lastPrune = time.Now()
			u.lastSkipped = nil
			for _, e := range skipped {
				u.lastSkipped = append(u.lastSkipped, e.Error())
			}
		}
		u.mu.Unlock()

		switch {
		case err != nil:
			c.connectionFailed(ctx, "registry:prune", "registry:prune", "The registry's prune is failing",
				fmt.Sprintf("Pruning old images from the platform registry failed: %v. Its storage keeps growing until a prune works; the next deploy tries again.", err), "dock registry prune")
		case len(skipped) > 0:
			c.connectionFailed(ctx, "registry:prune", "registry:prune", "The registry's prune skipped images it couldn't read",
				fmt.Sprintf("The prune passed over what it couldn't read or delete, and pruned the rest: %s. Those images stay in storage until a prune gets through them; the next one tries again. One that keeps failing is likely an object stuck in the registry's bucket.", skippedSummary(skipped)), "dock registry prune")
		default:
			c.connectionWorks(ctx, "registry:prune")
		}
	}()
	keep, err := c.store.ListKeptDigests(ctx, int64(c.keepReleases()))
	if err != nil {
		return 0, err
	}
	if len(keep) == 0 {
		return 0, nil
	}
	n, skipped, err = c.reg.Prune(ctx, keep)
	u.mu.Lock()
	collect := u.collect || n > 0
	u.collect = collect
	u.mu.Unlock()
	if n > 0 {
		c.log.Info("registry: pruned images no release keeps", "manifests", n)
	}
	if err != nil || !collect {
		return n, err
	}
	if err := c.reg.GarbageCollect(ctx); err != nil {
		return n, fmt.Errorf("garbage collection: %w", err)
	}
	u.mu.Lock()
	u.collect = false
	u.mu.Unlock()
	return n, nil
}

func skippedSummary(skipped []error) string {
	const shown = 3
	parts := make([]string, 0, shown)
	for _, e := range skipped[:min(len(skipped), shown)] {
		parts = append(parts, e.Error())
	}
	s := strings.Join(parts, "; ")
	if more := len(skipped) - shown; more > 0 {
		s += fmt.Sprintf("; and %d more (see the daemon's log)", more)
	}
	return s
}

func (c *Core) keepReleases() int { return max(c.cfg.Defaults.KeepReleases, 1) }

func validateImageRef(ref, registry string, g *egress.Guard) error {
	if _, ok := buildTagProject(ref); ok {
		return invalid("image %q is a name Dock gives the images it builds, which are deployed by their service, not by name; deploy from source, or use an image's name on its own registry", ref)
	}
	if _, err := reference.ParseNormalizedNamed(ref); ref != "" && err != nil {
		return invalid("image %q is not a valid image reference; write it in lower case as name[:tag] or registry/name[:tag], like nginx:1.27 or ghcr.io/acme/app:v1", ref)
	}
	host := registryHost(ref)
	if host == "" {
		return nil
	}
	if registry != "" && strings.EqualFold(host, registry) {
		return invalid("image %q is in the platform registry, which only holds images the platform built; deploy from source or use another registry", ref)
	}
	h := registryAddr(host)
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return invalid("image %q is on a localhost registry; use a public registry", ref)
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return imageAddrErr(g, ref, ip)
	}
	return nil
}

func registryAddr(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

func imageAddrErr(g *egress.Guard, ref string, ip netip.Addr) error {
	if g.AddrErr(ip) == nil {
		return nil
	}
	if ip = ip.Unmap(); httpkit.IsSelfAddr(ip) || httpkit.IsInternalAddr(ip) {
		return invalid("image %q is on a registry at %s, a loopback, link-local or cloud metadata address, which servers never pull from; push it to a public registry", ref, ip)
	}
	return invalid("image %q is on a registry at a private address (%s); push it to a public registry, or an operator lets apps and pulls reach that network with [network] allow_private", ref, ip)
}

const pullLookupTimeout = 5 * time.Second

func (c *Core) checkRegistry(ctx context.Context, ref, host string) error {
	if host == dockerHub {
		return nil
	}
	h := registryAddr(host)
	if ip, err := netip.ParseAddr(h); err == nil {
		return imageAddrErr(&c.pulls, ref, ip)
	}
	lctx, cancel := context.WithTimeout(ctx, pullLookupTimeout)
	defer cancel()
	addrs, err := c.lookupIP(lctx, h)
	if err != nil {
		return fmt.Errorf("look up registry %s before pulling %s from it (check the image name): %w", host, ref, err)
	}
	for _, ip := range addrs {
		if err := imageAddrErr(&c.pulls, ref, ip); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) registryHost() string {
	if c.reg == nil {
		return ""
	}
	return c.reg.Host()
}

func registryHost(ref string) string {
	first, _, ok := strings.Cut(ref, "/")
	if !ok || !strings.ContainsAny(first, ".:") && first != "localhost" {
		return ""
	}
	return first
}
