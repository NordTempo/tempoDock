package api

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
)

// testStatusPage is a page with one component down and one idle.
func testStatusPage() apitypes.PublicStatusPage {
	up, part := 100.0, 99.5
	days := make([]apitypes.StatusDay, apitypes.StatusDays)
	for i := range days {
		days[i] = apitypes.StatusDay{Date: time.Date(2026, 8, 13, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format(time.DateOnly), Uptime: &up}
	}
	days[89].Uptime, days[89].Outage, days[89].DownMinutes = &part, true, 7
	days[0].Uptime = nil
	return apitypes.PublicStatusPage{Title: "Acme <b>", Status: apitypes.StatusPartialOutage, ShowUptime: true,
		GeneratedAt: time.Date(2026, 11, 10, 14, 6, 0, 0, time.UTC),
		Groups: []apitypes.PublicStatusGroup{{Name: "Core", Components: []apitypes.PublicStatusComponent{
			{Name: "API", Status: apitypes.StatusPartialOutage, Uptime: &part, Days: days},
			{Name: "Demo", Status: apitypes.StatusIdle, Days: days},
		}}}}
}

// fakeStatus stands in for core: page is every page's view, inc its one
// incident. renders counts reads; fail makes them fail.
type fakeStatus struct {
	page    apitypes.PublicStatusPage
	inc     apitypes.PublicIncident
	renders atomic.Int32
	fail    atomic.Bool
}

func (f *fakeStatus) PublicStatusPage(context.Context, int64) (apitypes.PublicStatusPage, error) {
	f.renders.Add(1)
	if f.fail.Load() {
		return apitypes.PublicStatusPage{}, context.DeadlineExceeded
	}
	return f.page, nil
}

func (f *fakeStatus) PublicStatusIncident(_ context.Context, _ int64, id string) (apitypes.PublicIncident, string, error) {
	if id != f.inc.ID {
		return apitypes.PublicIncident{}, "", datapanel.Errorf(apitypes.CodeNotFound, "no status page here")
	}
	return f.inc, f.page.Title, nil
}

func (f *fakeStatus) PublicStatusHistory(context.Context, int64) (apitypes.PublicStatusHistory, error) {
	return apitypes.PublicStatusHistory{Title: f.page.Title, Incidents: []apitypes.PublicIncident{f.inc}}, nil
}

func (f *fakeStatus) PublicStatusFeed(context.Context, int64) (apitypes.PublicStatusFeed, error) {
	out := apitypes.PublicStatusFeed{Title: f.page.Title, Updated: f.page.GeneratedAt}
	for _, u := range f.inc.Updates {
		out.Entries = append(out.Entries, apitypes.PublicFeedEntry{Incident: f.inc.ID, Title: f.inc.Title, PublicUpdate: u})
	}
	return out, nil
}

// get asks the handler for path on host, with gzip unless plain.
func statusGet(h http.Handler, host, path string, plain bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Host = host
	if !plain {
		r.Header.Set("Accept-Encoding", "gzip")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// The page is served only for a published page's host, at / and
// /status.json, with a CSP that allows its style and nothing else; it
// escapes what people typed, and HEAD, 304 and clients without gzip work.
func TestStatusPagesServe(t *testing.T) {
	page := testStatusPage()
	srv := newStatusServer(func(host string) (int64, int64, bool) { return 7, 1, host == "status-acme.dock.example.net" },
		notMoved, &fakeStatus{page: page}, slog.Default())
	h := srv.handler()
	const host = "status-acme.dock.example.net"

	w := statusGet(h, host, "/", false)
	if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "style-src 'sha256-") {
		t.Fatalf("page: %d %v", w.Code, w.Header())
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(zr)
	html := string(body)
	for _, want := range []string{"Acme &lt;b&gt;", "Partial outage: API", "updated 14:06 UTC", "99.50%", `class="r" title="10 Nov: 99.50%, 7 min down"`, `title="13 Aug: no data"`, ">Idle<"} {
		if !strings.Contains(html, want) {
			t.Errorf("page has no %q", want)
		}
	}
	if strings.Contains(html, "<script") {
		t.Error("the page has a script")
	}
	if !strings.Contains(html, "<style>"+statusCSS+"</style>") {
		t.Error("the page's style isn't the one its CSP allows")
	}

	etag := w.Header().Get("ETag")
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host, r.Header["If-None-Match"] = host, []string{etag}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotModified {
		t.Errorf("with its ETag: %d, want 304", w.Code)
	}
	if w := statusGet(h, host, "/", true); w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), "<!doctype html>") {
		t.Errorf("without gzip: %d %q", w.Code, w.Body.String()[:min(20, w.Body.Len())])
	}

	w = statusGet(h, host, "/status.json", true)
	var js statusJSONPage
	if err := json.Unmarshal(w.Body.Bytes(), &js); err != nil || js.Status != "partial_outage" || len(js.Components) != 2 ||
		js.Components[0].Group != "Core" || js.Components[0].Uptime == nil || w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("status.json: %s, %v", w.Body.String(), err)
	}

	for _, tc := range []struct{ host, path string }{{host, "/admin"}, {host, "/api/v1/me"}, {"status-other.dock.example.net", "/"}, {"dock.example.net", "/"}} {
		if w := statusGet(h, tc.host, tc.path, true); w.Code != http.StatusNotFound || w.Body.String() != "no status page here\n" {
			t.Errorf("%s%s: %d %q", tc.host, tc.path, w.Code, w.Body.String())
		}
	}
	r = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("x"))
	r.Host = host
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code == http.StatusOK {
		t.Error("a POST was answered")
	}
}

// notMoved is StatusPageMoved with no renamed pages.
func notMoved(string) (string, bool) { return "", false }

// A renamed page's old address answers its paths with a 301 to the same
// path at the page's address, cached for a while only.
func TestStatusPageMoved(t *testing.T) {
	h := newStatusServer(func(string) (int64, int64, bool) { return 7, 1, true }, func(host string) (string, bool) {
		return "https://status-tempo-api.dock.example.net", host == "status-api.dock.example.net"
	}, &fakeStatus{page: testStatusPage()}, slog.Default()).handler()
	w := statusGet(h, "status-api.dock.example.net", "/incidents/abc?x=1", true)
	if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "https://status-tempo-api.dock.example.net/incidents/abc?x=1" ||
		w.Header().Get("Cache-Control") != "public, max-age=3600" {
		t.Errorf("old address: %d %v", w.Code, w.Header())
	}
	if w := statusGet(h, "status-tempo-api.dock.example.net", "/", true); w.Code != http.StatusOK {
		t.Errorf("new address: %d", w.Code)
	}
}

// A page hiding percentages shows no percentages, only how long a day
// was down.
func TestStatusPageHidesUptime(t *testing.T) {
	page := testStatusPage()
	page.ShowUptime = false
	b, err := renderStatusPage(page)
	if err != nil {
		t.Fatal(err)
	}
	_, html, _ := strings.Cut(string(b), "<main>")
	if strings.Contains(html, "%") || !strings.Contains(html, `title="10 Nov: 7 min down"`) {
		t.Errorf("page shows numbers: %s", html)
	}
}

// A page is rendered when asked for after it changed (a new generation)
// or once it is statusFresh old, at most once a statusMinAge, and a
// render that fails keeps the last bytes. One that isn't published any
// more goes from the cache.
func TestStatusPagesCache(t *testing.T) {
	src := &fakeStatus{page: testStatusPage()}
	renders, fail := &src.renders, &src.fail
	srv := newStatusServer(nil, notMoved, src, slog.Default())
	ctx, k := context.Background(), statusKey{id: 7, format: statusHTML}
	first, err := srv.answer(ctx, k, 1)
	if err != nil || len(first.gz) == 0 {
		t.Fatal(err)
	}
	if _, _ = srv.answer(ctx, k, 1); renders.Load() != 1 {
		t.Errorf("an unchanged page was rendered again (%d)", renders.Load())
	}
	if _, _ = srv.answer(ctx, k, 2); renders.Load() != 1 {
		t.Errorf("a changed page was rendered again within statusMinAge (%d)", renders.Load())
	}
	srv.cache[k].at = time.Now().Add(-statusMinAge)
	if _, _ = srv.answer(ctx, k, 2); renders.Load() != 2 {
		t.Errorf("a changed page wasn't rendered again (%d)", renders.Load())
	}
	srv.cache[k].at = time.Now().Add(-statusFresh)
	fail.Store(true)
	if b, err := srv.answer(ctx, k, 2); err != nil || string(b.gz) != string(first.gz) && len(b.gz) == 0 {
		t.Errorf("a failed render: %v, want the last bytes", err)
	}
	if srv.bytes != len(srv.cache[k].gz) {
		t.Errorf("cache counts %d bytes, holds %d", srv.bytes, len(srv.cache[k].gz))
	}
}

// BenchmarkStatusServe is a status page answered from its cache: what
// every view but one in a while costs.
func BenchmarkStatusServe(b *testing.B) {
	srv := newStatusServer(func(string) (int64, int64, bool) { return 7, 1, true }, notMoved, &fakeStatus{page: testStatusPage()}, slog.Default())
	h := srv.handler()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = "status-acme.dock.example.net"
	r.Header.Set("Accept-Encoding", "gzip")
	b.ReportAllocs()
	for b.Loop() {
		clear(srv.limiter.buckets) // so the limiter never refuses
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			b.Fatalf("status %d", w.Code)
		}
	}
}

// BenchmarkRenderStatusPage is rendering a page of 100 components and
// gzipping it, as a render after a change does.
func BenchmarkRenderStatusPage(b *testing.B) {
	page := testStatusPage()
	c := page.Groups[0].Components[0]
	page.Groups = nil
	for range 10 {
		grp := apitypes.PublicStatusGroup{Name: "Group"}
		for range 10 {
			grp.Components = append(grp.Components, c)
		}
		page.Groups = append(page.Groups, grp)
	}
	srv := newStatusServer(nil, notMoved, &fakeStatus{page: page}, slog.Default())
	b.ReportAllocs()
	var size int
	for b.Loop() {
		body, err := srv.render(context.Background(), statusKey{id: 7, format: statusHTML})
		if err != nil {
			b.Fatal(err)
		}
		size = len(body.gz)
	}
	b.ReportMetric(float64(size), "gzip-bytes")
}

// testIncident is an open incident with two updates, one edited, whose
// words hold a link and markup.
func testIncident() apitypes.PublicIncident {
	at := time.Date(2026, 11, 10, 13, 48, 0, 0, time.UTC)
	return apitypes.PublicIncident{ID: "4f2kqz7mna", Title: "API <errors>", State: apitypes.IncidentIdentified, StartedAt: at,
		Components: []apitypes.StatusImpact{{Component: "API", Impact: apitypes.StatusPartialOutage}},
		Updates: []apitypes.PublicUpdate{
			{State: apitypes.IncidentIdentified, Message: "Found it, see https://acme.example/post.\n\nMoving <b>traffic</b>.", At: at.Add(14 * time.Minute), Edited: true},
			{State: apitypes.IncidentInvestigating, Message: "Looking.", At: at},
		}}
}

// Open incidents lead the page and status.json; each has its own page,
// the history lists them and the feed has one entry per update. What
// people wrote is escaped, with https links made links, and a day an
// outage incident ran is red.
func TestStatusIncidentPages(t *testing.T) {
	page := testStatusPage()
	inc := testIncident()
	page.Open = []apitypes.PublicIncident{inc}
	page.Groups[0].Components[1].Days[89].Impact = apitypes.StatusMajorOutage
	page.Groups[0].Components[1].Days[89].Incident = `Jobs "stuck"`
	src := &fakeStatus{page: page, inc: inc}
	h := newStatusServer(func(string) (int64, int64, bool) { return 7, 1, true }, notMoved, src, slog.Default()).handler()
	const host = "status-acme.dock.example.net"

	html := statusGet(h, host, "/", true).Body.String()
	for _, want := range []string{`<a href="/incidents/4f2kqz7mna">API &lt;errors&gt;</a>`, "Affects API", "b-partial_outage",
		`<a href="https://acme.example/post" rel="nofollow noopener">https://acme.example/post</a>.`, "Moving &lt;b&gt;traffic&lt;/b&gt;.",
		"<time>14:02</time>", "· edited", `class="r" title="10 Nov: 99.50%, 7 min down, Jobs &#34;stuck&#34;"`, `href="/history"`,
		`<span class="desc">10 Nov</span><a href="/incidents/4f2kqz7mna">API &lt;errors&gt;</a><span class="desc">Identified</span>`} {
		if !strings.Contains(html, want) {
			t.Errorf("page has no %q", want)
		}
	}
	if strings.Index(html, "Found it") > strings.Index(html, "Looking.") {
		t.Error("updates aren't newest first")
	}

	one := statusGet(h, host, "/incidents/4f2kqz7mna", true)
	if one.Code != http.StatusOK || !strings.Contains(one.Body.String(), "since 10 Nov 13:48 UTC") || strings.Contains(one.Body.String(), `href="/incidents/`) {
		t.Errorf("incident page: %d %s", one.Code, one.Body.String())
	}
	for _, path := range []string{"/incidents/zzzzzzzzzz", "/incidents/NOT-AN-ID", "/incidents/"} {
		if w := statusGet(h, host, path, true); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := statusGet(h, host, "/history", true); !strings.Contains(w.Body.String(), "<h2>November 2026</h2>") {
		t.Errorf("history: %s", w.Body.String())
	}

	w := statusGet(h, host, "/feed.atom", true)
	var feed atomFeed
	if err := xml.Unmarshal(w.Body.Bytes(), &feed); err != nil || len(feed.Entries) != 2 || feed.ID != "https://"+host+"/" ||
		feed.Entries[0].Link.Href != "https://"+host+"/incidents/4f2kqz7mna" || feed.Entries[0].Title != "API <errors>: Identified" ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "application/atom+xml") {
		t.Errorf("feed: %v %+v", err, feed)
	}
	// Updates posted in one second (a window's Scheduled and In
	// progress) are two entries to a reader, by their own IDs.
	at := time.Date(2026, 11, 13, 2, 0, 0, 0, time.UTC)
	b, err := renderStatusFeed(apitypes.PublicStatusFeed{Title: "Acme", Updated: at, Entries: []apitypes.PublicFeedEntry{
		{Incident: "m2kqz7mnab", Title: "Window", Update: 8, PublicUpdate: apitypes.PublicUpdate{State: apitypes.MaintenanceInProgress, At: at}},
		{Incident: "m2kqz7mnab", Title: "Window", Update: 7, PublicUpdate: apitypes.PublicUpdate{State: apitypes.MaintenanceScheduled, At: at}},
	}}, "https://"+host)
	if err != nil {
		t.Fatal(err)
	}
	var same atomFeed
	if err := xml.Unmarshal(b, &same); err != nil || len(same.Entries) != 2 || same.Entries[0].ID != "https://"+host+"/incidents/m2kqz7mnab#u8" || same.Entries[1].ID == same.Entries[0].ID {
		t.Errorf("same-second feed: %v %+v", err, same.Entries)
	}

	var js statusJSONPage
	if err := json.Unmarshal(statusGet(h, host, "/status.json", true).Body.Bytes(), &js); err != nil || len(js.Incidents) != 1 ||
		js.Incidents[0].URL != "/incidents/4f2kqz7mna" || len(js.Incidents[0].Updates) != 2 {
		t.Errorf("status.json incidents: %+v, %v", js.Incidents, err)
	}
}

// A window shows with its time and components, in blue; its days are
// marked; status.json lists it under maintenance.
func TestStatusMaintenancePage(t *testing.T) {
	page := testStatusPage()
	start := time.Date(2026, 11, 13, 2, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)
	page.Maintenance = []apitypes.PublicIncident{{ID: "m2kqz7mnab", Title: "Database upgrade", Kind: apitypes.KindMaintenance,
		State: apitypes.MaintenanceScheduled, StartedAt: start, EndsAt: &end,
		Components: []apitypes.StatusImpact{{Component: "API", Impact: apitypes.StatusMaintenance}},
		Updates:    []apitypes.PublicUpdate{{State: apitypes.MaintenanceScheduled, Message: "Writes pause.", At: start.Add(-48 * time.Hour)}}}}
	page.Groups[0].Components[0].Days[88].Maintenance = true
	b, err := renderStatusPage(page)
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	for _, want := range []string{"b-maintenance", "Fri 13 Nov 02:00 to 02:30 UTC", "Affects API", ">Scheduled<", `class="b" title="9 Nov: 100%, maintenance"`} {
		if !strings.Contains(html, want) {
			t.Errorf("page has no %q", want)
		}
	}
	js, err := renderStatusJSON(page)
	if err != nil || !strings.Contains(string(js), `"maintenance":[{"id":"m2kqz7mnab"`) || !strings.Contains(string(js), `"ends_at":"2026-11-13T02:30:00Z"`) {
		t.Errorf("status.json: %s, %v", js, err)
	}
}

// A day's colour says how long it was confirmed down (ADR 0073, day
// colours): under 5 minutes amber, 5 or more red, maintenance blue
// unless it was red, and the hover gives the day's number and minutes.
func TestStatusDayColours(t *testing.T) {
	pct := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		day         apitypes.StatusDay
		class, hint string
	}{
		{apitypes.StatusDay{Date: "2026-11-10"}, "n", "10 Nov: no data"},
		{apitypes.StatusDay{Date: "2026-11-10", Uptime: pct(100)}, "g", "10 Nov: 100%"},
		{apitypes.StatusDay{Date: "2026-11-10", Uptime: pct(99.79), Outage: true, DownMinutes: 3}, "w", "10 Nov: 99.79%, 3 min down"},
		{apitypes.StatusDay{Date: "2026-11-10", Uptime: pct(99.65), Outage: true, DownMinutes: 5}, "r", "10 Nov: 99.65%, 5 min down"},
		{apitypes.StatusDay{Date: "2026-11-10", Uptime: pct(100), Impact: apitypes.StatusDegraded, Incident: "Slow"}, "w", "10 Nov: 100%, Slow"},
		{apitypes.StatusDay{Date: "2026-11-10", Uptime: pct(100), Impact: apitypes.StatusPartialOutage, Incident: "Errors"}, "r", "10 Nov: 100%, Errors"},
		{apitypes.StatusDay{Date: "2026-11-10", Uptime: pct(99.9), Outage: true, DownMinutes: 1, Maintenance: true}, "b", "10 Nov: 99.90%, 1 min down, maintenance"},
		{apitypes.StatusDay{Date: "2026-11-10", Uptime: pct(95), Outage: true, DownMinutes: 72, Maintenance: true}, "r", "10 Nov: 95.00%, 72 min down, maintenance"},
	} {
		if got := statusDayOf(tc.day, true); got.Class != tc.class || got.Title != tc.hint {
			t.Errorf("%+v: %s %q, want %s %q", tc.day, got.Class, got.Title, tc.class, tc.hint)
		}
	}
	// A page without numbers says whether it was down, and for how long.
	if got := statusDayOf(apitypes.StatusDay{Date: "2026-11-10", Uptime: pct(99), Outage: true, DownMinutes: 2}, false); got.Class != "w" || got.Title != "10 Nov: 2 min down" {
		t.Errorf("without numbers: %+v", got)
	}
}
