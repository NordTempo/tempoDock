// Package inject is Caddy's dock_inject handler (ADR 0106): it adds Dock
// Analytics' script tag to the HTML pages of the hostnames it is given, so
// an app counts visits without adding the tag itself.
//
// Dock renders it into a route's handler chain, in front of the
// service's reverse_proxy:
//
//	{"handler": "dock_inject", "hosts": ["example.com"], "src": "/_dock/a/s.js"}
//
// Only page loads change: a GET for a document (Sec-Fetch-Dest document,
// iframe or none sent) on one of the hosts, answered 200 with text/html
// that isn't compressed, marked no-transform or barred by its
// Content-Security-Policy. The tag goes right after the opening <head>
// tag, found within the first maxScan bytes, and the page is streamed
// through, never held whole. The upstream is asked for an uncompressed
// page, which is gzipped here when the visitor takes gzip.
//
// A changed page's ETag gets a -dock suffix, and a revalidation passes the
// upstream only tags with it (taken off again): a page a browser kept from
// before the script was added is sent again whole, with the script, never
// confirmed with a 304. If-Modified-Since never reaches the upstream, and
// changed pages lose Last-Modified, for the same reason.
package inject

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/klauspost/compress/gzip"
)

func init() {
	caddy.RegisterModule(Handler{})
}

const maxScan = 16 << 10

const gzipLevel = 5

// Handler adds the script tag to pages on Hosts.
type Handler struct {
	// Hosts are the hostnames whose pages get the script; requests for
	// other hosts pass through untouched. A wildcard, *.example.com,
	// covers every name one level under example.com.
	Hosts []string `json:"hosts,omitempty"`
	// Src is the script's address, a path on the page's own host.
	Src string `json:"src,omitempty"`

	hosts map[string]bool

	under map[string]bool
}

// CaddyModule registers the handler as http.handlers.dock_inject.
func (Handler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.dock_inject",
		New: func() caddy.Module { return new(Handler) },
	}
}

// Provision indexes Hosts.
func (h *Handler) Provision(caddy.Context) error {
	h.hosts = make(map[string]bool, len(h.Hosts))
	for _, host := range h.Hosts {
		host = strings.ToLower(host)
		if parent, ok := strings.CutPrefix(host, "*."); ok {
			if h.under == nil {
				h.under = map[string]bool{}
			}
			h.under[parent] = true
			continue
		}
		h.hosts[host] = true
	}
	return nil
}

// Validate refuses a Src that isn't a plain path: it goes into an HTML
// attribute as it is.
func (h *Handler) Validate() error {
	if !strings.HasPrefix(h.Src, "/") || strings.ContainsAny(h.Src, "\"'<> &") {
		return errors.New("dock_inject: src must be a path like /_dock/a/s.js")
	}
	return nil
}

// ServeHTTP passes the request on, rewriting the response of a page load.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	if !h.ours(r) || r.Method != http.MethodGet {
		return next.ServeHTTP(w, r)
	}
	if !pageLoad(r) {

		return next.ServeHTTP(&varyWriter{ResponseWriter: w}, r)
	}
	gz := acceptsGzip(r.Header.Values("Accept-Encoding"))

	r.Header.Del("Accept-Encoding")
	r.Header.Del("If-Modified-Since")
	if tags := upstreamTags(r.Header.Values("If-None-Match")); tags != "" {
		r.Header.Set("If-None-Match", tags)
	} else {
		r.Header.Del("If-None-Match")
	}
	iw := &writer{ResponseWriter: w, src: h.Src, gzip: gz}
	err := next.ServeHTTP(iw, r)
	if cerr := iw.close(); err == nil {
		err = cerr
	}
	return err
}

func pageLoad(r *http.Request) bool {
	if r.Header.Get("Range") != "" || r.Header.Get("Upgrade") != "" {
		return false
	}

	switch r.Header.Get("Sec-Fetch-Dest") {
	case "", "document", "iframe":
		return true
	}
	return false
}

func (h *Handler) ours(r *http.Request) bool {
	host := r.Host
	if hp, _, err := net.SplitHostPort(host); err == nil {
		host = hp
	}
	host = strings.ToLower(host)
	if h.hosts[host] {
		return true
	}
	_, parent, ok := strings.Cut(host, ".")
	return ok && h.under[parent]
}

type writer struct {
	http.ResponseWriter
	src  string
	gzip bool

	wroteHeader bool
	rewrite     bool
	tag         []byte
	searching   bool
	held        []byte
	from        int
	out         io.Writer
	zw          *gzip.Writer
}

type varyWriter struct {
	http.ResponseWriter
	done bool
}

// WriteHeader adds the Vary at the final status.
func (w *varyWriter) WriteHeader(code int) {
	if code >= 200 && !w.done {
		w.done = true
		if hdr := w.Header(); isHTML(hdr.Get("Content-Type")) && !hasToken(hdr.Values("Vary"), "Sec-Fetch-Dest") {
			hdr.Add("Vary", "Sec-Fetch-Dest")
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write passes the body on, after the status.
func (w *varyWriter) Write(p []byte) (int, error) {
	if !w.done {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// Unwrap lets http.ResponseController reach the connection underneath.
func (w *varyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

var gzips sync.Pool

// WriteHeader decides whether the response is a page that gets the tag
// and fixes its headers for that.
func (w *writer) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	if code < 200 {

		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.wroteHeader = true
	hdr := w.Header()
	w.out = w.ResponseWriter
	if code == http.StatusNotModified {

		if etag := hdr.Get("ETag"); etag != "" {
			hdr.Set("ETag", dockTag(etag))
		}
		w.ResponseWriter.WriteHeader(code)
		return
	}
	nonce, allowed := cspNonce(hdr.Values("Content-Security-Policy"))
	w.rewrite = code == http.StatusOK && allowed && isHTML(hdr.Get("Content-Type")) &&
		hdr.Get("Content-Encoding") == "" && !hasToken(hdr.Values("Cache-Control"), "no-transform")
	if w.rewrite {
		w.searching = true
		w.tag = scriptTag(w.src, nonce)
		hdr.Del("Content-Length")
		hdr.Del("Accept-Ranges")
		if etag := hdr.Get("ETag"); etag != "" {
			hdr.Set("ETag", dockTag(etag))
		}
		hdr.Del("Last-Modified")
		for _, v := range []string{"Accept-Encoding", "Sec-Fetch-Dest"} {
			if !hasToken(hdr.Values("Vary"), v) {
				hdr.Add("Vary", v)
			}
		}
		if w.gzip {
			hdr.Set("Content-Encoding", "gzip")
			zw, _ := gzips.Get().(*gzip.Writer)
			if zw == nil {
				zw, _ = gzip.NewWriterLevel(w.ResponseWriter, gzipLevel)
			} else {
				zw.Reset(w.ResponseWriter)
			}
			w.zw = zw
			w.out = zw
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write passes the body on, putting the tag in after the opening <head>
// tag.
func (w *writer) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if !w.searching {
		return w.out.Write(p)
	}

	buf := p
	if len(w.held) > 0 {
		w.held = append(w.held, p...)
		buf = w.held
	}
	end, from := headEnd(buf[:min(len(buf), maxScan)], w.from)
	switch {
	case end >= 0:
		return len(p), w.release(buf[:end], w.tag, buf[end:])
	case len(buf) >= maxScan:
		return len(p), w.release(buf)
	}
	if len(w.held) == 0 {
		w.held = append([]byte(nil), p...)
	}
	w.from = from
	return len(p), nil
}

func (w *writer) release(parts ...[]byte) error {
	w.searching = false
	for _, b := range parts {
		if _, err := w.out.Write(b); err != nil {
			return err
		}
	}
	w.held = nil
	return nil
}

// FlushError sends what there is: a page that flushes part of its body
// before its <head> tag goes out unchanged.
func (w *writer) FlushError() error {

	if w.searching && len(w.held) > 0 {
		if err := w.release(w.held); err != nil {
			return err
		}
	}
	if w.zw != nil {
		if err := w.zw.Flush(); err != nil {
			return err
		}
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap lets http.ResponseController reach the connection underneath.
func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *writer) close() error {
	var err error
	if w.searching {
		err = w.release(w.held)
	}
	if w.zw != nil {
		if cerr := w.zw.Close(); err == nil {
			err = cerr
		}
		w.zw.Reset(io.Discard)
		gzips.Put(w.zw)
		w.zw = nil
	}
	return err
}

func headEnd(b []byte, from int) (end, next int) {
	for i := from; i < len(b); i++ {
		if b[i] != '<' {
			continue
		}
		if len(b)-i < 6 {
			return -1, i
		}
		if string(b[i+1:i+4]) == "!--" {
			e := bytes.Index(b[i+4:], []byte("-->"))
			if e < 0 {
				return -1, i
			}
			i += 4 + e + 2
			continue
		}
		if !strings.EqualFold(string(b[i+1:i+5]), "head") || !endsName(b[i+5]) {
			continue
		}
		var quote byte
		for j := i + 5; j < len(b); j++ {
			switch c := b[j]; {
			case quote != 0:
				if c == quote {
					quote = 0
				}
			case c == '"' || c == '\'':
				quote = c
			case c == '>':
				return j + 1, i
			}
		}
		return -1, i
	}
	return -1, len(b)
}

func endsName(c byte) bool {
	switch c {
	case '>', ' ', '\t', '\n', '\r', '\f', '/':
		return true
	}
	return false
}

func scriptTag(src, nonce string) []byte {
	t := `<script src="` + src + `" defer data-dock-auto`
	if nonce != "" {
		t += ` nonce="` + nonce + `"`
	}
	return []byte(t + `></script>`)
}

func isHTML(ct string) bool {
	mt, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(mt), "text/html")
}

func hasToken(values []string, token string) bool {
	for _, v := range values {
		for t := range strings.SplitSeq(v, ",") {
			t, _, _ = strings.Cut(t, "=")
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

func acceptsGzip(values []string) bool {
	named, star := 0, 0
	for _, v := range values {
		for t := range strings.SplitSeq(v, ",") {
			name, params, _ := strings.Cut(t, ";")
			name = strings.TrimSpace(name)
			q := strings.ReplaceAll(params, " ", "")
			took := 2
			if q == "q=0" || strings.HasPrefix(q, "q=0.") && strings.Trim(q[4:], "0") == "" {
				took = 1
			}
			switch {
			case strings.EqualFold(name, "gzip"):
				named = took
			case name == "*":
				star = took
			}
		}
	}
	if named != 0 {
		return named == 2
	}
	return star == 2
}

func dockTag(etag string) string {
	v := strings.TrimPrefix(etag, "W/")
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return ""
	}
	return `W/"` + v[1:len(v)-1] + `-dock"`
}

func upstreamTags(values []string) string {
	var out []string
	for _, v := range values {
		for _, t := range splitTags(v) {
			if inner, ok := strings.CutPrefix(t, `W/"`); ok && strings.HasSuffix(inner, `-dock"`) {
				out = append(out, `W/"`+strings.TrimSuffix(inner, `-dock"`)+`"`)
			}
		}
	}
	return strings.Join(out, ", ")
}

func splitTags(v string) []string {
	var out []string
	start, quoted := 0, false
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '"':
			quoted = !quoted
		case ',':
			if !quoted {
				out = append(out, strings.TrimSpace(v[start:i]))
				start = i + 1
			}
		}
	}
	return append(out, strings.TrimSpace(v[start:]))
}

var (
	_ caddy.Provisioner           = (*Handler)(nil)
	_ caddy.Validator             = (*Handler)(nil)
	_ caddyhttp.MiddlewareHandler = (*Handler)(nil)
)
