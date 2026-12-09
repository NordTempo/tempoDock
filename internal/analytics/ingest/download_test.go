package ingest

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/node"
)

// A served request for a download path is a download event from curl or
// a browser alike; a crawler's, a failed one, another method and an
// ignored address are left out.
func TestDownload(t *testing.T) {
	in, sp := newIngest(t)
	rules, err := OpenRules("")
	if err != nil {
		t.Fatal(err)
	}
	if err := rules.Set(map[int64]node.SiteRules{3: {IgnoredIPs: []string{"198.51.100.0/24"}}}); err != nil {
		t.Fatal(err)
	}
	in.Rules = rules
	d := func(method string, status int, ua, ip string) Download {
		return Download{Group: "3.40", Host: "dock.example.com", Method: method, Path: "/install.sh", Status: status, IP: ip, UA: ua, End: now}
	}
	in.Download(d("GET", 200, "curl/8.5.0", "203.0.113.7"))
	in.Download(d("GET", 304, chromeMac, "203.0.113.8"))
	in.Download(d("GET", 200, "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)", "203.0.113.9"))
	in.Download(d("GET", 404, "curl/8.5.0", "203.0.113.7"))
	in.Download(d("HEAD", 200, "curl/8.5.0", "203.0.113.7"))
	in.Download(d("GET", 200, "curl/8.5.0", "198.51.100.9"))
	in.Download(Download{Group: "3", Method: "GET", Status: 200, End: now})

	ev := spooled(t, sp)
	if len(ev) != 2 {
		t.Fatalf("kept %+v; want curl's and the browser's", ev)
	}
	curl := ev[0]
	if curl.Kind != analytics.KindEvent || curl.Name != DownloadEvent || curl.Props != `{"client":"curl","file":"/install.sh"}` ||
		curl.Site != 3 || curl.Service != 40 || curl.Path != "/install.sh" || curl.Browser != "curl" ||
		curl.Visitor == 0 || curl.IPPrefix != "203.0.113.0" || curl.Time != now.UnixMilli() {
		t.Errorf("curl's download = %+v", curl)
	}
	if ev[1].Props != `{"client":"browser","file":"/install.sh"}` || ev[1].Browser != "Chrome" {
		t.Errorf("the browser's download = %+v", ev[1])
	}
	if s := in.Stats(); s.Bots.Load() != 1 || s.Excluded.Load() != 1 || s.Invalid.Load() != 1 {
		t.Errorf("bots %d, excluded %d, invalid %d; want 1 each", s.Bots.Load(), s.Excluded.Load(), s.Invalid.Load())
	}
}
