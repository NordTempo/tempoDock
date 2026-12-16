package storagecheck

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// WebDAV is a WebDAV folder and how to sign in to it.
type WebDAV struct {
	// URL is the folder's, http or https.
	URL            string
	User, Password string
}

// CheckWebDAV asks w's folder for its properties (PROPFIND, depth 0), so
// a wrong URL, user or password fails here and not in the first backup.
// ctx bounds it.
func CheckWebDAV(ctx context.Context, client *http.Client, w WebDAV) error {
	if err := ValidWebDAVURL(w.URL); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", strings.TrimRight(w.URL, "/")+"/", strings.NewReader(
		`<?xml version="1.0"?><d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/></d:prop></d:propfind>`))
	if err != nil {
		return err
	}
	req.Header.Set("Depth", "0")
	req.Header.Set("Content-Type", "application/xml")
	req.SetBasicAuth(w.User, w.Password)
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := noRedirect.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%s didn't answer in time", w.URL)
		}
		return fmt.Errorf("can't reach %s: %w", w.URL, err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	_ = res.Body.Close()
	switch res.StatusCode {
	case http.StatusMultiStatus:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return &RefusedError{fmt.Sprintf("%s refused user %s with that password (%s)", w.URL, w.User, res.Status)}
	case http.StatusNotFound:
		return fmt.Errorf("there is no folder at %s; create it first", w.URL)
	case http.StatusMethodNotAllowed:
		return fmt.Errorf("%s isn't a WebDAV folder (PROPFIND not allowed)", w.URL)
	}
	if loc := res.Header.Get("Location"); res.StatusCode/100 == 3 && loc != "" {
		return fmt.Errorf("%s redirects to %s; give the folder's own URL", w.URL, loc)
	}
	return fmt.Errorf("%s answered %s, not a WebDAV folder's listing", w.URL, res.Status)
}

// ValidWebDAVURL checks a WebDAV folder's URL: http or https with a host.
func ValidWebDAVURL(u string) error {
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "https" && p.Scheme != "http") || p.Host == "" || p.User != nil || p.RawQuery != "" || p.Fragment != "" {
		return fmt.Errorf("%q isn't a WebDAV folder's URL like https://cloud.example.com/remote.php/dav/files/dock", u)
	}
	return nil
}
