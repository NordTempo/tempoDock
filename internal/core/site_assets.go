package core

import (
	"context"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/version"
)

// A replay's images and fonts (ADR 0124). The console's
// Content-Security-Policy keeps its pages, the replay's frame included,
// from loading anything from other hosts, so a recorded page's images
// and fonts never showed. The player asks for them here instead, and
// the daemon fetches them from the site's own hostnames with the
// tracking check's guarded client: public addresses only, no redirects,
// streamed and capped, within the client's 5 seconds.

const (
	// siteAssetMax caps one image or font; a larger one is refused when
	// its length is known, cut off when it isn't.
	siteAssetMax = 8 << 20
	// siteAssetsAtOnce caps the fetches in flight across all sites; more
	// wait their turn, so a replay with many images can't pile up
	// connections on the daemon or the site.
	siteAssetsAtOnce = 8
	// siteAssetWait is how long a fetch waits for a slot before it gives
	// up, so waiting requests can't pile up behind a busy daemon.
	siteAssetWait = 10 * time.Second
)

// siteAssetTypes are the media types a replay may load: images and fonts.
// SVG is an image here too; the API's own policy keeps its scripts from
// running when it is opened directly.
var siteAssetTypes = []string{
	"application/font-woff", "application/font-woff2", "application/vnd.ms-fontobject",
	"application/x-font-otf", "application/x-font-ttf", "application/x-font-woff",
}

// SiteAsset fetches an image or font of one of the site's pages for its
// replays: raw must be an http or https URL on one of the site's
// hostnames. The caller closes the body. Scope: read, and the replays
// permission, as the replays themselves. Access is checked before it
// waits for a fetch slot, so a caller who can't read the site never
// queues, and again with the hostnames once it has one, so a site moved
// or renamed during the wait isn't fetched for. The caller's grants are
// the ones its request was authenticated with, as for every request; a
// wait is short, as each fetch ahead holds its slot for 30 seconds at
// most (the API's write deadline).
func (c *Core) SiteAsset(ctx context.Context, a Actor, project, name, raw string) (_ io.ReadCloser, _ string, err error) {
	if _, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "watching a site's replays"); err != nil {
		return nil, "", err
	}
	select {
	case c.tracking.assets <- struct{}{}:
	case <-time.After(siteAssetWait):
		return nil, "", errf(apitypes.CodeRateLimited, "Dock is loading %d replay images already; try again in a few seconds", siteAssetsAtOnce)
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	release := func() { <-c.tracking.assets }
	defer func() {
		if err != nil {
			release()
		}
	}()
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "watching a site's replays")
	if err != nil {
		return nil, "", err
	}
	// The demo's sites aren't real hosts, and the demo connects nowhere a
	// visitor points it.
	if c.Demo() {
		return nil, "", notFound("the demo's sites aren't real, so its replays load no images")
	}
	hosts, err := c.store.ListSiteHostnames(ctx, []int64{s.site.ID})
	if err != nil {
		return nil, "", err
	}
	names := make([]string, 0, len(hosts))
	for _, h := range hosts {
		// Only the environment the caller was allowed to read.
		if h.EnvironmentID == s.site.EnvironmentID {
			names = append(names, h.Hostname)
		}
	}
	var service int64
	if s.site.ServiceID != nil {
		service = *s.site.ServiceID
	}
	return c.fetchSiteAsset(ctx, service, names, raw, release)
}

// fetchSiteAsset fetches raw when it is on one of hosts (a hostname, a
// wildcard domain covering it, or host:port in tests), and returns its
// body and media type. A host under a wildcard that is another
// service's own domain isn't the site's: that service's address may be
// one only Dock reaches. It holds a fetch slot that release frees: when
// the body is closed, or on an error the caller frees it.
func (c *Core) fetchSiteAsset(ctx context.Context, service int64, hosts []string, raw string, release func()) (io.ReadCloser, string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return nil, "", invalid("%q isn't an http or https address", raw)
	}
	host := strings.ToLower(u.Host)
	if !slices.Contains(hosts, host) {
		if !slices.Contains(hosts, wildcardOf(host)) {
			return nil, "", notFound("%s isn't one of the site's hostnames; a replay loads images only from those", u.Host)
		}
		switch d, err := c.store.GetDomainByHostname(ctx, strings.ToLower(u.Hostname())); {
		case err == nil && d.ServiceID != service:
			return nil, "", notFound("%s is another service's domain; a replay loads images only from the site's", u.Host)
		case err != nil && !store.IsNotFound(err):
			return nil, "", err
		}
	}
	u.Fragment = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", invalid("%q isn't an http or https address", raw)
	}
	req.Header.Set("Accept", "image/*,font/*")
	req.Header.Set("User-Agent", "dock-replay/"+version.Version)
	res, err := c.tracking.client.Do(req)
	if err != nil {
		return nil, "", notFound("can't load %s from this server: %s", u.Host, c.errorLine(err))
	}
	fail := func(format string, args ...any) (io.ReadCloser, string, error) {
		_ = res.Body.Close()
		return nil, "", notFound(format, args...)
	}
	if res.StatusCode != http.StatusOK {
		return fail("%s answered %d", u.Host, res.StatusCode)
	}
	if res.ContentLength > siteAssetMax {
		return fail("%s is %d MB; a replay loads images up to %d MB", u.Path, res.ContentLength>>20, siteAssetMax>>20)
	}
	typ, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if !assetType(typ) {
		return fail("%s is %s, not an image or font", u.Path, strconv.Quote(typ))
	}
	return &assetBody{Reader: io.LimitReader(res.Body, siteAssetMax), body: res.Body, release: release}, typ, nil
}

// assetBody is a fetched asset's body, capped at siteAssetMax, that
// gives its fetch slot back when closed.
type assetBody struct {
	io.Reader
	body    io.Closer
	release func()
	once    sync.Once
}

// Close closes the response and frees its slot, once.
func (b *assetBody) Close() error {
	err := b.body.Close()
	b.once.Do(b.release)
	return err
}

// assetType reports whether a replay may load a response of media type
// typ: an image or a font.
func assetType(typ string) bool {
	return strings.HasPrefix(typ, "image/") || strings.HasPrefix(typ, "font/") || slices.Contains(siteAssetTypes, typ)
}
