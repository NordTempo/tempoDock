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
	"time"

	"github.com/distribution/reference"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/node"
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
// builder), and at most once an hour the registry drops manifests no
// release keeps, then collects their blobs (registryupkeep). Archived
// services keep no release (they can't be rolled back or restored), so
// their images leave the registry with the next prune. Both only touch
// images the platform made (build tags and registry references), never
// CI images.

const imageSweep = 3

const buildTagPrefix = node.BuildTagPrefix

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
