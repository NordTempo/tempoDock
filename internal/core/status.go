package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/publicdomain"
	"github.com/NordTempo/tempoDock/internal/core/status"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Public status pages (ADR 0073). An organization has up to
// statusMaxPages pages; each lists components with public names, built
// from services (their uptime checks and health) and single uptime
// checks. A page's name is unique in its organization; a published page
// is served at status-<slug>-<random>.<base domain> (ADR 0087; pages from
// before have no random part until renamed) by the control plane's
// Caddy, through [status] listen (api.StatusPages), which renders it
// when it is viewed after a change and serves the cached bytes
// otherwise. A renamed page's old generated addresses answer 301 to its
// address (StatusPageMoved) until another of the organization's pages
// takes the name. What a page shows is worked out in internal/core/status.

const (
	statusMaxPages      = 5
	statusMaxComponents = 100
	statusMaxSources    = 10

	statusMaxHooks = 10

	statusOldSlugs = 5
)

type statusState struct {
	hosts atomic.Pointer[map[string]statusHost]

	syncing, rerun atomic.Bool

	loadMu sync.Mutex
}

type statusHost struct {
	id        int64
	published bool
	moved     string
}

func statusHostname(slug, key, base string) string {
	switch {
	case base == "":
		return ""
	case key == "":
		return "status-" + slug + "." + base
	}
	return publicdomain.Label("status-"+slug, key) + "." + base
}

func (c *Core) statusPageHost(host string) (statusHost, bool) {
	m := c.statusPages.hosts.Load()
	if m == nil {
		return statusHost{}, false
	}
	h, ok := (*m)[host]
	return h, ok
}

// StatusPageAt is the published page served at host, for the public
// listener, with the generation of what pages show: a page rendered
// under an older one is stale.
func (c *Core) StatusPageAt(host string) (id, gen int64, ok bool) {
	h, ok := c.statusPageHost(host)
	return h.id, c.bus.statusGen.Load(), ok && h.published && h.moved == "" && c.cfg.Status.Listen != ""
}

// StatusPageMoved is where a published page's old address redirects, for
// the public listener: the page's address now.
func (c *Core) StatusPageMoved(host string) (string, bool) {
	h, ok := c.statusPageHost(host)
	return h.moved, ok && h.published && h.moved != "" && c.cfg.Status.Listen != ""
}

func (c *Core) statusPagesChanged(ctx context.Context) {
	c.bus.statusGen.Add(1)
	c.statusPages.loadMu.Lock()
	hosts, err := c.loadStatusHosts(ctx)
	if err != nil {
		c.statusPages.loadMu.Unlock()
		c.log.Error("status pages: read the pages; their addresses stay as they were", "err", err)
		return
	}
	old := c.statusPages.hosts.Swap(&hosts)
	c.statusPages.loadMu.Unlock()
	c.syncStatusRecords()
	if old != nil && maps.Equal(*old, hosts) {
		return
	}
	if err := c.applyRoutes(ctx, c.localID); err != nil {
		c.log.Error("status pages: route the pages", "err", err)
	}
}

func (c *Core) loadStatusHosts(ctx context.Context) (map[string]statusHost, error) {
	hosts := map[string]statusHost{}
	base, err := c.publicBase(ctx)
	if err != nil || base == "" {
		return hosts, err
	}
	rows, err := c.store.ListStatusPageHosts(ctx)
	if err != nil {
		return nil, err
	}
	olds, err := c.store.ListStatusOldSlugs(ctx)
	if err != nil {
		return nil, err
	}
	at := make(map[int64]statusHost, len(rows))
	for _, r := range rows {
		h := statusHost{id: r.ID, published: r.Published}
		own := statusHostname(r.Slug, r.AddressKey, base)
		hosts[own] = h
		h.moved = c.controlURL(own)
		if r.Hostname != "" {
			hosts[r.Hostname] = statusHost{id: r.ID, published: r.Published}
			h.moved = c.controlURL(r.Hostname)
		}
		at[r.ID] = h
	}
	for _, o := range olds {
		page, ok := at[o.PageID]
		if h := statusHostname(o.Slug, o.AddressKey, base); ok && hosts[h].id == 0 {
			hosts[h] = page
		}
	}
	return hosts, nil
}

func (c *Core) publishedStatusHosts() []string {
	m := c.statusPages.hosts.Load()
	if m == nil || c.cfg.Status.Listen == "" {
		return nil
	}
	var out []string
	for h, p := range *m {
		if p.published {
			out = append(out, h)
		}
	}
	return out
}

func statusPagesIn(a Actor, action string) error {
	return a.requireUnlimited(apitypes.ScopeAdmin, action)
}

func (c *Core) loadStatusPage(ctx context.Context, a Actor, slug string, need apitypes.Scope, action string) (store.StatusPage, error) {
	var err error
	if need == apitypes.ScopeAdmin {
		err = a.requireUnlimited(need, action)
	} else {
		err = a.require(need, action)
	}
	if err != nil {
		return store.StatusPage{}, err
	}
	p, err := c.store.GetStatusPage(ctx, store.GetStatusPageParams{OrgID: a.OrgID, Slug: slug})
	if store.IsNotFound(err) {

		p, err = c.store.GetStatusPageByOldSlug(ctx, store.GetStatusPageByOldSlugParams{OrgID: a.OrgID, Slug: slug})
	}
	if store.IsNotFound(err) {
		return p, notFound("status page %q not found; `dock status-page list` shows the organization's", slug)
	}
	return p, err
}

// ListStatusPages lists the org's status pages. Read scope.
func (c *Core) ListStatusPages(ctx context.Context, a Actor) ([]apitypes.StatusPageSummary, error) {
	if err := a.require(apitypes.ScopeRead, "reading status pages"); err != nil {
		return nil, err
	}
	rows, err := c.store.ListStatusPages(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	base, err := c.publicBase(ctx)
	if err != nil {
		return nil, err
	}
	counts, err := c.store.CountStatusComponents(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	n := make(map[int64]int, len(counts))
	for _, r := range counts {
		n[r.PageID] = int(r.Components)
	}
	out := make([]apitypes.StatusPageSummary, len(rows))
	for i, p := range rows {
		out[i] = c.toStatusSummary(p, base, n[p.ID])
	}
	return out, nil
}

func (c *Core) toStatusSummary(p store.StatusPage, base string, components int) apitypes.StatusPageSummary {
	return apitypes.StatusPageSummary{Slug: p.Slug, Title: p.Title, Published: p.Published, Components: components,
		URL: c.statusAddress(p, base), CreatedAt: p.CreatedAt, CreatedBy: p.CreatedBy}
}

func (c *Core) statusAddress(p store.StatusPage, base string) string {
	if p.Hostname != nil && p.VerifiedAt != nil {
		return c.controlURL(*p.Hostname)
	}
	if h := statusHostname(p.Slug, p.AddressKey, base); h != "" {
		return c.controlURL(h)
	}
	return ""
}

// CreateStatusPage makes an unpublished page. Organization admins.
func (c *Core) CreateStatusPage(ctx context.Context, a Actor, req apitypes.CreateStatusPageRequest) (apitypes.StatusPage, error) {
	if err := statusPagesIn(a, "making a status page"); err != nil {
		return apitypes.StatusPage{}, err
	}
	key, err := c.newStatusKey(ctx, 0, req.Slug, "")
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = req.Slug
	}
	var p store.StatusPage
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		n, err := q.CountOrgStatusPages(ctx, a.OrgID)
		if err != nil {
			return err
		}
		if n >= statusMaxPages {
			return conflict("the organization has %d status pages, the most it may have; remove one first (`dock status-page rm`)", n)
		}
		if err := takeStatusSlug(ctx, q, a.OrgID, req.Slug); err != nil {
			return err
		}
		p, err = q.CreateStatusPage(ctx, store.CreateStatusPageParams{OrgID: a.OrgID, Slug: req.Slug, AddressKey: key, Title: title, CreatedAt: now(), CreatedBy: a.Name})
		return err
	})
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	c.audit(ctx, a, "status_page.create", nil, nil, "status page "+p.Slug, "made status page "+p.Slug)
	c.statusPagesChanged(ctx)
	return c.statusPage(ctx, a, p)
}

func (c *Core) newStatusKey(ctx context.Context, page int64, slug, keep string) (string, error) {
	if err := validName("status page", slug); err != nil {
		return "", err
	}
	base, err := c.publicBase(ctx)
	if err != nil {
		return "", err
	}
	for i := range publicdomain.RandomTries {
		key := keep
		if i > 0 || key == "" {
			key = publicdomain.NewRandomPart()
		}
		host := statusHostname(slug, key, base)
		if host == "" {
			return key, nil
		}
		if err := c.checkStatusHost(ctx, host); CodeOf(err) == apitypes.CodeHostnameTaken {
			continue
		} else if err != nil {
			return "", err
		}
		if h, taken := c.statusPageHost(host); !taken || h.id == page {
			return key, nil
		}
	}
	return "", conflict("no free status page address after %d tries; try again", publicdomain.RandomTries)
}

func takeStatusSlug(ctx context.Context, q *store.Queries, org int64, slug string) error {
	if taken, err := q.StatusSlugTaken(ctx, store.StatusSlugTakenParams{OrgID: org, Slug: slug}); err != nil {
		return err
	} else if taken {
		return conflict("the organization has a status page called %s; pick another name", slug)
	}
	return q.ReleaseStatusOldSlug(ctx, store.ReleaseStatusOldSlugParams{OrgID: org, Slug: slug})
}

func (c *Core) checkStatusHost(ctx context.Context, host string) error {
	if host == "" {
		return nil
	}
	if host == c.cfg.Hooks.PublicHost || host == c.publicHost() || c.publicSite(host) != 0 {
		return errf(apitypes.CodeHostnameTaken, "%s is taken by Dock itself; pick another name", host)
	}
	switch _, err := c.store.GetDomainByHostname(ctx, host); {
	case err == nil:
		return errf(apitypes.CodeHostnameTaken, "%s is a service's domain; pick another name", host)
	case !store.IsNotFound(err):
		return err
	}
	return nil
}

// GetStatusPage is a page with its components' live status and history.
// Read scope.
func (c *Core) GetStatusPage(ctx context.Context, a Actor, slug string) (apitypes.StatusPage, error) {
	p, err := c.loadStatusPage(ctx, a, slug, apitypes.ScopeRead, "reading status pages")
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	return c.statusPage(ctx, a, p)
}

// UpdateStatusPage renames a page, changes its title and settings, and
// publishes or unpublishes it. Organization admins.
func (c *Core) UpdateStatusPage(ctx context.Context, a Actor, slug string, req apitypes.UpdateStatusPageRequest) (apitypes.StatusPage, error) {
	p, err := c.loadStatusPage(ctx, a, slug, apitypes.ScopeAdmin, "changing a status page")
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	if req.Slug != nil && *req.Slug != p.Slug {
		if p, err = c.renameStatusPage(ctx, a, p, *req.Slug); err != nil {
			return apitypes.StatusPage{}, err
		}
	}
	next := store.UpdateStatusPageParams{ID: p.ID, Title: p.Title, Published: p.Published, ShowUptime: p.ShowUptime, Drafts: p.Drafts}
	var changes []string
	if req.Title != nil {
		t := strings.TrimSpace(*req.Title)
		if t == "" {
			return apitypes.StatusPage{}, invalid("a status page's title can't be empty")
		}
		if t != p.Title {
			next.Title = t
			changes = append(changes, fmt.Sprintf("title %q", t))
		}
	}
	if req.ShowUptime != nil && *req.ShowUptime != p.ShowUptime {
		next.ShowUptime = *req.ShowUptime
		changes = append(changes, map[bool]string{true: "shows uptime", false: "hides uptime"}[next.ShowUptime])
	}
	if req.Drafts != nil && *req.Drafts != p.Drafts {
		next.Drafts = *req.Drafts
		changes = append(changes, map[bool]string{true: "alerts draft incidents", false: "alerts draft no incidents"}[next.Drafts])
	}
	if req.Hostname != nil {
		what, err := c.setStatusHostname(ctx, a, p, *req.Hostname)
		if err != nil {
			return apitypes.StatusPage{}, err
		}
		if what != "" {
			changes = append(changes, what)
			if p, err = c.store.GetStatusPageByID(ctx, p.ID); err != nil {
				return apitypes.StatusPage{}, err
			}
			next.Title, next.Published, next.ShowUptime, next.Drafts = p.Title, p.Published, p.ShowUptime, p.Drafts
			if req.Title != nil {
				next.Title = strings.TrimSpace(*req.Title)
			}
			if req.ShowUptime != nil {
				next.ShowUptime = *req.ShowUptime
			}
			if req.Drafts != nil {
				next.Drafts = *req.Drafts
			}

			if _, _, err := c.proveStatusHostname(ctx, p); err != nil {
				return apitypes.StatusPage{}, err
			}
		}
	}
	action := "status_page.update"
	if req.Published != nil && *req.Published != p.Published {
		next.Published = *req.Published
		if next.Published {
			base, err := c.publicBase(ctx)
			if err != nil {
				return apitypes.StatusPage{}, err
			}
			if base == "" {
				return apitypes.StatusPage{}, conflict("the control plane's server has no base domain, so a status page has no address; set one with `dock server update --base-domain`")
			}
			if err := c.checkStatusHost(ctx, statusHostname(p.Slug, p.AddressKey, base)); err != nil {
				return apitypes.StatusPage{}, err
			}
			action = "status_page.publish"
		} else {
			action = "status_page.unpublish"
		}
		changes = append(changes, strings.TrimPrefix(action, "status_page.")+"ed")
	}
	if len(changes) == 0 {
		return c.statusPage(ctx, a, p)
	}
	if p, err = c.store.UpdateStatusPage(ctx, next); err != nil {
		return apitypes.StatusPage{}, err
	}
	c.audit(ctx, a, action, nil, nil, "status page "+p.Slug, "status page "+p.Slug+": "+strings.Join(changes, ", "))
	c.statusPagesChanged(ctx)
	return c.statusPage(ctx, a, p)
}

// renameStatusPage gives a page a new name, checked like a new page's,
// and so a new generated address. The old name keeps naming the page in
// the API and its address redirects to the page's (ADR 0073, renaming),
// until another page takes it; a page keeps its statusOldSlugs newest.
// The custom hostname, components, incidents and hooks stay.
func (c *Core) renameStatusPage(ctx context.Context, a Actor, p store.StatusPage, slug string) (store.StatusPage, error) {

	key, err := c.newStatusKey(ctx, p.ID, slug, p.AddressKey)
	if err != nil {
		return p, err
	}
	old, oldKey := p.Slug, p.AddressKey
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if err := takeStatusSlug(ctx, q, p.OrgID, slug); err != nil {
			return err
		}
		var err error
		if p, err = q.SetStatusPageSlug(ctx, store.SetStatusPageSlugParams{Slug: slug, AddressKey: key, ID: p.ID}); err != nil {
			return err
		}
		if err := q.AddStatusOldSlug(ctx, store.AddStatusOldSlugParams{OrgID: p.OrgID, Slug: old, PageID: p.ID, AddressKey: oldKey, ChangedAt: now()}); err != nil {
			return err
		}
		return q.TrimStatusOldSlugs(ctx, store.TrimStatusOldSlugsParams{PageID: p.ID, Keep: statusOldSlugs})
	})
	if store.IsUnique(err) {
		return p, conflict("the organization has a status page called %s; pick another name", slug)
	}
	if err != nil {
		return p, err
	}
	summary := fmt.Sprintf("renamed status page %s to %s", old, slug)
	if base, err := c.publicBase(ctx); err == nil && base != "" {
		summary += fmt.Sprintf("; %s redirects to its new address", statusHostname(old, oldKey, base))
	}
	c.audit(ctx, a, "status_page.rename", nil, nil, "status page "+slug, summary)
	c.statusPagesChanged(ctx)
	return p, nil
}

// DeleteStatusPage removes a page and its components; its address
// answers 404 at once. Organization admins.
func (c *Core) DeleteStatusPage(ctx context.Context, a Actor, slug string) error {
	p, err := c.loadStatusPage(ctx, a, slug, apitypes.ScopeAdmin, "removing a status page")
	if err != nil {
		return err
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if err := q.SetStatusPageRecordAbsent(ctx, store.SetStatusPageRecordAbsentParams{UpdatedAt: now(), StatusPageID: &p.ID}); err != nil {
			return err
		}
		return q.DeleteStatusPage(ctx, p.ID)
	})
	if err != nil {
		return err
	}
	c.kickCloudflare()
	c.audit(ctx, a, "status_page.delete", nil, nil, "status page "+p.Slug, "removed status page "+p.Slug)
	c.statusPagesChanged(ctx)
	c.maintenanceChanged(ctx)
	return nil
}

type statusCandidate struct {
	serviceID, projectID, envID int64
	checks                      []int64
}

type statusSource struct{ service, check *int64 }

// SetStatusComponents replaces a page's components with the list given,
// in order. Sources name services (project/environment/service) or
// uptime checks of the org; previews are refused. Organization admins.
func (c *Core) SetStatusComponents(ctx context.Context, a Actor, slug string, req apitypes.SetStatusComponentsRequest) (apitypes.StatusPage, error) {
	p, err := c.loadStatusPage(ctx, a, slug, apitypes.ScopeAdmin, "changing a status page's components")
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	if len(req.Components) > statusMaxComponents {
		return apitypes.StatusPage{}, invalid("a status page has at most %d components", statusMaxComponents)
	}
	rows, err := c.store.ListStatusSourceCandidates(ctx, a.OrgID)
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	byName := map[string]*statusCandidate{}
	checkSvc := map[int64]int64{}
	for _, r := range rows {
		key := r.Project + "/" + r.Environment + "/" + r.Service
		cand := byName[key]
		if cand == nil {
			cand = &statusCandidate{serviceID: r.ServiceID, projectID: r.ProjectID, envID: r.EnvironmentID}
			byName[key] = cand
		}
		if r.CheckID != 0 {
			cand.checks = append(cand.checks, r.CheckID)
			checkSvc[r.CheckID] = r.ServiceID
		}
	}

	outside, err := c.store.ListOutsideUptimeChecks(ctx, a.OrgID)
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	for _, r := range outside {
		checkSvc[r.ID] = 0
	}
	comps := make([][]statusSource, len(req.Components))
	seen := map[string]bool{}
	for i, in := range req.Components {
		name := strings.TrimSpace(in.Name)
		if name == "" {
			return apitypes.StatusPage{}, invalid("component %d has no name; give it the name the public should see", i+1)
		}
		if seen[strings.ToLower(name)] {
			return apitypes.StatusPage{}, invalid("two components are called %q; names on a page are unique", name)
		}
		seen[strings.ToLower(name)] = true
		if len(in.Sources) > statusMaxSources {
			return apitypes.StatusPage{}, invalid("component %q has %d sources; at most %d", name, len(in.Sources), statusMaxSources)
		}
		for _, s := range in.Sources {
			switch {
			case (s.Service == "") == (s.Check == 0):
				return apitypes.StatusPage{}, invalid("a source of %q names a service (project/environment/service) or an uptime check, one of the two", name)
			case s.Service != "":
				cand := byName[s.Service]
				if cand == nil {
					return apitypes.StatusPage{}, notFound("component %q: no live service %s in the organization (preview environments can't be on a status page); name it project/environment/service", name, s.Service)
				}
				id := cand.serviceID
				comps[i] = append(comps[i], statusSource{service: &id})
			default:
				if _, ok := checkSvc[s.Check]; !ok {
					return apitypes.StatusPage{}, notFound("component %q: no uptime check %d on a live service of the organization or outside Dock (preview environments can't be on a status page); `dock uptime list` shows a service's, `dock uptime list --outside` the organization's", name, s.Check)
				}
				id := s.Check
				comps[i] = append(comps[i], statusSource{check: &id})
			}
		}
	}
	old, err := c.store.ListStatusComponents(ctx, p.ID)
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	keep, err := keptComponents(old, req.Components, p.Slug)
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	envs := map[int64]int64{}
	for _, cand := range byName {
		envs[cand.serviceID] = cand.envID
	}
	if err := c.checkAddedSources(ctx, a, p, keep, comps, func(s statusSource) int64 {
		if s.service != nil {
			return envs[*s.service]
		}
		return envs[checkSvc[*s.check]]
	}); err != nil {
		return apitypes.StatusPage{}, err
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		for _, o := range old {
			if !slices.Contains(keep, o.ID) {
				if err := q.DeleteStatusComponent(ctx, o.ID); err != nil {
					return err
				}
			}
		}
		for i, in := range req.Components {
			auto := in.Auto == nil || *in.Auto
			grp, name, desc := strings.TrimSpace(in.Group), strings.TrimSpace(in.Name), strings.TrimSpace(in.Description)
			id := keep[i]
			if id != 0 {
				if err := q.UpdateStatusComponent(ctx, store.UpdateStatusComponentParams{ID: id, Position: int64(i),
					Grp: grp, Name: name, Description: desc, Auto: auto}); err != nil {
					return err
				}
				if err := q.DeleteStatusSources(ctx, id); err != nil {
					return err
				}
			} else {
				comp, err := q.CreateStatusComponent(ctx, store.CreateStatusComponentParams{PageID: p.ID, Position: int64(i),
					Grp: grp, Name: name, Description: desc, Auto: auto})
				if err != nil {
					return err
				}
				id = comp.ID
			}
			for _, s := range comps[i] {
				if err := q.CreateStatusSource(ctx, store.CreateStatusSourceParams{ComponentID: id, ServiceID: s.service, CheckID: s.check}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	c.audit(ctx, a, "status_page.components", nil, nil, "status page "+p.Slug, "status page "+p.Slug+": "+componentsDiff(old, req.Components))
	c.statusPagesChanged(ctx)
	c.maintenanceChanged(ctx)
	return c.statusPage(ctx, a, p)
}

func keptComponents(old []store.StatusComponent, next []apitypes.StatusComponentInput, slug string) ([]int64, error) {
	byID := make(map[int64]bool, len(old))
	byName := make(map[string]int64, len(old))
	for _, o := range old {
		byID[o.ID] = true
		byName[strings.ToLower(o.Name)] = o.ID
	}
	keep := make([]int64, len(next))
	used := map[int64]bool{}
	for i, in := range next {
		id := in.ID
		switch {
		case id != 0 && !byID[id]:
			return nil, notFound("status page %s has no component %d; leave the id out to add one", slug, id)
		case id == 0:
			if n, ok := byName[strings.ToLower(strings.TrimSpace(in.Name))]; ok && !used[n] {
				id = n
			}
		}
		if id != 0 && used[id] {
			return nil, invalid("component %d is listed twice", id)
		}
		used[id] = id != 0
		keep[i] = id
	}
	return keep, nil
}

func componentsDiff(old []store.StatusComponent, next []apitypes.StatusComponentInput) string {
	was := map[string]bool{}
	for _, c := range old {
		was[c.Name] = true
	}
	var added, kept []string
	for _, c := range next {
		n := strings.TrimSpace(c.Name)
		if was[n] {
			kept = append(kept, n)
			delete(was, n)
		} else {
			added = append(added, n)
		}
	}
	parts := []string{fmt.Sprintf("%d components", len(next))}
	if len(added) > 0 {
		parts = append(parts, "added "+strings.Join(added, ", "))
	}
	if len(was) > 0 {
		var removed []string
		for _, c := range old {
			if was[c.Name] {
				removed = append(removed, c.Name)
			}
		}
		parts = append(parts, "removed "+strings.Join(removed, ", "))
	}
	if len(kept) > 0 && len(added) == 0 && len(was) == 0 {
		parts = append(parts, "changed or reordered")
	}
	return strings.Join(parts, "; ")
}

// ListStatusSourceCandidates are the services and uptime checks a
// component may be built from: the org's live services outside
// previews, those the actor can see. Read scope.
func (c *Core) ListStatusSourceCandidates(ctx context.Context, a Actor) ([]apitypes.StatusSourceCandidate, error) {
	if err := a.require(apitypes.ScopeRead, "reading status pages"); err != nil {
		return nil, err
	}
	rows, err := c.store.ListStatusSourceCandidates(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	out := []apitypes.StatusSourceCandidate{}
	for _, r := range rows {
		if !a.canSee(a.OrgID, r.ProjectID, r.EnvironmentID) {
			continue
		}
		name := r.Project + "/" + r.Environment + "/" + r.Service
		if n := len(out); n == 0 || out[n-1].Service != name {
			out = append(out, apitypes.StatusSourceCandidate{Service: name, Checks: []apitypes.StatusCheckCandidate{}})
		}
		if r.CheckID != 0 {
			last := &out[len(out)-1]
			last.Checks = append(last.Checks, apitypes.StatusCheckCandidate{ID: r.CheckID, URL: r.CheckUrl})
		}
	}
	return out, nil
}

type pagesHost struct{ c *Core }

var _ status.Host = pagesHost{}

func (h pagesHost) Asleep(envID int64) bool { return h.c.isAsleep(envID) }
func (h pagesHost) Health(serviceID int64) apitypes.ComponentStatus {
	return h.c.serviceHealth(serviceID)
}

func (c *Core) serviceHealth(serviceID int64) apitypes.ComponentStatus {
	if _, open := c.alerting.Open("crash:" + alertServiceKey(serviceID, "", "", "")); open {
		return apitypes.StatusPartialOutage
	}
	if _, open := c.alerting.Open(healthAlertKey(serviceID)); open {
		return apitypes.StatusDegraded
	}
	return ""
}

func (c *Core) statusPage(ctx context.Context, a Actor, p store.StatusPage) (apitypes.StatusPage, error) {
	base, err := c.publicBase(ctx)
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	t := now()
	incs, err := c.pages.Incidents(ctx, p.ID, time.Unix(status.Since(t), 0))
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	comps, err := c.pages.Compute(ctx, p, func(project, env int64) bool { return a.canSee(p.OrgID, project, env) }, t, incs)
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	out := apitypes.StatusPage{StatusPageSummary: c.toStatusSummary(p, base, len(comps)), BaseDomain: base, Address: statusHostname(p.Slug, p.AddressKey, base), ShowUptime: p.ShowUptime, Drafts: p.Drafts,
		Status: status.PageStatus(comps), Components: make([]apitypes.StatusComponent, len(comps)), Incidents: make([]apitypes.StatusIncident, len(incs))}
	if out.Hostname, err = c.statusHostnameView(ctx, p, base); err != nil {
		return apitypes.StatusPage{}, err
	}
	url := ""
	if p.Published {
		url = out.URL
	}
	for i, inc := range incs {
		out.Incidents[i] = toStatusIncident(a, inc, p.Slug, url)
	}
	for i, cc := range comps {
		out.Components[i] = apitypes.StatusComponent{ID: cc.Row.ID, Name: cc.Row.Name, Group: cc.Row.Grp, Description: cc.Row.Description,
			Auto: cc.Row.Auto, Status: cc.Status, Sources: cc.Sources, Uptime: cc.Uptime, Days: cc.Days}
	}
	return out, nil
}

// PublicStatusPage is what the published page with ID id shows anyone
// (status.Service.PublicPage).
func (c *Core) PublicStatusPage(ctx context.Context, id int64) (apitypes.PublicStatusPage, error) {
	return c.pages.PublicPage(ctx, id)
}
