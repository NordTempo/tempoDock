// Package traffic counts the requests Caddy serves, for traffic statistics
// (ADR 0033).
//
// Caddy writes an access log line for each request to a counted route and
// sends it, one UDP datagram per line, to a loopback port the node listens
// on (Listen). The Counter parses each line and adds it to the hostname's
// counts: requests, status classes, bytes, time taken, the most
// requested paths, bots' requests and pages browsers loaded. Lines are
// dropped once counted; nothing is written to disk. The control plane
// drains the counts once a minute (node.Traffic).
//
// UDP keeps the cost off the apps: Caddy never waits for the node, and a
// node that is down or behind loses lines instead of slowing requests.
package traffic

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics/bots"
	"github.com/NordTempo/tempoDock/internal/node"
)

const (
	maxHosts = 4096

	maxPaths = 256
	// DrainPaths is how many of a hostname's paths a drain reports.
	DrainPaths = 50

	maxLine = 64 << 10
)

// Counter adds up access log lines per hostname, those of a route with a
// path apart (node.HostTraffic.Key). It is safe for concurrent
// use.
type Counter struct {
	mu    sync.Mutex
	hosts map[hostKey]*hostCount
	// bots remembers which user agents are bots' (ADR 0116).
	bots bots.Cache

	addr net.Addr

	edge     atomic.Pointer[func(Edge)]
	download atomic.Pointer[func(Download)]
	page     atomic.Pointer[func(Page)]
}

// hostKey is a hostname and the key of the route with a path that served
// on it (node.Route.Path), "" for its own route.
type hostKey struct{ host, key string }

type hostCount struct {
	node.HostTraffic
	paths map[pathKey]*pathCount

	bots map[string]*[4]uint64
}

type pathCount struct {
	n, errors uint64
	latency   [len(node.LatencyBounds) + 1]uint64
}

type pathKey struct{ method, path string }

var _ node.Traffic = (*Counter)(nil)

// NewCounter returns an empty Counter.
func NewCounter() *Counter {
	return &Counter{hosts: map[hostKey]*hostCount{}}
}

type accessLine struct {
	Request struct {
		Method string `json:"method"`
		Host   string `json:"host"`
		URI    string `json:"uri"`
	} `json:"request"`

	Duration float64 `json:"duration"`
	Size     uint64  `json:"size"`
	Status   int     `json:"status"`
	// TS is when Caddy wrote the line, the request's end, in seconds;
	// TraceID and SpanID are set on traced routes (ADR 0075).
	TS      float64 `json:"ts"`
	TraceID string  `json:"traceID"`
	SpanID  string  `json:"spanID"`
	// UA is the request's user agent, which Caddy's log_append adds for
	// the bot counts (ADR 0116); nil from a config without it, which
	// counts no bots. Only which bot it is gets counted.
	UA *string `json:"ua"`
	// Dest and Prefetch are what the request's Sec-Fetch-Dest and
	// Sec-Purpose, which log_append adds for the page loads (ADR 0119),
	// say: what the browser loads the response as, and that it fetches
	// it ahead of time.
	Dest     dest `json:"dest"`
	Prefetch said `json:"purpose"`
	// Crawl is what Dock's Caddy did with a bot's request by the site's
	// crawler rules (dock_crawl, ADR 0123): refused or slowed it.
	Crawl crawl `json:"crawl"`
	// DL marks a request for one of a site's download paths with its
	// site and service ("3.40"). IP is the client's address, which
	// Caddy's log_append adds on analytics hostnames.
	DL string `json:"dl"`
	IP string `json:"ip"`
	// Svc is the key of the route with a path that served the request
	// (node.Route.Path), whose service it counts for.
	Svc string `json:"svc"`
}

type crawl uint8

const (
	crawlServed crawl = iota
	crawlBlocked
	crawlSlowed
)

// UnmarshalJSON implements json.Unmarshaler.
func (c *crawl) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case `"block"`:
		*c = crawlBlocked
	case `"slow"`:
		*c = crawlSlowed
	default:
		*c = crawlServed
	}
	return nil
}

type dest uint8

const (
	// destNone is a request without Sec-Fetch-Dest: not from a browser,
	// or from one that doesn't send it.
	destNone dest = iota
	destDocument
	destFrame
	destOther
)

// UnmarshalJSON implements json.Unmarshaler.
func (d *dest) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case `"document"`:
		*d = destDocument
	case `"iframe"`, `"frame"`:
		*d = destFrame
	case `""`, `null`:
		*d = destNone
	default:
		*d = destOther
	}
	return nil
}

type said bool

// UnmarshalJSON implements json.Unmarshaler.
func (s *said) UnmarshalJSON(b []byte) error {
	*s = string(b) != `""` && string(b) != "null"
	return nil
}

// Edge is a traced request, from its access log line: what the trace
// ingest makes its edge span from (ADR 0075). Route is the path as
// traffic counts it, IDs as ":id".
type Edge struct {
	// Key is the key of the route with a path that served it, or "".
	Host, Key, Method, Route string
	Status                   int
	End                      time.Time
	Duration                 time.Duration
	TraceID, SpanID          string
}

// OnEdge sends each traced request's Edge to fn, on the reader's
// goroutine: fn must not block.
func (c *Counter) OnEdge(fn func(Edge)) { c.edge.Store(&fn) }

// Download is a request for one of a site's download paths (the
// analytics ingest's Download has the same fields): Group is the site
// and service ("3.40"), Path the request's path without its query, in
// its canonical escaping: one spelling per path Caddy matched, escaped as
// page views' paths and excluded paths are.
type Download struct {
	Group, Host, Method, Path string
	Status                    int
	IP, UA                    string
	End                       time.Time
}

// OnDownload sends each request for a download path to fn, on the
// reader's goroutine: fn must not block for long.
func (c *Counter) OnDownload(fn func(Download)) { c.download.Store(&fn) }

// Page is a page Dock's proxy served on an analytics hostname, from its
// access log line: the client's address as the proxy determined it, and
// when the request ended.
type Page struct {
	Host, IP string
	End      time.Time
}

// OnPage sends each GET on an analytics hostname a browser may load as a
// page (a document, a frame, or a request that doesn't say) to fn, on
// the reader's goroutine: fn must not block.
func (c *Counter) OnPage(fn func(Page)) { c.page.Store(&fn) }

// Add counts one access log line. Lines that don't parse are ignored.
func (c *Counter) Add(line []byte) {
	var l accessLine
	if json.Unmarshal(line, &l) != nil || l.Request.Host == "" {
		return
	}
	host := l.Request.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	class := 0
	switch {
	case l.Status >= 500:
		class = 3
	case l.Status >= 400:
		class = 2
	case l.Status >= 300:
		class = 1
	}
	key := pathKey{normalizeMethod(l.Request.Method), normalizePath(l.Request.URI)}
	if fn := c.edge.Load(); fn != nil && l.TraceID != "" {
		d := time.Duration(l.Duration * float64(time.Second))
		(*fn)(Edge{Host: host, Key: l.Svc, Method: key.method, Route: key.path, Status: l.Status,
			End: time.UnixMicro(int64(math.Round(l.TS * 1e6))), Duration: d, TraceID: l.TraceID, SpanID: l.SpanID})
	}

	if fn := c.download.Load(); fn != nil && l.DL != "" {
		path, _, _ := strings.Cut(l.Request.URI, "?")
		if u, err := url.ParseRequestURI(l.Request.URI); err == nil {
			path = (&url.URL{Path: u.Path}).EscapedPath()
		}
		var ua string
		if l.UA != nil {
			ua = *l.UA
		}
		(*fn)(Download{Group: l.DL, Host: host, Method: l.Request.Method, Path: path, Status: l.Status, IP: l.IP, UA: ua,
			End: time.UnixMicro(int64(math.Round(l.TS * 1e6)))})
	}

	if fn := c.page.Load(); fn != nil && l.IP != "" && l.Dest <= destFrame && key.method == "GET" {
		(*fn)(Page{Host: host, IP: l.IP, End: time.UnixMicro(int64(math.Round(l.TS * 1e6)))})
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.hosts[hostKey{host, l.Svc}]
	if h == nil {
		if len(c.hosts) >= maxHosts {
			return
		}
		h = &hostCount{HostTraffic: node.HostTraffic{Host: strings.Clone(host), Key: strings.Clone(l.Svc)}, paths: map[pathKey]*pathCount{}}
		c.hosts[hostKey{h.Host, h.Key}] = h
	}
	h.Requests++
	h.Status[class]++
	h.Bytes += l.Size
	d := time.Duration(l.Duration * float64(time.Second))
	h.Duration += d
	p := h.countPath(key)
	p.latency[node.LatencyBucket(d)]++
	if class == 3 {
		p.errors++
	}
	if l.UA == nil {
		return
	}
	bot, isBot := c.bots.Match(*l.UA)
	if !isBot && l.Dest == destDocument && !bool(l.Prefetch) && key.method == "GET" && l.Status < 300 && (l.Status >= 200 || l.Status == 0) {
		h.Documents++
	}
	if isBot {
		if h.bots == nil {
			h.bots = map[string]*[4]uint64{}
		}
		n := h.bots[bot.ID]
		if n == nil {
			n = new([4]uint64)
			h.bots[bot.ID] = n
		}
		n[0]++
		if l.Crawl == crawlServed {

			n[1] += l.Size
		} else {
			n[1+l.Crawl]++
		}
	}
}

func (h *hostCount) countPath(key pathKey) *pathCount {
	if p, ok := h.paths[key]; ok {
		p.n++
		return p
	}
	var start uint64
	var p *pathCount
	if len(h.paths) >= maxPaths {
		var least pathKey
		start = ^uint64(0)
		for k, c := range h.paths {
			if c.n < start {
				least, start = k, c.n
			}
		}
		p = h.paths[least]
		delete(h.paths, least)
		*p = pathCount{}
	} else {
		p = new(pathCount)
	}
	p.n = start + 1
	h.paths[pathKey{key.method, strings.Clone(key.path)}] = p
	return p
}

// DrainTraffic implements node.Traffic.
func (c *Counter) DrainTraffic(context.Context) ([]node.HostTraffic, error) {
	c.mu.Lock()
	hosts := c.hosts
	c.hosts = make(map[hostKey]*hostCount, len(hosts))
	c.mu.Unlock()

	out := make([]node.HostTraffic, 0, len(hosts))
	for _, h := range hosts {
		t := h.HostTraffic
		t.Paths = make([]node.PathCount, 0, len(h.paths))
		for k, p := range h.paths {
			t.Paths = append(t.Paths, node.PathCount{Method: k.method, Path: k.path, Requests: p.n, Errors: p.errors, Latency: p.latency})
		}
		slices.SortFunc(t.Paths, func(a, b node.PathCount) int {
			return cmp.Or(cmp.Compare(b.Requests, a.Requests), strings.Compare(a.Path, b.Path), strings.Compare(a.Method, b.Method))
		})
		t.Paths = t.Paths[:min(len(t.Paths), DrainPaths)]
		for id, n := range h.bots {
			t.Bots = append(t.Bots, node.BotCount{ID: id, Requests: n[0], Bytes: n[1], Refused: n[2], Slowed: n[3]})
		}
		slices.SortFunc(t.Bots, func(a, b node.BotCount) int {
			return cmp.Or(cmp.Compare(b.Requests, a.Requests), strings.Compare(a.ID, b.ID))
		})
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b node.HostTraffic) int {
		return cmp.Or(strings.Compare(a.Host, b.Host), strings.Compare(a.Key, b.Key))
	})
	return out, nil
}

// Listen counts the access log lines sent to addr, a loopback host:port,
// until ctx ends. The read blocks between datagrams: an idle server wakes
// nothing.
func Listen(ctx context.Context, addr string, log *slog.Logger) (*Counter, error) {
	conn, err := net.ListenPacket("udp", addr)
	if err != nil {
		return nil, err
	}

	_ = conn.(*net.UDPConn).SetReadBuffer(1 << 20)
	c := NewCounter()
	c.addr = conn.LocalAddr()
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	go func() {
		buf := make([]byte, maxLine)
		for {
			n, _, err := conn.ReadFrom(buf)
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				log.Debug("traffic: read", "err", err)
				continue
			}
			c.Add(buf[:n])
		}
	}()
	return c, nil
}
