package sites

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
	"github.com/NordTempo/tempoDock/internal/datapanel"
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
	siteAssetMax = 8 << 20

	siteAssetsAtOnce = 8

	siteAssetWait = 10 * time.Second
)

var siteAssetTypes = []string{
	"application/font-woff", "application/font-woff2", "application/vnd.ms-fontobject",
	"application/x-font-otf", "application/x-font-ttf", "application/x-font-woff",
}

// AssetSlot waits for one of the slots replay assets are fetched in,
// at most a few seconds, and returns the function that frees it. Asset
// takes it; the caller frees it only if it doesn't get that far.
func (s *Service) AssetSlot(ctx context.Context) (release func(), err error) {
	select {
	case s.checks.assets <- struct{}{}:
	case <-time.After(siteAssetWait):
		return nil, datapanel.Errorf(apitypes.CodeRateLimited, "Dock is loading %d replay images already; try again in a few seconds", siteAssetsAtOnce)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return func() { <-s.checks.assets }, nil
}

// Asset fetches an image or font of one of the site's pages for its
// replays: raw must be an http or https URL on one of the site's
// hostnames. release frees the slot AssetSlot gave: the returned body's
// Close calls it, and Asset itself when it fails. The caller closes the
// body.
func (s *Service) Asset(ctx context.Context, site Site, raw string, release func()) (_ io.ReadCloser, _ string, err error) {
	defer func() {
		if err != nil {
			release()
		}
	}()
	names, err := s.hostnames(ctx, site)
	if err != nil {
		return nil, "", err
	}
	var service int64
	if site.Row.ServiceID != nil {
		service = *site.Row.ServiceID
	}
	return s.fetchAsset(ctx, service, names, raw, release)
}

func (s *Service) fetchAsset(ctx context.Context, service int64, hosts []string, raw string, release func()) (io.ReadCloser, string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return nil, "", invalid("%q isn't an http or https address", raw)
	}
	host := strings.ToLower(u.Host)
	if !slices.Contains(hosts, host) {
		if !slices.Contains(hosts, wildcardOf(host)) {
			return nil, "", notFound("%s isn't one of the site's hostnames; a replay loads images only from those", u.Host)
		}
		switch d, err := s.d.Store.GetDomainByHostname(ctx, strings.ToLower(u.Hostname())); {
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
	res, err := s.checks.client.Do(req)
	if err != nil {
		return nil, "", notFound("can't load %s from this server: %s", u.Host, s.errorLine(err))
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

func assetType(typ string) bool {
	return strings.HasPrefix(typ, "image/") || strings.HasPrefix(typ, "font/") || slices.Contains(siteAssetTypes, typ)
}

// wildcardOf is the wildcard domain that covers host, one label up.
func wildcardOf(host string) string {
	_, parent, _ := strings.Cut(host, ".")
	return "*." + parent
}
