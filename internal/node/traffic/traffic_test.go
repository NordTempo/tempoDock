package traffic

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
)

// line is a Caddy access log line as caddy.Render's filter leaves it.
func line(host, method, uri string, status int) []byte {
	return fmt.Appendf(nil, `{"level":"info","ts":1.7e9,"logger":"http.log.access.dock","msg":"handled request",`+
		`"request":{"method":%q,"host":%q,"uri":%q},"duration":0.002,"size":1000,"status":%d}`+"\n", method, host, uri, status)
}

func TestCounterAddsUpPerHostAndDrains(t *testing.T) {
	c := NewCounter()
	c.Add(line("shop.example.com", "GET", "/users/12?tab=1", 200))
	c.Add(line("shop.example.com:443", "GET", "/users/13", 0))
	c.Add(line("SHOP.example.com", "POST", "/cart", 302))
	c.Add(line("shop.example.com", "GET", "/missing", 404))
	c.Add(line("shop.example.com", "BREW", "/", 503))
	c.Add(line("api.example.com", "GET", "/", 200))
	c.Add([]byte("not json"))

	got, err := c.DrainTraffic(context.Background())
	if err != nil || len(got) != 2 || got[0].Host != "api.example.com" || got[1].Host != "shop.example.com" {
		t.Fatalf("drain = %+v, %v; want api and shop", got, err)
	}
	shop := got[1]
	if shop.Requests != 5 || shop.Status != [4]uint64{2, 1, 1, 1} || shop.Bytes != 5000 || shop.Duration != 10*time.Millisecond {
		t.Errorf("shop counts = %d %v %d %v", shop.Requests, shop.Status, shop.Bytes, shop.Duration)
	}
	want := []string{"GET /users/:id 2", "OTHER / 1", "POST /cart 1", "GET /missing 1"}
	if len(shop.Paths) != len(want) {
		t.Fatalf("paths = %+v", shop.Paths)
	}
	for i, p := range shop.Paths {
		if fmt.Sprintf("%s %s %d", p.Method, p.Path, p.Requests) != want[i] {
			t.Errorf("path %d = %+v, want %s", i, p, want[i])
		}
	}

	if again, _ := c.DrainTraffic(context.Background()); len(again) != 0 {
		t.Errorf("second drain = %+v, want nothing", again)
	}
}

// A scanner probing many paths can't push out a path that is really used.
func TestCounterKeepsBusyPathsPastTheCap(t *testing.T) {
	c := NewCounter()
	for range 100 {
		c.Add(line("a.example.com", "GET", "/home", 200))
	}
	for i := range 3 * maxPaths {
		c.Add(line("a.example.com", "GET", fmt.Sprintf("/probe-%c%c", 'a'+i%26, 'a'+i/26), 404))
	}
	got, _ := c.DrainTraffic(context.Background())
	if p := got[0].Paths; len(p) != DrainPaths || p[0].Path != "/home" || p[0].Requests != 100 {
		t.Fatalf("paths = %d, first %+v; want /home first with 100", len(p), p[0])
	}
}

func TestNormalizePath(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "/",
		"/":                      "/",
		"/api/v1/users/42/posts": "/api/v1/users/:id/posts",
		"/orders/550e8400-e29b-41d4-a716-446655440000":     "/orders/:id",
		"/commit/9fceb02d0ae598e95dc970b74767f19372d61af8": "/commit/:id",
		"/s/V1StGXR8Z5jdHi6BmyT2x":                         "/s/:id",
		"/blog/how-we-ship-2024-edition-of-dock":           "/blog/how-we-ship-2024-edition-of-dock",
		"/assets/index-BYhQ3k9a.js?v=1":                    "/assets/index-BYhQ3k9a.js",
		"/2024-01-05/report":                               "/2024-01-05/report",
		"/search#top":                                      "/search",
	} {
		if got := normalizePath(in); got != want {
			t.Errorf("normalizePath(%q) = %q, want %q", in, got, want)
		}
	}
	long := "/" + string(make([]byte, 300))
	if got := normalizePath(long); len(got) != maxPathLen {
		t.Errorf("long path kept %d bytes, want %d", len(got), maxPathLen)
	}
}

func TestListenCountsDatagrams(t *testing.T) {
	ctx := t.Context()
	c, err := Listen(ctx, "127.0.0.1:0", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("udp", c.addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write(line("a.example.com", "GET", "/", 200)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, _ := c.DrainTraffic(ctx)
		if len(got) == 1 && got[0].Requests == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("datagram not counted")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A traced request's line, with Caddy's trace and span IDs, goes to
// OnEdge as well as into the counts; an untraced one only counts.
func TestCounterSendsTracedRequests(t *testing.T) {
	c := NewCounter()
	var got []Edge
	c.OnEdge(func(e Edge) { got = append(got, e) })
	c.Add([]byte(`{"ts":1800000000.25,"request":{"method":"GET","host":"Shop.example.com:443","uri":"/orders/12?x=1"},"duration":0.05,"status":502,"traceID":"0102030405060708090a0b0c0d0e0f10","spanID":"0102030405060708"}`))
	c.Add([]byte(`{"request":{"method":"GET","host":"shop.example.com","uri":"/"},"status":200}`))
	if len(got) != 1 {
		t.Fatalf("edges = %+v", got)
	}
	e := got[0]
	if e.Host != "shop.example.com" || e.Method != "GET" || e.Route != "/orders/:id" || e.Status != 502 || e.Duration != 50*time.Millisecond ||
		e.End.UnixMilli() != 1_800_000_000_250 || e.TraceID != "0102030405060708090a0b0c0d0e0f10" || e.SpanID != "0102030405060708" {
		t.Errorf("edge = %+v", e)
	}
	h, _ := c.DrainTraffic(t.Context())
	if len(h) != 1 || h[0].Requests != 2 {
		t.Fatalf("counts = %+v", h)
	}
	// Each path counts its 5xx answers and how long its requests took.
	for _, p := range h[0].Paths {
		if p.Path == "/orders/:id" && (p.Errors != 1 || p.Latency[node.LatencyBucket(50*time.Millisecond)] != 1) {
			t.Errorf("/orders/:id = %+v", p)
		}
	}
}

// A line Caddy marked as a download goes to OnDownload with its site and
// service, the client's address and the path in its canonical escaping, and
// counts like any other line; an unmarked one only counts.
func TestCounterSendsDownloads(t *testing.T) {
	c := NewCounter()
	var got []Download
	c.OnDownload(func(d Download) { got = append(got, d) })
	c.Add([]byte(`{"ts":1800000000.25,"request":{"method":"GET","host":"Dock.example.com","uri":"/install.sh?v=1"},"status":200,"ua":"curl/8.5.0","dl":"3.40","ip":"203.0.113.7"}`))
	c.Add([]byte(`{"request":{"method":"GET","host":"dock.example.com","uri":"/"},"status":200,"ua":"curl/8.5.0"}`))
	c.Add([]byte(`{"request":{"method":"GET","host":"dock.example.com","uri":"/install%2Esh"},"status":200,"ua":"curl/8.5.0","dl":"3.40","ip":"203.0.113.7"}`))
	c.Add([]byte(`{"request":{"method":"GET","host":"dock.example.com","uri":"/files/my%20file.pdf"},"status":200,"ua":"curl/8.5.0","dl":"3.40","ip":"203.0.113.7"}`))
	want := Download{Group: "3.40", Host: "dock.example.com", Method: "GET", Path: "/install.sh", Status: 200, IP: "203.0.113.7", UA: "curl/8.5.0",
		End: time.UnixMilli(1_800_000_000_250)}
	if len(got) != 3 || got[0] != want {
		t.Fatalf("downloads = %+v, want %+v", got, want)
	}
	// An escaped spelling is the path Caddy matched, not another file;
	// what must be escaped stays escaped, as excluded paths write it.
	if got[1].Path != "/install.sh" || got[2].Path != "/files/my%20file.pdf" {
		t.Errorf("paths = %q, %q", got[1].Path, got[2].Path)
	}
	if h, _ := c.DrainTraffic(t.Context()); len(h) != 1 || h[0].Requests != 4 {
		t.Errorf("counts = %+v", h)
	}
}

// TestCounterCountsBots counts requests by the bot their user agent names,
// and those crawler rules refused or slowed, and leaves browsers and lines
// without a user agent field out of them.
func TestCounterCountsBots(t *testing.T) {
	c := NewCounter()
	withUA := func(ua string) []byte {
		return fmt.Appendf(nil, `{"request":{"method":"GET","host":"a.example.com","uri":"/"},"size":500,"status":200,"ua":%q}`, ua)
	}
	const gpt = "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)"
	c.Add(withUA(gpt))
	c.Add(fmt.Appendf(nil, `{"request":{"method":"GET","host":"a.example.com","uri":"/"},"size":500,"status":403,"ua":%q,"crawl":"block"}`, gpt))
	c.Add(fmt.Appendf(nil, `{"request":{"method":"GET","host":"a.example.com","uri":"/"},"size":500,"status":429,"ua":%q,"crawl":"slow"}`, gpt))
	c.Add(withUA("curl/8.5.0"))
	c.Add(withUA("Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"))
	c.Add(line("a.example.com", "GET", "/", 200)) // a config without log_append
	got, _ := c.DrainTraffic(context.Background())
	if len(got) != 1 || got[0].Requests != 6 {
		t.Fatalf("drain = %+v", got)
	}
	want := []node.BotCount{{ID: "gptbot", Requests: 3, Bytes: 500, Refused: 1, Slowed: 1}, {ID: "curl", Requests: 1, Bytes: 500}}
	if fmt.Sprint(got[0].Bots) != fmt.Sprint(want) {
		t.Errorf("bots = %+v, want %+v", got[0].Bots, want)
	}
}

// TestCounterCountsPageLoads counts the pages browsers opened: GETs
// answered 2xx fetched as a document, not prefetched, not from bots.
func TestCounterCountsPageLoads(t *testing.T) {
	c := NewCounter()
	req := func(method string, status int, ua, dest string) []byte {
		dest, purpose, _ := strings.Cut(dest, "/")
		return fmt.Appendf(nil, `{"request":{"method":%q,"host":"a.example.com","uri":"/"},"status":%d,"ua":%q,"dest":%q,"purpose":%q}`, method, status, ua, dest, purpose)
	}
	firefox := "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"
	c.Add(req("GET", 200, firefox, "document/"))
	c.Add(req("GET", 0, firefox, "document/")) // Go wrote the 200 itself
	for _, l := range [][]byte{
		req("GET", 200, firefox, "document/prefetch"),
		req("GET", 200, firefox, "script/"),
		req("GET", 304, firefox, "document/"),
		req("GET", 404, firefox, "document/"),
		req("POST", 200, firefox, "document/"),
		req("GET", 200, "curl/8.5.0", "document/"),
	} {
		c.Add(l)
	}
	got, _ := c.DrainTraffic(context.Background())
	if len(got) != 1 || got[0].Documents != 2 {
		t.Fatalf("drain = %+v, want 2 page loads", got)
	}
}

// TestCounterSendsPages hands OnPage the GETs on analytics hostnames (a
// line with the client's address) a browser may load as a page: a
// document, a frame, or a request that doesn't say what it loads.
func TestCounterSendsPages(t *testing.T) {
	c := NewCounter()
	var got []string
	c.OnPage(func(p Page) { got = append(got, p.Host+" "+p.IP+" "+p.End.UTC().Format(time.TimeOnly)) })
	req := func(method, dest, ip string) []byte {
		return fmt.Appendf(nil, `{"ts":1800000000.5,"request":{"method":%q,"host":"Shop.example.com:443","uri":"/"},"status":200,"ua":"x","dest":%q,"ip":%q}`, method, dest, ip)
	}
	for _, l := range [][]byte{
		req("GET", "document", "203.0.113.7"),
		req("GET", "iframe", "203.0.113.8"),
		req("GET", "", "203.0.113.9"),
		req("GET", "script", "203.0.113.10"),
		req("GET", "empty", "203.0.113.11"),
		req("POST", "document", "203.0.113.12"),
		req("GET", "document", ""),
	} {
		c.Add(l)
	}
	want := "[shop.example.com 203.0.113.7 08:00:00 shop.example.com 203.0.113.8 08:00:00 shop.example.com 203.0.113.9 08:00:00]"
	if fmt.Sprint(got) != want {
		t.Errorf("pages = %v, want %v", got, want)
	}
}
