// Package fakestore is an in-memory analytics store behind the real
// store's HTTP API (analytics.Client's paths), for core's tests and for
// running the daemon on the fake runtime. It keeps every event and
// answers queries by scanning them; it has no sessions or rollups, so
// sessions, bounce rate, durations and entry and exit pages stay empty.
// Errors and Web Vitals are kept apart, as the real store keeps them.
package fakestore

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// Store is the fake. The zero value is not usable; use New.
type Store struct {
	token string

	mu     sync.Mutex
	events []analytics.Event
	errs   []analytics.Event
	vitals []analytics.Event

	bots    []analytics.Event
	groups  map[[2]uint64]bool
	replays []analytics.ReplayChunk
	cursors map[string]uint64

	down bool

	old bool

	compareless bool

	calls map[string]int
}

// New returns an empty store that wants token.
func New(token string) *Store {
	return &Store{token: token, cursors: map[string]uint64{}, groups: map[[2]uint64]bool{}, calls: map[string]int{}}
}

// Events returns a copy of the events written.
func (s *Store) Events() []analytics.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

// SetDown makes the store answer 503 (true) or work again.
func (s *Store) SetDown(down bool) {
	s.mu.Lock()
	s.down = down
	s.mu.Unlock()
}

// SetCompareless makes DashboardPath ignore the query's Compare, as a
// store from before it (true), or follow it again.
func (s *Store) SetCompareless(on bool) {
	s.mu.Lock()
	s.compareless = on
	s.mu.Unlock()
}

// SetOld makes the store answer DashboardPath 404, as one from before
// the path (true), or answer it again.
func (s *Store) SetOld(old bool) {
	s.mu.Lock()
	s.old = old
	s.mu.Unlock()
}

// Calls returns how many requests each path has had.
func (s *Store) Calls() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.calls)
}

// Handler serves the store's API.
func (s *Store) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+analytics.HealthPath, func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		h := analytics.Health{Version: "fake", Events: int64(len(s.events))}
		s.mu.Unlock()
		reply(w, h)
	})
	mux.HandleFunc("POST "+analytics.WritePath, s.auth(s.write))
	mux.HandleFunc("GET "+analytics.CursorPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		pos := s.cursors[r.URL.Query().Get("source")]
		s.mu.Unlock()
		reply(w, analytics.CursorResult{Position: pos})
	}))
	mux.HandleFunc("POST "+analytics.OverviewPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.Query
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.overview(q))
	}))
	mux.HandleFunc("POST "+analytics.SeriesPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.SeriesQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.series(q))
	}))
	mux.HandleFunc("POST "+analytics.BreakdownPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.BreakdownQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.breakdown(q))
	}))
	mux.HandleFunc("POST "+analytics.DashboardPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		old := s.old
		s.mu.Unlock()
		var q analytics.DashboardQuery
		switch {
		case old:
			http.NotFound(w, r)
			return
		case json.UnmarshalRead(r.Body, &q) != nil:
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		if s.compareless {
			q.Compare = analytics.ComparePrevious
		}
		s.mu.Unlock()
		d := analytics.Dashboard{Overview: s.overview(q.Query), Compare: q.Compare,
			Series: s.series(analytics.SeriesQuery{Query: q.Query, Bucket: q.Bucket}), Breakdowns: map[analytics.Dimension][]analytics.Row{}}
		if prev, ok := q.Previous(); ok {
			d.Previous = s.overview(prev)
		}
		for _, dim := range q.Dimensions {
			d.Breakdowns[dim] = s.breakdown(analytics.BreakdownQuery{Query: q.Query, Dimension: dim, Limit: q.Limit})
		}
		reply(w, d)
	}))
	mux.HandleFunc("POST "+analytics.BotsPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.BotsQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.botsOf(q))
	}))
	mux.HandleFunc("POST "+analytics.PlacesPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.PlacesQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.places(q))
	}))
	mux.HandleFunc("POST "+analytics.ServersPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.ServersQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.servers(q))
	}))
	mux.HandleFunc("POST "+analytics.LocatePath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.LocateQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, locate(q))
	}))
	mux.HandleFunc("POST "+analytics.SessionsPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.SessionsQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.sessionList(q))
	}))
	mux.HandleFunc("POST "+analytics.SessionPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.SessionQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.sessionEvents(q))
	}))
	mux.HandleFunc("POST "+analytics.PagesPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.PagesQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.pages(q))
	}))
	mux.HandleFunc("POST "+analytics.EventsPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.EventsQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.customEvents(q))
	}))
	mux.HandleFunc("POST "+analytics.EventPropsPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.EventPropsQuery
		if json.UnmarshalRead(r.Body, &q) != nil || q.Event == "" {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.eventProps(q))
	}))
	mux.HandleFunc("POST "+analytics.UsersPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.UsersQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.users(q))
	}))
	mux.HandleFunc("POST "+analytics.UserPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.UserQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.userDays(q))
	}))
	mux.HandleFunc("POST "+analytics.RetentionPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.RetentionQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.retention(q))
	}))
	mux.HandleFunc("POST "+analytics.JourneysPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.JourneysQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.journeys(q))
	}))
	mux.HandleFunc("POST "+analytics.ComparePath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.CompareQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.compare(q))
	}))
	mux.HandleFunc("POST "+analytics.LivePath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.LiveQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.live(q))
	}))
	mux.HandleFunc("POST "+analytics.ErrorsPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.ErrorsQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		groups := s.errorGroups(q.Query)
		res := analytics.ErrorsResult{Groups: groups, Summary: analytics.ErrorSummary{Groups: int64(len(groups))}}
		for _, g := range groups {
			res.Summary.Errors += g.Count
		}
		res.Series, res.Summary.Visitors = s.errorSeries(q)
		for i := range res.Groups {
			res.Groups[i].Series = s.groupSeries(q, res.Groups[i].Group)
		}
		res.Summary.Sessions = res.Summary.Visitors
		reply(w, res)
	}))
	mux.HandleFunc("POST "+analytics.ErrorPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.ErrorQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		for _, g := range s.errorGroups(q.Query) {
			if g.Group == q.Group {
				reply(w, analytics.ErrorDetail{ErrorGroup: g, Recent: s.recentErrors(q)})
				return
			}
		}
		http.Error(w, "this site has no error group "+q.Group, http.StatusBadRequest)
	}))
	mux.HandleFunc("POST "+analytics.VitalsPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.VitalsQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.vitalsOf(q))
	}))
	mux.HandleFunc("POST "+analytics.TrafficPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.TrafficQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		counts := map[[2]int64]int64{}
		for _, e := range s.events {
			ago := (q.Hour + 3_599_999 - e.Time) / 86_400_000
			if e.Kind == analytics.KindPageview && e.Time <= q.Hour+3_599_999 && ago <= int64(q.Days) && e.Time >= q.Hour-ago*86_400_000 {
				counts[[2]int64{e.Site, ago}]++
			}
		}
		s.mu.Unlock()
		out := []analytics.TrafficRow{}
		for k, n := range counts {
			out = append(out, analytics.TrafficRow{Site: k[0], DaysAgo: int(k[1]), Pageviews: n})
		}
		reply(w, out)
	}))
	mux.HandleFunc("POST "+analytics.GoalsPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.GoalsQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		out := make([]analytics.GoalResult, len(q.Goals))
		for i, g := range q.Goals {
			visitors := map[uint64]bool{}
			for _, e := range s.events {
				if matches(e, q.Query) && reaches(e, g) {
					visitors[e.Visitor] = true
					out[i].Count++
				}
			}
			out[i].Visitors, out[i].Sessions = int64(len(visitors)), int64(len(visitors))
		}
		reply(w, out)
	}))
	mux.HandleFunc("POST "+analytics.FunnelPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.FunnelQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()

		step := map[uint64]int{}
		for _, e := range s.events {
			if !matches(e, q.Query) {
				continue
			}
			if n := step[e.Visitor]; n < len(q.Steps) && reaches(e, q.Steps[n]) {
				step[e.Visitor] = n + 1
			}
		}
		out := make([]analytics.FunnelStep, len(q.Steps))
		for _, n := range step {
			for i := range n {
				out[i].Sessions++
				out[i].Visitors++
			}
		}
		reply(w, out)
	}))
	mux.HandleFunc("POST "+analytics.ReplayWritePath, s.auth(s.writeReplay))
	mux.HandleFunc("POST "+analytics.ReplaysPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.ReplaysQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		reply(w, s.replayList(q.Site, func(ch analytics.ReplayChunk) bool { return ch.Time >= q.From && ch.Time < q.To }))
	}))
	mux.HandleFunc("POST "+analytics.ReplayPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.ReplayQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		for _, rp := range s.replayList(q.Site, func(analytics.ReplayChunk) bool { return true }) {
			if rp.ID == q.ID {
				reply(w, analytics.ReplayDetail{Replay: rp, SegmentList: []analytics.ReplaySegment{{ID: rp.ID, Start: rp.Start, End: rp.End}},
					Timeline: []analytics.TimelineItem{}})
				return
			}
		}
		http.Error(w, "this site has no replay "+q.ID, http.StatusBadRequest)
	}))
	mux.HandleFunc("GET "+analytics.ReplayDataPath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, sg := range r.URL.Query()["segment"] {
			_, _ = io.WriteString(w, `{"segment":"`+sg+`"}`+"\n")
			for _, ch := range s.replays {
				if id(ch.Site) == r.URL.Query().Get("site") && fmt.Sprintf("%016x", ch.Segment) == sg {
					if zr, err := gzip.NewReader(bytes.NewReader(ch.Data)); err == nil {
						_, _ = io.Copy(w, zr)
						_, _ = w.Write([]byte{'\n'})
					}
				}
			}
		}
	}))
	mux.HandleFunc("POST "+analytics.ReplayPrunePath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.ReplayPrune
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		before := len(s.replays)
		s.replays = slices.DeleteFunc(s.replays, func(ch analytics.ReplayChunk) bool { return ch.Site == q.Site && ch.Time < q.Before })
		n := before - len(s.replays)
		s.mu.Unlock()
		reply(w, analytics.PruneResult{Deleted: int64(n)})
	}))
	mux.HandleFunc("POST "+analytics.PrunePath, s.auth(func(w http.ResponseWriter, r *http.Request) {
		var q analytics.PruneQuery
		if json.UnmarshalRead(r.Body, &q) != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		kept := s.events[:0]
		var n int64
		for _, e := range s.events {
			if e.Site == q.Site && e.Time < q.Before {
				n++
				continue
			}
			kept = append(kept, e)
		}
		s.events = kept

		day := q.Before - q.Before%86_400_000
		bots := s.bots[:0]
		for _, e := range s.bots {
			if e.Site != q.Site || e.Time >= day {
				bots = append(bots, e)
			}
		}
		s.bots = bots
		s.mu.Unlock()
		reply(w, analytics.PruneResult{Deleted: n})
	}))
	mux.HandleFunc("GET "+analytics.SnapshotPath, s.auth(func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		b, err := json.Marshal(snapshot{Events: s.events, Bots: s.bots, Cursors: s.cursors})
		events := len(s.events)
		s.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.Header().Set(analytics.SnapshotEventsHeader, strconv.Itoa(events))
		_, _ = w.Write(b)
	}))
	mux.HandleFunc("PUT "+analytics.RestorePath, s.auth(s.restore))
	mux.HandleFunc("POST "+analytics.GeoIPPath, s.auth(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, analytics.GeoIP{Month: "fake"})
	}))
	return mux
}

type snapshot struct {
	Events  []analytics.Event `json:"events"`
	Bots    []analytics.Event `json:"bots,omitempty"`
	Cursors map[string]uint64 `json:"cursors"`
}

func (s *Store) restore(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var snap snapshot
	if err := json.UnmarshalRead(bytes.NewReader(raw), &snap); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) > 0 || len(s.bots) > 0 {
		http.Error(w, "this store holds events; only an empty store takes another's data", http.StatusConflict)
		return
	}
	s.events, s.bots, s.cursors = snap.Events, snap.Bots, snap.Cursors
	if s.cursors == nil {
		s.cursors = map[string]uint64{}
	}
	sum := sha256.Sum256(raw)
	reply(w, analytics.Restored{Bytes: int64(len(raw)), SHA256: hex.EncodeToString(sum[:])})
}

func (s *Store) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		down := s.down
		s.calls[r.URL.Path]++
		s.mu.Unlock()
		switch {
		case down:
			http.Error(w, "starting", http.StatusServiceUnavailable)
		case r.Header.Get("Authorization") != "Bearer "+s.token:
			http.Error(w, "wrong token", http.StatusUnauthorized)
		default:
			next(w, r)
		}
	}
}

func (s *Store) write(w http.ResponseWriter, r *http.Request) {
	source := r.URL.Query().Get("source")
	pos, err := strconv.ParseUint(r.URL.Query().Get("position"), 10, 64)
	if source == "" || err != nil {
		http.Error(w, "source and position are required", http.StatusBadRequest)
		return
	}
	var batch []analytics.Event
	sc := bufio.NewScanner(r.Body)
	sc.Buffer(nil, analytics.MaxEventBytes)
	for sc.Scan() {
		var e analytics.Event
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			batch = append(batch, e)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if pos <= s.cursors[source] {
		reply(w, analytics.WriteResult{})
		return
	}
	s.cursors[source] = pos
	var res analytics.WriteResult
	for _, e := range batch {
		e.Server = analytics.AnsweredBy(source, e)
		switch {
		case e.Kind == analytics.KindError && e.Error != nil:
			s.errs = append(s.errs, e)
			if k := [2]uint64{uint64(e.Site), e.Error.Group}; !s.groups[k] {
				s.groups[k] = true
				res.NewErrors = append(res.NewErrors, analytics.NewError{Site: e.Site, Group: groupHex(e.Error.Group),
					Type: e.Error.Type, Message: e.Name, Path: e.Path, Release: e.Release})
			}
		case e.Kind == analytics.KindVitals && e.Vitals != nil:
			s.vitals = append(s.vitals, e)
		case e.Kind == analytics.KindBot:
			s.bots = append(s.bots, e)
		default:
			s.events = append(s.events, e)
		}
	}
	res.Written = len(batch)
	reply(w, res)
}

func (s *Store) writeReplay(w http.ResponseWriter, r *http.Request) {
	source := r.URL.Query().Get("source")
	pos, err := strconv.ParseUint(r.URL.Query().Get("position"), 10, 64)
	if source == "" || err != nil {
		http.Error(w, "source and position are required", http.StatusBadRequest)
		return
	}
	var batch []analytics.ReplayChunk
	sc := bufio.NewScanner(r.Body)
	sc.Buffer(nil, analytics.MaxReplayLine)
	for sc.Scan() {
		var ch analytics.ReplayChunk
		if json.Unmarshal(sc.Bytes(), &ch) == nil {
			batch = append(batch, ch)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if pos <= s.cursors[source] {
		reply(w, analytics.WriteResult{})
		return
	}
	s.cursors[source] = pos
	s.replays = append(s.replays, batch...)
	reply(w, analytics.WriteResult{Written: len(batch)})
}

// Replays returns a copy of the replay chunks written.
func (s *Store) Replays() []analytics.ReplayChunk {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.replays)
}

func (s *Store) replayList(site int64, keep func(analytics.ReplayChunk) bool) []analytics.Replay {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []analytics.Replay{}
	at := map[uint64]int{}
	for _, ch := range s.replays {
		if ch.Site != site || !keep(ch) {
			continue
		}
		i, ok := at[ch.Segment]
		if !ok {
			i = len(out)
			at[ch.Segment] = i
			out = append(out, analytics.Replay{ID: fmt.Sprintf("%016x", ch.Segment), Start: ch.Time, Segments: 1, EntryPath: ch.Path,
				Browser: ch.Browser, OS: ch.OS, Device: ch.Device, Release: ch.Release})
		}
		out[i].End, out[i].ExitPath, out[i].Bytes = max(out[i].End, ch.Time), ch.Path, out[i].Bytes+int64(len(ch.Data))
	}
	slices.Reverse(out)
	return out
}

func groupHex(g uint64) string { return fmt.Sprintf("%016x", g) }

func (s *Store) errorGroups(q analytics.Query) []analytics.ErrorGroup {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []analytics.ErrorGroup{}
	at := map[uint64]int{}
	seen := map[int]map[uint64]bool{}
	for _, e := range s.errs {
		if e.Site != q.Site {
			continue
		}
		i, ok := at[e.Error.Group]
		if !ok {
			i = len(out)
			at[e.Error.Group] = i
			out = append(out, analytics.ErrorGroup{Group: groupHex(e.Error.Group), FirstSeen: e.Time, FirstRelease: e.Release})
		}
		g := &out[i]
		g.Type, g.Message, g.Frame, g.LastSeen = e.Error.Type, e.Name, e.Error.Frame, max(g.LastSeen, e.Time)
		if matches(e, q) {
			g.Count++
			if seen[i] == nil {
				seen[i] = map[uint64]bool{}
			}
			seen[i][e.Visitor] = true
		}
	}

	for i := range out {
		out[i].Visitors = int64(len(seen[i]))
		out[i].Sessions = out[i].Visitors
	}
	out = slices.DeleteFunc(out, func(g analytics.ErrorGroup) bool { return g.Count == 0 })
	slices.SortStableFunc(out, func(a, b analytics.ErrorGroup) int { return int(b.Count - a.Count) })
	return out
}

func (s *Store) recentErrors(q analytics.ErrorQuery) []analytics.ErrorOccurrence {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []analytics.ErrorOccurrence{}
	for i := len(s.errs) - 1; i >= 0 && len(out) < analytics.MaxErrorRecent; i-- {
		if e := s.errs[i]; matches(e, q.Query) && groupHex(e.Error.Group) == q.Group {
			out = append(out, analytics.ErrorOccurrence{Time: e.Time, Path: e.Path, Browser: e.Browser, OS: e.OS, Device: e.Device,
				Country: e.Country, Service: e.Service, Release: e.Release})
		}
	}
	return out
}

func (s *Store) vitalsOf(q analytics.VitalsQuery) analytics.VitalsResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := analytics.VitalsResult{Breakdowns: map[analytics.Dimension][]analytics.VitalsRow{}, Series: []analytics.VitalPoint{}}
	var loads []analytics.Event
	for _, e := range s.vitals {
		if matches(e, q.Query) {
			loads = append(loads, e)
		}
	}
	out.All = vitalsRow("", loads)
	for _, d := range q.Dimensions {
		groups := map[string][]analytics.Event{}
		for _, e := range loads {
			if v, ok := value(e, d); ok {
				groups[v] = append(groups[v], e)
			}
		}
		rows := make([]analytics.VitalsRow, 0, len(groups))
		for v, es := range groups {
			rows = append(rows, vitalsRow(v, es))
		}
		if len(rows) == 0 {
			continue
		}
		slices.SortFunc(rows, func(a, b analytics.VitalsRow) int { return int(b.Loads - a.Loads) })
		out.Breakdowns[d] = rows
	}
	metric := cmp.Or(q.Metric, analytics.VitalLCP)
	width := int64(86_400_000)
	if q.Bucket == analytics.BucketHour {
		width = 3_600_000
	}
	byBucket := map[int64][]float64{}
	for _, e := range loads {
		if v := vitalValue(e.Vitals, metric); v >= 0 {
			byBucket[e.Time-e.Time%width] = append(byBucket[e.Time-e.Time%width], v)
		}
	}
	for t, vs := range byBucket {
		out.Series = append(out.Series, analytics.VitalPoint{T: t, P75: p75(vs), Samples: int64(len(vs))})
	}
	slices.SortFunc(out.Series, func(a, b analytics.VitalPoint) int { return int(a.T - b.T) })
	return out
}

var vitalLimits = map[analytics.Vital][2]float64{
	analytics.VitalLCP: {2500, 4000}, analytics.VitalINP: {200, 500}, analytics.VitalCLS: {0.1, 0.25}, analytics.VitalFCP: {1800, 3000}, analytics.VitalTTFB: {800, 1800},
}

func vitalValue(v *analytics.Vitals, m analytics.Vital) float64 {
	switch m {
	case analytics.VitalINP:
		return v.INP
	case analytics.VitalCLS:
		return v.CLS
	case analytics.VitalFCP:
		return v.FCP
	case analytics.VitalTTFB:
		return v.TTFB
	}
	return v.LCP
}

func vitalsRow(value string, loads []analytics.Event) analytics.VitalsRow {
	stat := func(m analytics.Vital) analytics.VitalStat {
		var vs []float64
		st := analytics.VitalStat{P75: -1}
		for _, e := range loads {
			v := vitalValue(e.Vitals, m)
			if v < 0 {
				continue
			}
			vs = append(vs, v)
			if v <= vitalLimits[m][0] {
				st.Good++
			} else if v > vitalLimits[m][1] {
				st.Poor++
			}
		}
		if len(vs) > 0 {
			st.P75, st.Samples = p75(vs), int64(len(vs))
		}
		return st
	}
	return analytics.VitalsRow{Value: value, Loads: int64(len(loads)), LCP: stat(analytics.VitalLCP), INP: stat(analytics.VitalINP), CLS: stat(analytics.VitalCLS), FCP: stat(analytics.VitalFCP), TTFB: stat(analytics.VitalTTFB)}
}

func p75(vs []float64) float64 {
	vs = slices.Clone(vs)
	slices.Sort(vs)
	return vs[(len(vs)*3+3)/4-1]
}

func (s *Store) overview(q analytics.Query) analytics.Overview {
	s.mu.Lock()
	defer s.mu.Unlock()
	var o analytics.Overview
	visitors := map[uint64]bool{}
	for _, e := range s.events {
		if !matches(e, q) {
			continue
		}
		visitors[e.Visitor] = true
		if e.Kind == analytics.KindPageview {
			o.Pageviews++
		} else {
			o.Events++
		}
	}
	o.Visitors = int64(len(visitors))
	o.Sessions, o.BounceRate, o.Duration = sessionsOf(s.events, q)
	return o
}

const sessionGap = 30 * 60 * 1000

func sessionsOf(events []analytics.Event, q analytics.Query) (n int64, bounce float64, avg int64) {
	byVisitor := map[uint64][]analytics.Event{}
	for _, e := range events {
		if matches(e, q) {
			byVisitor[e.Visitor] = append(byVisitor[e.Visitor], e)
		}
	}
	var bounced, total int64
	for _, es := range byVisitor {
		slices.SortFunc(es, func(a, b analytics.Event) int { return int(a.Time - b.Time) })
		start, views := es[0].Time, 0
		end := func(last int64) {
			n++
			total += last - start
			if views <= 1 {
				bounced++
			}
		}
		for i, e := range es {
			if i > 0 && e.Time-es[i-1].Time > sessionGap {
				end(es[i-1].Time)
				start, views = e.Time, 0
			}
			if e.Kind == analytics.KindPageview {
				views++
			}
		}
		end(es[len(es)-1].Time)
	}
	if n > 0 {
		bounce, avg = float64(bounced)/float64(n), total/n
	}
	return n, bounce, avg
}

func (s *Store) series(q analytics.SeriesQuery) []analytics.Point {
	width := int64(60_000)
	switch q.Bucket {
	case analytics.BucketHour:
		width = 3_600_000
	case analytics.BucketDay:
		width = 86_400_000
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	type bucket struct {
		visitors  map[uint64]bool
		pageviews int64
	}
	buckets := map[int64]*bucket{}
	for _, e := range s.events {
		if !matches(e, q.Query) {
			continue
		}
		t := e.Time - e.Time%width
		b := buckets[t]
		if b == nil {
			b = &bucket{visitors: map[uint64]bool{}}
			buckets[t] = b
		}
		b.visitors[e.Visitor] = true
		if e.Kind == analytics.KindPageview {
			b.pageviews++
		}
	}
	out := make([]analytics.Point, 0, len(buckets))
	for t, b := range buckets {
		out = append(out, analytics.Point{T: t, Visitors: int64(len(b.visitors)), Pageviews: b.pageviews})
	}
	slices.SortFunc(out, func(a, b analytics.Point) int { return int(a.T - b.T) })
	return out
}

func (s *Store) breakdown(q analytics.BreakdownQuery) []analytics.Row {
	s.mu.Lock()
	defer s.mu.Unlock()
	type row struct {
		visitors map[uint64]bool
		count    int64
	}
	rows := map[string]*row{}
	for _, e := range s.events {
		v, known := value(e, q.Dimension)
		if !known || v == "" || !applies(e, q.Dimension) || !matches(e, q.Query) {
			continue
		}
		r := rows[v]
		if r == nil {
			r = &row{visitors: map[uint64]bool{}}
			rows[v] = r
		}
		r.visitors[e.Visitor] = true
		r.count++
	}
	out := make([]analytics.Row, 0, len(rows))
	for v, r := range rows {
		out = append(out, analytics.Row{Value: v, Visitors: int64(len(r.visitors)), Count: r.count})
	}
	slices.SortFunc(out, func(a, b analytics.Row) int {
		if a.Visitors != b.Visitors {
			return int(b.Visitors - a.Visitors)
		}
		return strings.Compare(a.Value, b.Value)
	})
	return out[:min(len(out), max(q.Limit, 1))]
}

func (s *Store) places(q analytics.PlacesQuery) []analytics.Place {
	s.mu.Lock()
	defer s.mu.Unlock()
	type key struct{ country, region, city string }
	type place struct {
		lat, lon float64
		visitors map[uint64]bool
	}
	at := map[key]*place{}
	for _, e := range s.events {
		if e.City == "" || e.Lat == 0 && e.Lon == 0 || !matches(e, q.Query) {
			continue
		}
		k := key{e.Country, e.Region, e.City}
		p := at[k]
		if p == nil {
			p = &place{lat: e.Lat, lon: e.Lon, visitors: map[uint64]bool{}}
			at[k] = p
		}
		p.visitors[e.Visitor] = true
	}
	out := make([]analytics.Place, 0, len(at))
	for k, p := range at {
		out = append(out, analytics.Place{Country: k.country, Region: k.region, City: k.city, Lat: p.lat, Lon: p.lon, Visitors: int64(len(p.visitors))})
	}
	slices.SortFunc(out, func(a, b analytics.Place) int {
		return cmp.Or(cmp.Compare(b.Visitors, a.Visitors), strings.Compare(a.City, b.City))
	})
	return out[:min(len(out), analytics.MaxPlaces)]
}

func (s *Store) servers(q analytics.ServersQuery) analytics.ServersResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	type key struct {
		server                int64
		country, region, city string
	}
	type tally struct {
		lat, lon float64
		visitors map[uint64]bool
		waits    []uint32
	}
	add := func(m map[key]*tally, k key, e analytics.Event) {
		t := m[k]
		if t == nil {
			t = &tally{lat: e.Lat, lon: e.Lon, visitors: map[uint64]bool{}}
			m[k] = t
		}
		t.visitors[e.Visitor] = true
		if e.FirstByte > 0 {
			t.waits = append(t.waits, e.FirstByte)
		}
	}
	routes, servers := map[key]*tally{}, map[key]*tally{}
	for _, e := range s.events {
		if e.Kind != analytics.KindPageview || e.Server == 0 || !matches(e, q.Query) {
			continue
		}
		add(servers, key{server: e.Server}, e)
		if e.City != "" && (e.Lat != 0 || e.Lon != 0) {
			add(routes, key{e.Server, e.Country, e.Region, e.City}, e)
		}
	}
	out := analytics.ServersResult{Routes: []analytics.Route{}, Servers: []analytics.ServerLoad{}}
	for k, t := range routes {
		out.Routes = append(out.Routes, analytics.Route{
			Place:  analytics.Place{Country: k.country, Region: k.region, City: k.city, Lat: t.lat, Lon: t.lon, Visitors: int64(len(t.visitors))},
			Server: k.server, FirstByte: median(t.waits),
		})
	}
	for k, t := range servers {
		out.Servers = append(out.Servers, analytics.ServerLoad{Server: k.server, Visitors: int64(len(t.visitors)), FirstByte: median(t.waits)})
	}
	slices.SortFunc(out.Routes, func(a, b analytics.Route) int {
		return cmp.Or(cmp.Compare(b.Visitors, a.Visitors), strings.Compare(a.City, b.City), cmp.Compare(a.Server, b.Server))
	})
	slices.SortFunc(out.Servers, func(a, b analytics.ServerLoad) int { return cmp.Compare(b.Visitors, a.Visitors) })
	out.Routes = out.Routes[:min(len(out.Routes), analytics.MaxRoutes)]
	return out
}

func (s *Store) compare(q analytics.CompareQuery) []analytics.WindowStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]analytics.WindowStats, 0, len(q.Windows))
	for _, sp := range q.Windows {
		in := analytics.Query{Site: q.Site, From: sp.From, To: sp.To}
		visitors, converted := map[uint64]bool{}, map[uint64]bool{}
		var loads int64
		for _, e := range s.events {
			if !matches(e, in) {
				continue
			}
			visitors[e.Visitor] = true
			if e.Kind == analytics.KindPageview && e.FirstByte > 0 {
				loads++
			}
			if slices.ContainsFunc(q.Goals, func(g analytics.GoalSpec) bool { return reaches(e, g) }) {
				converted[e.Visitor] = true
			}
		}
		st := analytics.WindowStats{Visitors: int64(len(visitors)), Converted: int64(len(converted)), LCP: -1, PageLoads: loads}
		n, bounce, _ := sessionsOf(s.events, in)
		st.Sessions, st.Bounced = n, int64(math.Round(bounce*float64(n)))
		var lcp []float64
		for _, e := range s.vitals {
			if matches(e, in) && e.Vitals.LCP >= 0 {
				lcp = append(lcp, e.Vitals.LCP)
			}
		}
		if len(lcp) > 0 {
			st.LCP, st.LCPSamples = p75(lcp), int64(len(lcp))
		}
		out = append(out, st)
	}
	return out
}

func median(vs []uint32) uint32 {
	if len(vs) == 0 {
		return 0
	}
	slices.Sort(vs)
	n := len(vs)
	if n%2 == 1 {
		return vs[n/2]
	}
	return (vs[n/2-1] + vs[n/2]) / 2
}

var documentation = map[string]analytics.Located{
	"203.0.113.":  {Country: "DE", City: "Frankfurt am Main", Lat: 50.11, Lon: 8.68},
	"198.51.100.": {Country: "FI", City: "Helsinki", Lat: 60.17, Lon: 24.94},
	"192.0.2.":    {Country: "US", City: "Ashburn", Lat: 39.04, Lon: -77.49},
}

func locate(q analytics.LocateQuery) []analytics.Located {
	out := []analytics.Located{}
	for _, ip := range q.IPs[:min(len(q.IPs), analytics.MaxLocate)] {
		for prefix, l := range documentation {
			if strings.HasPrefix(ip, prefix) {
				l.IP = ip
				out = append(out, l)
			}
		}
	}
	return out
}

func matches(e analytics.Event, q analytics.Query) bool {
	if e.Site != q.Site || e.Time < q.From || e.Time >= q.To {
		return false
	}
	for _, f := range q.Filters {
		v, known := value(e, f.Dimension)
		if !known {
			continue
		}
		var ok bool
		switch f.Op {
		case analytics.OpIs:
			ok = v == f.Value
		case analytics.OpIsNot:
			ok = v != f.Value
		case analytics.OpContains:
			ok = strings.Contains(strings.ToLower(v), strings.ToLower(f.Value))
		}
		if !ok {
			return false
		}
	}
	return true
}

func reaches(e analytics.Event, g analytics.GoalSpec) bool {
	switch g.Kind {
	case analytics.GoalPage:
		if e.Kind != analytics.KindPageview {
			return false
		}
		if pre, post, ok := strings.Cut(g.Match, "*"); ok {
			return strings.HasPrefix(e.Path, pre) && strings.HasSuffix(e.Path, post)
		}
		return e.Path == g.Match
	case analytics.GoalEvent:
		return e.Kind == analytics.KindEvent && e.Name == g.Match
	}
	return false
}

func applies(e analytics.Event, d analytics.Dimension) bool {
	switch d {
	case analytics.DimPage:
		return e.Kind == analytics.KindPageview
	case analytics.DimEvent:
		return e.Kind == analytics.KindEvent
	case analytics.DimOutbound:
		return e.Kind == analytics.KindOutbound
	}
	return true
}

func value(e analytics.Event, d analytics.Dimension) (v string, known bool) {
	switch d {
	case analytics.DimPage:
		return e.Path, true
	case analytics.DimEvent, analytics.DimOutbound:
		return e.Name, true
	case analytics.DimHostname:
		return e.Hostname, true
	case analytics.DimReferrer:
		return e.Referrer, true
	case analytics.DimChannel:
		return e.Channel, true
	case analytics.DimCountry:
		return e.Country, true
	case analytics.DimRegion:
		return e.Region, true
	case analytics.DimCity:
		return e.City, true
	case analytics.DimBrowser:
		return e.Browser, true
	case analytics.DimOS:
		return e.OS, true
	case analytics.DimDevice:
		return e.Device, true
	case analytics.DimLanguage:
		return e.Language, true
	case analytics.DimService:
		return id(e.Service), true
	case analytics.DimRelease:
		return id(e.Release), true
	}
	return "", false
}

func (s *Store) live(q analytics.LiveQuery) analytics.Live {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := analytics.Live{Visitors: []analytics.LiveVisitor{}, Recent: []analytics.Event{}}
	last := map[uint64]int64{}
	for i := len(s.events) - 1; i >= 0; i-- {
		e := s.events[i]
		if e.Site != q.Site || e.Time < q.Since {
			continue
		}
		last[e.Visitor] = max(last[e.Visitor], e.Time)
		if len(out.Recent) < 20 {
			out.Recent = append(out.Recent, e)
		}
	}
	for v, t := range last {
		out.Visitors = append(out.Visitors, analytics.LiveVisitor{Visitor: v, Last: t})
	}
	return out
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, v)
}

func id(n int64) string {
	if n == 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

func (s *Store) groupSeries(q analytics.ErrorsQuery, group string) []analytics.CountPoint {
	width := int64(86_400_000)
	if q.Bucket == analytics.BucketHour {
		width = 3_600_000
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := map[int64]int64{}
	for _, e := range s.errs {
		if matches(e, q.Query) && groupHex(e.Error.Group) == group {
			counts[e.Time-e.Time%width]++
		}
	}
	out := make([]analytics.CountPoint, 0, len(counts))
	for t, c := range counts {
		out = append(out, analytics.CountPoint{T: t, Count: c})
	}
	slices.SortFunc(out, func(a, b analytics.CountPoint) int { return int(a.T - b.T) })
	return out
}

func (s *Store) errorSeries(q analytics.ErrorsQuery) ([]analytics.CountPoint, int64) {
	width := int64(86_400_000)
	if q.Bucket == analytics.BucketHour {
		width = 3_600_000
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := map[int64]int64{}
	visitors := map[uint64]bool{}
	for _, e := range s.errs {
		if !matches(e, q.Query) {
			continue
		}
		counts[e.Time-e.Time%width]++
		visitors[e.Visitor] = true
	}
	out := make([]analytics.CountPoint, 0, len(counts))
	for t, c := range counts {
		out = append(out, analytics.CountPoint{T: t, Count: c})
	}
	slices.SortFunc(out, func(a, b analytics.CountPoint) int { return int(a.T - b.T) })
	return out, int64(len(visitors))
}

func (s *Store) botsOf(q analytics.BotsQuery) analytics.BotsResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := map[analytics.BotRow]int64{}
	days := map[int64]int64{}
	from := q.From - q.From%86_400_000
	for _, e := range s.bots {
		day := e.Time - e.Time%86_400_000
		if e.Site != q.Site || day < from || day >= q.To {
			continue
		}
		rows[analytics.BotRow{Bot: e.Name, Reason: e.Reason}]++
		days[day]++
	}
	var res analytics.BotsResult
	for r, n := range rows {
		r.Hits = n
		res.Rows = append(res.Rows, r)
	}
	slices.SortFunc(res.Rows, func(a, b analytics.BotRow) int {
		return cmp.Or(cmp.Compare(b.Hits, a.Hits), strings.Compare(a.Bot, b.Bot), cmp.Compare(a.Reason, b.Reason))
	})
	for d, n := range days {
		res.Days = append(res.Days, analytics.BotDay{Day: d, Hits: n})
	}
	slices.SortFunc(res.Days, func(a, b analytics.BotDay) int { return cmp.Compare(a.Day, b.Day) })
	return res
}

func (s *Store) visits(site int64) [][]analytics.Event {
	byVisitor := map[uint64][]analytics.Event{}
	for _, e := range s.events {
		if e.Site == site && e.Kind != analytics.KindVitals && e.Kind != analytics.KindBot {
			byVisitor[e.Visitor] = append(byVisitor[e.Visitor], e)
		}
	}
	var out [][]analytics.Event
	mine := map[uint64][]int{}
	for v, es := range byVisitor {
		slices.SortFunc(es, func(a, b analytics.Event) int { return cmp.Compare(a.Time, b.Time) })
		start := 0
		for i := range es {
			if i > 0 && es[i].Time-es[i-1].Time > sessionGap {
				mine[v] = append(mine[v], len(out))
				out = append(out, slices.Clone(es[start:i]))
				start = i
			}
		}
		mine[v] = append(mine[v], len(out))
		out = append(out, slices.Clone(es[start:]))
	}
	ends := make([]int64, len(out))
	for i, es := range out {
		ends[i] = es[len(es)-1].Time
	}
	for _, e := range s.errs {
		if e.Site != site {
			continue
		}
		at := -1
		for _, i := range mine[e.Visitor] {
			if out[i][0].Time <= e.Time && e.Time <= ends[i]+sessionGap && (at < 0 || out[i][0].Time > out[at][0].Time) {
				at = i
			}
		}
		if at >= 0 {
			out[at] = append(out[at], e)
		}
	}
	for _, es := range out {
		slices.SortStableFunc(es, func(a, b analytics.Event) int { return cmp.Compare(a.Time, b.Time) })
	}
	return out
}

func anyMatches(es []analytics.Event, q analytics.Query) bool {
	q.From, q.To = es[0].Time, es[len(es)-1].Time+1
	return slices.ContainsFunc(es, func(e analytics.Event) bool { return matches(e, q) })
}

func visitID(es []analytics.Event) string {
	return strconv.FormatUint(es[0].Visitor, 10) + "-" + strconv.FormatInt(es[0].Time, 10)
}

func (s *Store) sessionList(q analytics.SessionsQuery) analytics.SessionsResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := q.Limit
	if limit <= 0 || limit > analytics.MaxSessions {
		limit = analytics.MaxSessions
	}
	out := analytics.SessionsResult{Sessions: []analytics.Session{}}
	for _, es := range s.visits(q.Site) {

		first, last := es[0], es[0]
		for _, e := range es {
			if e.Kind != analytics.KindError {
				last = e
			}
		}
		if first.Time < q.From || first.Time >= q.To || !anyMatches(es, q.Query) {
			continue
		}
		if at, id, ok := analytics.ParseSessionCursor(q.Before); ok && cmp.Or(cmp.Compare(first.Time, at), strings.Compare(visitID(es), id)) >= 0 {
			continue
		}
		x := analytics.Session{ID: visitID(es), Visitor: strconv.FormatUint(first.Visitor, 10), Start: first.Time, End: last.Time,
			Channel: first.Channel, Referrer: first.Referrer, Country: first.Country, Region: first.Region, City: first.City,
			Browser: first.Browser, OS: first.OS, Device: first.Device}
		for _, e := range es {
			switch e.Kind {
			case analytics.KindPageview:
				if x.Pages == 0 {
					x.Entry = e.Path
				}
				x.Pages++
				x.Exit = e.Path
				x.SlowestByte = max(x.SlowestByte, e.FirstByte)
			case analytics.KindEvent:
				x.Events++
			case analytics.KindError:
				x.Errors++
			}
			if slices.ContainsFunc(q.Goals, func(g analytics.GoalSpec) bool { return reaches(e, g) }) {
				x.Goal = true
			}
		}
		keep := true
		for _, f := range q.Only {
			switch f {
			case analytics.FlagLong:
				keep = keep && x.End-x.Start > 30_000
			case analytics.FlagBounced:
				keep = keep && x.Pages <= 1
			case analytics.FlagGoal:
				keep = keep && x.Goal
			case analytics.FlagSlow:
				keep = keep && x.SlowestByte >= analytics.SlowFirstByte
			case analytics.FlagError:
				keep = keep && x.Errors > 0
			case analytics.FlagReplay:
				keep = false
			}
		}
		if keep {
			out.Sessions = append(out.Sessions, x)
		}
	}
	slices.SortFunc(out.Sessions, func(a, b analytics.Session) int {
		return cmp.Or(cmp.Compare(b.Start, a.Start), strings.Compare(b.ID, a.ID))
	})
	if len(out.Sessions) > limit {
		out.Sessions = out.Sessions[:limit]
		last := out.Sessions[limit-1]
		out.Next = analytics.SessionCursor(last.Start, last.ID)
	}
	return out
}

func (s *Store) sessionEvents(q analytics.SessionQuery) []analytics.SessionEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []analytics.SessionEvent{}
	for _, es := range s.visits(q.Site) {
		if visitID(es) != q.Session {
			continue
		}
		for _, e := range es {
			x := analytics.SessionEvent{At: e.Time, Kind: e.Kind, Name: e.Name, Path: e.Path, Props: e.Props,
				FirstByte: e.FirstByte, Server: e.Server, Release: e.Release}
			if e.Error != nil {
				x.Name, x.Props, x.FirstByte, x.Server = e.Error.Type, e.Name, 0, 0
			}
			out = append(out, x)
		}
	}
	return out
}

func (s *Store) journeys(q analytics.JourneysQuery) []analytics.Journey {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := map[string]*analytics.Journey{}
	for _, es := range s.visits(q.Site) {
		if es[0].Time < q.From || es[0].Time >= q.To || !anyMatches(es, q.Query) {
			continue
		}
		var pages []string
		for _, e := range es {
			if e.Kind == analytics.KindPageview && len(pages) < q.Steps {
				pages = append(pages, e.Path)
			}
		}
		if len(pages) == 0 {
			continue
		}
		key := strings.Join(pages, "\x00")
		if count[key] == nil {
			count[key] = &analytics.Journey{Pages: pages}
		}
		count[key].Sessions++
	}
	out := []analytics.Journey{}
	for _, j := range count {
		out = append(out, *j)
	}
	slices.SortFunc(out, func(a, b analytics.Journey) int {
		return cmp.Or(cmp.Compare(b.Sessions, a.Sessions), slices.Compare(a.Pages, b.Pages))
	})
	return out[:min(len(out), max(q.Limit, 1))]
}

func bucketMs(b analytics.Bucket) int64 {
	return map[analytics.Bucket]int64{analytics.BucketMinute: 60_000, analytics.BucketHour: 3_600_000, analytics.BucketDay: 86_400_000}[b]
}

type series struct {
	width  int64
	points map[string]map[int64]map[uint64]int64
}

func (sr *series) add(key string, t int64, visitor uint64) {
	if sr.width == 0 {
		return
	}
	if sr.points == nil {
		sr.points = map[string]map[int64]map[uint64]int64{}
	}
	if sr.points[key] == nil {
		sr.points[key] = map[int64]map[uint64]int64{}
	}
	b := t - t%sr.width
	if sr.points[key][b] == nil {
		sr.points[key][b] = map[uint64]int64{}
	}
	sr.points[key][b][visitor]++
}

func (sr *series) of(key string, byVisitor bool) []analytics.CountPoint {
	var out []analytics.CountPoint
	for b, vs := range sr.points[key] {
		n := int64(len(vs))
		if !byVisitor {
			n = 0
			for _, c := range vs {
				n += c
			}
		}
		out = append(out, analytics.CountPoint{T: b, Count: n})
	}
	slices.SortFunc(out, func(a, b analytics.CountPoint) int { return cmp.Compare(a.T, b.T) })
	return out
}

func (s *Store) pages(q analytics.PagesQuery) []analytics.PageStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	by := map[string]*analytics.PageStats{}
	visitors := map[string]map[uint64]bool{}
	sr := series{width: bucketMs(q.Bucket)}
	for _, es := range s.visits(q.Site) {
		var views []analytics.Event
		for _, e := range es {
			if e.Kind == analytics.KindPageview {
				views = append(views, e)
			}
		}
		for i, e := range views {
			if !matches(e, q.Query) {
				continue
			}
			x := by[e.Path]
			if x == nil {
				x = &analytics.PageStats{Path: e.Path}
				by[e.Path], visitors[e.Path] = x, map[uint64]bool{}
			}
			x.Views++
			visitors[e.Path][e.Visitor] = true
			sr.add(e.Path, e.Time, e.Visitor)
			last := i == len(views)-1
			if i == 0 {
				x.Entries++
				if last {
					x.Bounces++
				}
			}
			if last {
				x.Exits++
			} else {
				x.TimeOnPage += views[i+1].Time - e.Time
			}
		}
	}
	lcp := map[string][]float64{}
	for _, e := range s.vitals {
		if e.Vitals != nil && e.Vitals.LCP > 0 && by[e.Path] != nil && matches(e, q.Query) {
			lcp[e.Path] = append(lcp[e.Path], e.Vitals.LCP)
		}
	}
	out := []analytics.PageStats{}
	for path, x := range by {
		if ls := lcp[path]; len(ls) > 0 {
			slices.Sort(ls)
			x.LCP = ls[(len(ls)*3+3)/4-1]
		}
		x.Visitors = int64(len(visitors[path]))
		if n := x.Views - x.Exits; n > 0 {
			x.TimeOnPage /= n
		}
		x.Series = sr.of(path, true)
		out = append(out, *x)
	}
	slices.SortFunc(out, func(a, b analytics.PageStats) int {
		return cmp.Or(cmp.Compare(b.Visitors, a.Visitors), cmp.Compare(b.Views, a.Views), strings.Compare(a.Path, b.Path))
	})
	return out[:min(len(out), max(q.Limit, 1))]
}

func (s *Store) customEvents(q analytics.EventsQuery) []analytics.EventStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	by := map[string]*analytics.EventStats{}
	visitors := map[string]map[uint64]bool{}
	sr := series{width: bucketMs(q.Bucket)}
	for _, e := range s.events {
		if e.Kind != analytics.KindEvent || !matches(e, q.Query) || (len(q.Names) > 0 && !slices.Contains(q.Names, e.Name)) {
			continue
		}
		x := by[e.Name]
		if x == nil {
			x = &analytics.EventStats{Name: e.Name}
			by[e.Name], visitors[e.Name] = x, map[uint64]bool{}
		}
		x.Count++
		visitors[e.Name][e.Visitor] = true
		sr.add(e.Name, e.Time, e.Visitor)
	}
	out := []analytics.EventStats{}
	for name, x := range by {
		x.Visitors = int64(len(visitors[name]))
		x.Series = sr.of(name, false)
		out = append(out, *x)
	}
	slices.SortFunc(out, func(a, b analytics.EventStats) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), strings.Compare(a.Name, b.Name))
	})
	return out[:min(len(out), max(q.Limit, 1))]
}

func (s *Store) eventProps(q analytics.EventPropsQuery) []analytics.EventProp {
	s.mu.Lock()
	defer s.mu.Unlock()
	type kv struct{ k, v string }
	count := map[kv]int64{}
	visitors := map[kv]map[uint64]bool{}
	for _, e := range s.events {
		if e.Kind != analytics.KindEvent || e.Name != q.Event || e.Props == "" || !matches(e, q.Query) {
			continue
		}
		var props map[string]any
		if json.Unmarshal([]byte(e.Props), &props) != nil {
			continue
		}
		for k, v := range props {
			x := kv{k, fmt.Sprint(v)}
			count[x]++
			if visitors[x] == nil {
				visitors[x] = map[uint64]bool{}
			}
			visitors[x][e.Visitor] = true
		}
	}
	out := []analytics.EventProp{}
	for x, n := range count {
		out = append(out, analytics.EventProp{Key: x.k, Value: x.v, Count: n, Visitors: int64(len(visitors[x]))})
	}
	slices.SortFunc(out, func(a, b analytics.EventProp) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), strings.Compare(a.Key, b.Key), strings.Compare(a.Value, b.Value))
	})
	return out[:min(len(out), max(q.Limit, 1))]
}

func personOf(e analytics.Event, daily bool) uint64 {
	if daily {
		return e.Visitor
	}
	return e.Person
}

func (s *Store) users(q analytics.UsersQuery) []analytics.User {
	s.mu.Lock()
	defer s.mu.Unlock()
	by := map[uint64]*analytics.User{}
	visits := map[uint64]map[uint64]bool{}
	for _, e := range s.events {
		id := personOf(e, q.Daily)
		if id == 0 || !matches(e, q.Query) {
			continue
		}
		u := by[id]
		if u == nil {
			u = &analytics.User{ID: fmt.Sprintf("%016x", id), FirstSeen: e.Time, Channel: e.Channel}
			by[id], visits[id] = u, map[uint64]bool{}
		}
		if e.Time >= u.LastSeen {
			u.LastSeen, u.Country, u.City, u.Browser, u.OS, u.Device = e.Time, e.Country, e.City, e.Browser, e.OS, e.Device
		}
		if e.Kind == analytics.KindPageview {
			u.Pageviews++
		}
		visits[id][e.Visitor] = true
	}

	for _, e := range s.events {
		if u := by[personOf(e, q.Daily)]; u != nil && e.Site == q.Site && e.Time < q.To && e.Time < u.FirstSeen {
			u.FirstSeen, u.Channel = e.Time, e.Channel
		}
	}
	out := []analytics.User{}
	for id, u := range by {
		u.Sessions = int64(len(visits[id]))
		out = append(out, *u)
	}
	slices.SortFunc(out, func(a, b analytics.User) int {
		return cmp.Or(cmp.Compare(b.Sessions, a.Sessions), cmp.Compare(b.LastSeen, a.LastSeen), strings.Compare(a.ID, b.ID))
	})
	limit := q.Limit
	if limit <= 0 || limit > analytics.MaxUsers {
		limit = analytics.MaxUsers
	}
	return out[:min(len(out), limit)]
}

func (s *Store) userDays(q analytics.UserQuery) []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := strconv.ParseUint(q.ID, 16, 64)
	days := map[int64]bool{}
	for _, e := range s.events {
		if err == nil && e.Site == q.Site && e.Time >= q.From && e.Time < q.To && personOf(e, q.Daily) == id {
			days[e.Time-e.Time%86_400_000] = true
		}
	}
	return slices.Sorted(maps.Keys(days))
}

func (s *Store) retention(q analytics.RetentionQuery) []analytics.Cohort {
	s.mu.Lock()
	defer s.mu.Unlock()
	width := int64(86_400_000)
	if q.Bucket == analytics.BucketWeek {
		width *= 7
	}
	period := func(t int64) int64 { return analytics.PeriodStart(t, q.Bucket) }
	first := map[uint64]int64{}
	for _, e := range s.events {
		if e.Person == 0 || e.Site != q.Site || e.Time >= q.To {
			continue
		}
		if f, ok := first[e.Person]; !ok || e.Time < f {
			first[e.Person] = e.Time
		}
	}
	size := map[int64]int64{}
	for _, f := range first {
		if f >= q.From {
			size[period(f)]++
		}
	}
	active := map[int64]map[int64]map[uint64]bool{}
	for _, e := range s.events {
		f, ok := first[e.Person]
		if e.Person == 0 || !ok || f < q.From || !matches(e, q.Query) {
			continue
		}
		c, b := period(f), period(e.Time)
		if active[c] == nil {
			active[c] = map[int64]map[uint64]bool{}
		}
		if active[c][b] == nil {
			active[c][b] = map[uint64]bool{}
		}
		active[c][b][e.Person] = true
	}
	out := []analytics.Cohort{}
	for _, c := range slices.Sorted(maps.Keys(size)) {
		k := analytics.Cohort{Start: c, Size: size[c], Active: make([]int64, (period(q.To-1)-c)/width+1)}
		for b, people := range active[c] {
			k.Active[(b-c)/width] = int64(len(people))
		}
		out = append(out, k)
	}
	return out
}
