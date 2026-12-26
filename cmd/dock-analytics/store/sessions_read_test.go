package store

import (
	"context"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// TestSessionList lists three sessions newest first: one bounced, one
// reaching the goal over a minute with a slow page and an error, one
// from the day before (left out). Flags, filters and paging narrow it,
// and a session's events come back in order.
func TestSessionList(t *testing.T) {
	s := open(t)
	slow := at(2, 2*time.Hour, "/")
	slow.FirstByte = 1500
	buy := at(2, 2*time.Hour+40*time.Second, "/checkout")
	buy.Kind, buy.Name, buy.Path = analytics.KindEvent, "purchase", "/checkout"
	yesterday := at(9, -3*time.Hour, "/")
	write(t, s, "server-1", 1,
		yesterday,
		at(1, time.Hour, "/blog"),
		slow, at(2, 2*time.Hour+30*time.Second, "/checkout"), buy, at(2, 2*time.Hour+70*time.Second, "/thanks"),
		boom(2, 2*time.Hour+50*time.Second, 7, "x is undefined"),
		at(3, 3*time.Hour, "/"), at(3, 3*time.Hour+10*time.Second, "/pricing"),
	)
	ctx := context.Background()
	// The one-page visit's recording starts after its only page view.
	if _, _, err := s.WriteReplay(ctx, "replay:server:1", 1, []analytics.ReplayChunk{chunk(1, 77, 0, time.Hour+10*time.Second, "[]")}, nil); err != nil {
		t.Fatal(err)
	}
	goal := []analytics.GoalSpec{{Kind: analytics.GoalEvent, Match: "purchase"}}
	got, err := s.Sessions(ctx, analytics.SessionsQuery{Query: dayQuery, Goals: goal})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sessions) != 3 || got.Next != "" {
		t.Fatalf("sessions %+v, want 3 and no more", got)
	}
	v3, v2, v1 := got.Sessions[0], got.Sessions[1], got.Sessions[2]
	if v3.Entry != "/" || v3.Exit != "/pricing" || v3.Pages != 2 || v3.Goal {
		t.Errorf("newest %+v, want / to /pricing, 2 pages, no goal", v3)
	}
	if v2.Pages != 3 || v2.Events != 1 || v2.Errors != 1 || !v2.Goal || v2.SlowestByte != 1500 || v2.End-v2.Start != 70_000 || v2.Exit != "/thanks" {
		t.Errorf("second %+v, want 3 pages, an event, an error, the goal, a slow page, 70 s", v2)
	}
	if v1.Pages != 1 || v1.Entry != "/blog" || v1.Exit != "/blog" || v1.Replay == "" {
		t.Errorf("oldest %+v, want one page of /blog with its replay", v1)
	}
	for _, c := range []struct {
		only []analytics.SessionFlag
		want int
	}{
		{[]analytics.SessionFlag{analytics.FlagBounced}, 1},
		{[]analytics.SessionFlag{analytics.FlagLong}, 1},
		{[]analytics.SessionFlag{analytics.FlagGoal, analytics.FlagSlow, analytics.FlagError}, 1},
		{[]analytics.SessionFlag{analytics.FlagReplay}, 1},
	} {
		got, err := s.Sessions(ctx, analytics.SessionsQuery{Query: dayQuery, Goals: goal, Only: c.only})
		if err != nil || len(got.Sessions) != c.want {
			t.Errorf("only %v: %d sessions (%v), want %d", c.only, len(got.Sessions), err, c.want)
		}
	}
	// A session matches when any event does: all its pages still count.
	q := dayQuery
	q.Filters = []analytics.Filter{{Dimension: analytics.DimPage, Op: analytics.OpIs, Value: "/thanks"}}
	if got, err := s.Sessions(ctx, analytics.SessionsQuery{Query: q}); err != nil || len(got.Sessions) != 1 || got.Sessions[0].Pages != 3 {
		t.Errorf("filtered by /thanks: %+v (%v), want the 3-page session", got, err)
	}
	page, err := s.Sessions(ctx, analytics.SessionsQuery{Query: dayQuery, Limit: 2})
	if err != nil || len(page.Sessions) != 2 || page.Next == "" {
		t.Fatalf("first page %+v (%v), want 2 and more", page, err)
	}
	rest, err := s.Sessions(ctx, analytics.SessionsQuery{Query: dayQuery, Limit: 2, Before: page.Next})
	if err != nil || len(rest.Sessions) != 1 || rest.Next != "" || rest.Sessions[0].Entry != "/blog" {
		t.Errorf("next page %+v (%v), want the /blog session", rest, err)
	}
	if _, err := s.Sessions(ctx, analytics.SessionsQuery{Query: dayQuery, Only: []analytics.SessionFlag{"tall"}}); err == nil {
		t.Error("an unknown flag was taken")
	}

	events, err := s.Session(ctx, analytics.SessionQuery{Site: 1, Session: v2.ID, At: v2.Start})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []analytics.Kind
	for _, e := range events {
		kinds = append(kinds, e.Kind)
	}
	want := []analytics.Kind{analytics.KindPageview, analytics.KindPageview, analytics.KindEvent, analytics.KindError, analytics.KindPageview}
	if len(events) != len(want) || events[0].FirstByte != 1500 || events[2].Name != "purchase" || events[3].Name != "TypeError" {
		t.Fatalf("events %+v, want page, page, purchase, error, page", events)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Errorf("event %d is kind %d, want %d", i, kinds[i], want[i])
		}
	}
}

// TestSessionPagesAndLateMatches pages one at a time through two
// sessions that began in the same millisecond and a later one, and finds
// a session that began before midnight by a page it reached after.
func TestSessionPagesAndLateMatches(t *testing.T) {
	s := open(t)
	write(t, s, "server-1", 1,
		at(1, time.Hour, "/a"), at(2, time.Hour, "/b"), at(3, 2*time.Hour, "/c"),
		at(4, 24*time.Hour-time.Minute, "/"), at(4, 24*time.Hour+time.Minute, "/thanks"),
	)
	ctx := context.Background()
	seen := map[string]bool{}
	before := ""
	for range 5 {
		page, err := s.Sessions(ctx, analytics.SessionsQuery{Query: dayQuery, Limit: 1, Before: before})
		if err != nil || len(page.Sessions) != 1 {
			t.Fatalf("page after %q: %+v (%v)", before, page, err)
		}
		seen[page.Sessions[0].Entry] = true
		if before = page.Next; before == "" {
			break
		}
	}
	if len(seen) != 4 {
		t.Errorf("paged through %v, want all 4 sessions", seen)
	}
	// A week reads back past the newest day for a full page.
	week := analytics.Query{Site: 1, From: day0.Add(-6 * 24 * time.Hour).UnixMilli(), To: dayQuery.To}
	write(t, s, "server-1", 2, at(5, -5*24*time.Hour, "/old"))
	if got, err := s.Sessions(ctx, analytics.SessionsQuery{Query: week, Limit: 10}); err != nil || len(got.Sessions) != 5 || got.Sessions[4].Entry != "/old" {
		t.Errorf("a week: %+v (%v), want 5 sessions ending with /old", got, err)
	}
	q := dayQuery
	q.Filters = []analytics.Filter{{Dimension: analytics.DimPage, Op: analytics.OpIs, Value: "/thanks"}}
	got, err := s.Sessions(ctx, analytics.SessionsQuery{Query: q})
	if err != nil || len(got.Sessions) != 1 || got.Sessions[0].Pages != 2 {
		t.Errorf("filtered by /thanks: %+v (%v), want the session that reached it after midnight", got, err)
	}
	j, err := s.Journeys(ctx, analytics.JourneysQuery{Query: q, Steps: 2})
	if err != nil || len(j) != 1 || len(j[0].Pages) != 2 {
		t.Errorf("journeys by /thanks: %+v (%v), want / then /thanks", j, err)
	}
}

// TestSessionWindowReadsLateEvents reads a window that starts a minute
// before a session, whose late event is older than the window: the
// session still counts it.
func TestSessionWindowReadsLateEvents(t *testing.T) {
	s := open(t)
	write(t, s, "server-1", 1, at(6, time.Minute, "/start"))
	write(t, s, "server-1", 2, at(6, -time.Minute, "/earlier"))
	week := analytics.SessionsQuery{Site: 1, From: day0.Add(-6 * 24 * time.Hour).UnixMilli(), To: dayQuery.To}
	page, err := s.sessionPage(context.Background(), week, day0.UnixMilli(), dayQuery.To, nil, 10)
	if err != nil || len(page.sessions) != 1 || page.sessions[0].Pages != 2 || page.sessions[0].Entry != "/earlier" {
		t.Errorf("window from midnight: %+v (%v), want one session of 2 pages from /earlier", page.sessions, err)
	}
}

// TestJourneys counts the paths of the sessions' first pages: two took
// / then /pricing (one reloading / first, which is no step), one / alone,
// one /blog then / then /pricing.
func TestJourneys(t *testing.T) {
	s := open(t)
	write(t, s, "server-1", 1,
		at(1, time.Hour, "/"), at(1, time.Hour+30*time.Second, "/"), at(1, time.Hour+time.Minute, "/pricing"),
		at(2, 2*time.Hour, "/"), at(2, 2*time.Hour+time.Minute, "/pricing"), at(2, 2*time.Hour+2*time.Minute, "/docs"),
		at(3, 3*time.Hour, "/"),
		at(4, 4*time.Hour, "/blog"), at(4, 4*time.Hour+time.Minute, "/"), at(4, 4*time.Hour+2*time.Minute, "/pricing"),
	)
	got, err := s.Journeys(context.Background(), analytics.JourneysQuery{Query: dayQuery, Steps: 2})
	if err != nil {
		t.Fatal(err)
	}
	want := []analytics.Journey{{Pages: []string{"/", "/pricing"}, Sessions: 2}, {Pages: []string{"/"}, Sessions: 1}, {Pages: []string{"/blog", "/"}, Sessions: 1}}
	if len(got) != len(want) {
		t.Fatalf("journeys %+v, want %+v", got, want)
	}
	for i := range want {
		if fmtPages(got[i]) != fmtPages(want[i]) {
			t.Errorf("journey %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if _, err := s.Journeys(context.Background(), analytics.JourneysQuery{Query: dayQuery, Steps: 9}); err == nil {
		t.Error("9 steps were taken")
	}
}

func fmtPages(j analytics.Journey) string {
	out := ""
	for _, p := range j.Pages {
		out += p + " > "
	}
	return out + string(rune('0'+j.Sessions))
}

// TestSessionFlagsAfterTheRange finds a session that began just before
// the range's end by what it did after it: a slow page, the goal, an
// error. The session is whole in the range it began in.
func TestSessionFlagsAfterTheRange(t *testing.T) {
	s := open(t)
	slow := at(1, 24*time.Hour+time.Minute, "/thanks")
	slow.FirstByte = analytics.SlowFirstByte
	write(t, s, "server-1", 1, at(1, 24*time.Hour-time.Minute, "/"), slow, boom(1, 24*time.Hour+2*time.Minute, 7, "x is undefined"),
		at(2, time.Hour, "/"))
	goals := []analytics.GoalSpec{{Kind: analytics.GoalPage, Match: "/thanks"}}
	for _, only := range [][]analytics.SessionFlag{{analytics.FlagSlow}, {analytics.FlagGoal}, {analytics.FlagError}, {analytics.FlagSlow, analytics.FlagGoal, analytics.FlagError}} {
		got, err := s.Sessions(context.Background(), analytics.SessionsQuery{Query: dayQuery, Goals: goals, Only: only})
		if err != nil || len(got.Sessions) != 1 || got.Sessions[0].Pages != 2 || got.Sessions[0].Errors != 1 {
			t.Errorf("only %v: %+v (%v), want the session that began before midnight, whole", only, got.Sessions, err)
		}
	}
}

// TestJourneysInSlices reads three days of sessions, some across an
// hour's or a day's end, in one slice and in a slice per hour: the same
// journeys in the same order, whatever the filter and steps.
func TestJourneysInSlices(t *testing.T) {
	s := open(t)
	r := rand.New(rand.NewPCG(1, 2))
	var events []analytics.Event
	for v := range uint64(600) {
		start := time.Duration(r.Int64N(int64(72 * time.Hour)))
		for i := range 1 + r.IntN(7) {
			events = append(events, at(v+1, start+time.Duration(i)*7*time.Minute, "/"+string(rune('a'+r.IntN(4)))))
		}
	}
	write(t, s, "server-1", 1, events...)
	q := analytics.Query{Site: 1, From: day0.Add(90 * time.Minute).UnixMilli(), To: day0.Add(70*time.Hour + 20*time.Minute).UnixMilli()}
	page := analytics.Filter{Dimension: analytics.DimPage, Op: analytics.OpIs, Value: "/a"}
	for _, filters := range [][]analytics.Filter{nil, {page}} {
		for steps := 2; steps <= analytics.MaxSteps; steps++ {
			q.Filters = filters
			var got [2][]analytics.Journey
			for i, slice := range []int64{journeySlice, 1} {
				s.journeySlice = slice
				var err error
				if got[i], err = s.Journeys(context.Background(), analytics.JourneysQuery{Query: q, Steps: steps}); err != nil || len(got[i]) < 10 {
					t.Fatalf("%d steps, slices of %d: %d journeys (%v)", steps, slice, len(got[i]), err)
				}
			}
			if !reflect.DeepEqual(got[0], got[1]) {
				t.Errorf("%d steps, filters %v: one slice %+v, a slice per hour %+v", steps, filters, got[0], got[1])
			}
		}
	}
}

// TestYearInLittleMemory reads a year of 400,000 sessions with 48 MB of
// memory, 32 for people: rare sessions, journeys and people, each of
// which ran out of it when it held every session or person whole, and
// pages with exact visitors.
func TestYearInLittleMemory(t *testing.T) {
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "a.duckdb"), Options{MemoryLimit: 48 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	write(t, s, "server-1", 1, at(1, 0, "/"))
	if _, err := s.db.Exec(`INSERT INTO events BY NAME
SELECT e.* REPLACE (e.ts + INTERVAL (n * 75 + v * 20) SECOND AS ts, e.ts + INTERVAL (n * 75) SECOND AS session_start, hash(n) AS session_id, hash(n) AS visitor_id,
    hash(n // 2) AS person_id, '/page-' || (n * (v + 3) % 50) AS path, v = 0 AS entry, if(n % 40000 = 7, 2000, 0) AS first_byte)
FROM range(400000) a(n), range(2) b(v), events e`); err != nil {
		t.Fatal(err)
	}
	s.journeySlice = 200_000
	ctx := context.Background()
	q := analytics.Query{Site: 1, From: day0.UnixMilli(), To: day0.Add(365 * 24 * time.Hour).UnixMilli()}
	if got, err := s.Sessions(ctx, analytics.SessionsQuery{Query: q, Only: []analytics.SessionFlag{analytics.FlagSlow}}); err != nil || len(got.Sessions) != 10 {
		t.Errorf("slow sessions: %d (%v), want 10", len(got.Sessions), err)
	}
	if got, err := s.Journeys(ctx, analytics.JourneysQuery{Query: q, Steps: 4}); err != nil || len(got) == 0 {
		t.Errorf("journeys: %d (%v), want some", len(got), err)
	}
	if got, err := s.Pages(ctx, analytics.PagesQuery{Query: q}); err != nil || len(got) != 51 || got[0].Visitors != 24_000 {
		t.Errorf("pages: %d (%v), want 51, the first with 24,000 visitors", len(got), err)
	}
	if _, err := s.db.Exec("SET GLOBAL memory_limit = '32MiB'"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Users(ctx, analytics.UsersQuery{Query: q}); err != nil || len(got) != analytics.MaxUsers || got[0].Sessions != 2 || got[0].Pageviews != 4 {
		t.Errorf("users: %d (%v), want %d with 2 sessions of 2 pages", len(got), err, analytics.MaxUsers)
	}
}

// TestFreedMemoryGoesBack: the store returns freed memory in small steps,
// without which long reads nearly double their peak.
func TestFreedMemoryGoesBack(t *testing.T) {
	var step string
	if err := open(t).db.QueryRow("SELECT current_setting('allocator_bulk_deallocation_flush_threshold')").Scan(&step); err != nil || step != "3.8 MiB" {
		t.Errorf("freed memory goes back in steps of %q (%v), want 4 MB", step, err)
	}
}
