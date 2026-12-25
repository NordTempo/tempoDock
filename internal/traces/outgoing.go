package traces

import (
	"cmp"
	"context"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/sorted"
)

type outgoing struct {
	mu    sync.Mutex
	by    map[outgoingRelease]*outgoingRequests
	hosts int
	paths int
}

type outgoingRelease struct{ service, release int64 }

type outgoingRequests struct {
	hosts map[string]*outgoingHost
	paths int
}

type outgoingHost struct {
	node.OutgoingHost
	answers map[int]uint64
	paths   map[outgoingPath]*[2]uint64
}

type outgoingPath struct{ method, path string }

type outgoingCall struct {
	trace        [16]byte
	span, parent uint64
	host         string
	outgoingPath
	status   int
	failed   bool
	duration time.Duration
}

// outgoingOf is the HTTP request to another site a client span says its
// app made, and whether it is one: calls to databases, to the machine
// itself and to names without a dot (Dock's own services) aren't.
func outgoingOf(sp *rawSpan, s *analytics.Span) (outgoingCall, bool) {
	if s.Kind != analytics.SpanClient || s.Method == "" {
		return outgoingCall{}, false
	}
	var full, path, server, port, scheme string
	for _, a := range sp.attrs {
		v := a.val.s
		switch a.key {
		case "db.system", "db.system.name":
			return outgoingCall{}, false
		case "url.full", "http.url":
			full = v
		case "url.path", "http.target":
			path = v
		case "url.scheme", "http.scheme":
			scheme = v
		case "server.address", "net.peer.name", "http.host":
			if server == "" || a.key == "server.address" {
				server = v
			}
		case "server.port", "net.peer.port":
			if a.val.kind == valueInt {
				port = strconv.FormatInt(a.val.i, 10)
			} else {
				port = v
			}
		}
	}
	if u, err := url.Parse(full); err == nil && u.Host != "" {
		scheme, server, port, path = u.Scheme, u.Hostname(), u.Port(), u.EscapedPath()
	} else if h, p, err := net.SplitHostPort(server); err == nil {
		server, port = h, p
	}
	host, ok := outgoingHostname(server, scheme, port)
	if !ok {
		return outgoingCall{}, false
	}
	return outgoingCall{
		// A copy: the host is part of the span's URL, which may be the
		// size of the body.
		trace: sp.traceID, span: sp.spanID, parent: sp.parentID, host: strings.Clone(host), status: s.HTTPStatus,
		outgoingPath: outgoingPath{outgoingMethod(s.Method), outgoingPathOf(path)},
		failed:       s.HTTPStatus >= 500 || s.HTTPStatus == 0 && s.Status == analytics.StatusError,
		duration:     time.Duration(s.Duration) * time.Microsecond,
	}, true
}

func outgoingHostname(host, scheme, port string) (string, bool) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.IsLoopback() || ip.IsUnspecified() {
			return "", false
		}
		host = ip.WithZone("").String()
		if ip.Is6() {
			host = "[" + host + "]"
		}
	} else {
		plain := func(c rune) bool {
			return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_'
		}
		if !strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") || len(host) > 253 ||
			strings.ContainsFunc(host, func(c rune) bool { return !plain(c) }) {
			return "", false
		}
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || n == 443 && scheme != "http" || n == 80 && scheme != "https" {
		return host, true
	}
	return host + ":" + strconv.FormatUint(n, 10), true
}

func outgoingMethod(m string) string {
	for _, known := range [...]string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		if strings.EqualFold(m, known) {
			return known
		}
	}
	return "OTHER"
}

// outgoingPathOf is a path with every segment that may be an ID, a key or
// a name of someone replaced by :id. It takes more for one than incoming
// paths do: other sites put tokens in their paths
// (/bot123:AbC/sendMessage).
func outgoingPathOf(path string) string {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	if path == "" {
		return "/"
	}
	var b strings.Builder
	for i, seg := range strings.Split(path, "/") {
		if i > 0 {
			b.WriteByte('/')
		}
		if secretLike(seg) {
			seg = ":id"
		}
		if b.Len()+len(seg) > node.MaxOutgoingPathLen {
			b.WriteByte('*')
			break
		}
		b.WriteString(seg)
	}
	return b.String()
}

func secretLike(seg string) bool {
	digits, humps, run, longest, mixed := 0, 0, 0, 0, false
	last, runDigits := byte(0), 0
	for i := range len(seg) {
		c := seg[i]
		run++
		switch {
		case c >= '0' && c <= '9':
			digits++
			runDigits++
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
			if last >= 'a' && last <= 'z' {
				humps++
			}
		case c == '-', c == '_', c == '.':
			run, runDigits = 0, 0
		default:
			return true
		}
		longest, last = max(longest, run), c
		mixed = mixed || run >= 8 && runDigits > 0
	}
	switch {
	case digits == 0:
		return longest >= 20 || len(seg) >= 10 && humps*4 >= len(seg)
	case digits == len(seg):
		return true
	}
	return mixed || len(seg) >= 16
}

// add counts what one export with spans says a release called. An HTTP
// client traced by two libraries reports a request twice, one span inside
// the other with the same method, host and path: only the inner one is
// counted.
func (o *outgoing) add(c Claims, calls []outgoingCall) {
	type request struct {
		trace [16]byte
		span  uint64
		host  string
		outgoingPath
	}
	inner := make(map[request]bool, len(calls))
	for _, call := range calls {
		inner[request{call.trace, call.parent, call.host, call.outgoingPath}] = true
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.by == nil {
		o.by = map[outgoingRelease]*outgoingRequests{}
	}
	key := outgoingRelease{c.Service, c.Release}
	r := o.by[key]
	if r == nil {
		if len(o.by) >= node.MaxOutgoingReleases {
			return
		}
		r = &outgoingRequests{hosts: map[string]*outgoingHost{}}
		o.by[key] = r
	}
	for _, call := range calls {
		if inner[request{call.trace, call.span, call.host, call.outgoingPath}] {
			continue
		}
		h := r.hosts[call.host]
		if h == nil && (len(r.hosts) >= node.MaxOutgoingHosts || o.hosts >= node.MaxServerOutgoingHosts) {
			call.host = ""
			h = r.hosts[""]
		}
		if h == nil {
			h = &outgoingHost{Host: call.host, answers: map[int]uint64{}, paths: map[outgoingPath]*[2]uint64{}}
			r.hosts[call.host] = h
			o.hosts++
		}
		o.count(r, h, call)
	}
}

func (o *outgoing) count(r *outgoingRequests, h *outgoingHost, call outgoingCall) {
	refused := call.status == 403 || call.status == 429
	h.Requests++
	if refused {
		h.Refused++
	}
	if call.failed {
		h.Failed++
	}
	h.Duration += call.duration
	h.Latency[node.LatencyBucket(call.duration)]++
	if call.status >= 100 && call.status < 600 || call.failed {
		if _, ok := h.answers[call.status]; ok || len(h.answers) < node.MaxOutgoingAnswers {
			h.answers[call.status]++
		}
	}
	if h.Host == "" {
		return
	}
	p := h.paths[call.outgoingPath]
	if p == nil {
		if o.paths >= node.MaxServerOutgoingPaths || r.paths >= node.MaxOutgoingPaths {
			return
		}
		p = new([2]uint64)
		h.paths[call.outgoingPath] = p
		o.paths++
		r.paths++
	}
	p[0]++
	if refused {
		p[1]++
	}
}

// DrainOutgoing implements node.Outgoing.
func (in *Ingest) DrainOutgoing(context.Context) ([]node.ReleaseOutgoing, error) {
	o := &in.outgoing
	o.mu.Lock()
	by := o.by
	o.by, o.hosts, o.paths = nil, 0, 0
	o.mu.Unlock()
	out := make([]node.ReleaseOutgoing, 0, len(by))
	for key, sent := range by {
		r := node.ReleaseOutgoing{Service: key.service, Release: key.release, Hosts: make([]node.OutgoingHost, 0, len(sent.hosts))}
		for _, h := range sent.hosts {
			for status, n := range h.answers {
				h.Answers = append(h.Answers, node.OutgoingAnswer{Status: status, Requests: n})
			}
			for p, n := range h.paths {
				h.Paths = append(h.Paths, node.OutgoingPath{Method: p.method, Path: p.path, Requests: n[0], Refused: n[1]})
			}
			sorted.By(h.Answers, func(a, b node.OutgoingAnswer) int { return cmp.Compare(a.Status, b.Status) })
			sorted.By(h.Paths, func(a, b node.OutgoingPath) int {
				return cmp.Or(cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.Path, b.Path), cmp.Compare(a.Method, b.Method))
			})
			r.Hosts = append(r.Hosts, h.OutgoingHost)
		}
		sorted.By(r.Hosts, func(a, b node.OutgoingHost) int {
			return cmp.Or(cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.Host, b.Host))
		})
		out = append(out, r)
	}
	sorted.By(out, func(a, b node.ReleaseOutgoing) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), cmp.Compare(a.Release, b.Release))
	})
	return out, nil
}
