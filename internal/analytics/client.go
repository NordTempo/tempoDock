package analytics

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

var (
	// ErrOffline means the store didn't answer: its container isn't
	// running, or the analytics server is offline.
	ErrOffline = errors.New("the analytics store is offline")
	// ErrBusy means the store is up but its queries were all taken for
	// longer than a query may wait; asking again later works.
	ErrBusy = errors.New("the analytics store is busy; try again in a moment")
)

// Client is Store over the dock-analytics container's HTTP API.
type Client struct {
	// BaseURL is the container's address, e.g. http://127.0.0.1:7076.
	BaseURL string
	// Token is the install's analytics token, sent on every call.
	Token string
	// HTTP makes the requests; nil is http.DefaultClient. A store on
	// another server gets one that dials over the node link.
	HTTP *http.Client
	// Limits go with every write (StoreLimits); the zero value leaves
	// the store on its defaults.
	Limits StoreLimits
}

var _ Store = (*Client)(nil)

// Write implements Store: the events go as JSON lines.
func (c *Client) Write(ctx context.Context, source string, position uint64, events []Event) (int, error) {
	var body bytes.Buffer
	for i := range events {
		if err := json.MarshalWrite(&body, &events[i]); err != nil {
			return 0, err
		}
		body.WriteByte('\n')
	}
	q := url.Values{"source": {source}, "position": {strconv.FormatUint(position, 10)}}
	c.Limits.query(q)
	var res WriteResult
	err := c.do(ctx, http.MethodPost, WritePath+"?"+q.Encode(), &body, &res)
	return res.Written, err
}

// WriteLines is Write for events that are already JSON lines, as a
// spool holds them: they go to the store as they are. The store skips
// lines it can't read.
func (c *Client) WriteLines(ctx context.Context, source string, position uint64, lines []byte) (WriteResult, error) {
	q := url.Values{"source": {source}, "position": {strconv.FormatUint(position, 10)}}
	c.Limits.query(q)
	var res WriteResult
	err := c.do(ctx, http.MethodPost, WritePath+"?"+q.Encode(), bytes.NewReader(lines), &res)
	return res, err
}

// Cursor implements Store.
func (c *Client) Cursor(ctx context.Context, source string) (uint64, error) {
	var res CursorResult
	err := c.do(ctx, http.MethodGet, CursorPath+"?"+url.Values{"source": {source}}.Encode(), nil, &res)
	return res.Position, err
}

// Overview implements Store.
func (c *Client) Overview(ctx context.Context, q Query) (Overview, error) {
	var res Overview
	return res, c.post(ctx, OverviewPath, q, &res)
}

// Series implements Store.
func (c *Client) Series(ctx context.Context, q SeriesQuery) ([]Point, error) {
	var res []Point
	return res, c.post(ctx, SeriesPath, q, &res)
}

// Breakdown implements Store.
func (c *Client) Breakdown(ctx context.Context, q BreakdownQuery) ([]Row, error) {
	var res []Row
	return res, c.post(ctx, BreakdownPath, q, &res)
}

// Dashboard implements Store with one request (DashboardPath). A store
// older than this client, which a Dock update leaves running until it
// restarts the store on the new release's binary, answers that path 404
// (405 behind some proxies); the dashboard then comes from the separate
// requests (dashboardParts).
func (c *Client) Dashboard(ctx context.Context, q DashboardQuery) (Dashboard, error) {
	var res Dashboard
	err := c.post(ctx, DashboardPath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return c.dashboardParts(ctx, q)
	}
	// A store older than Compare compared with the range before: the
	// comparison asked for is read on its own.
	if err == nil && res.Compare != q.Compare {
		res.Previous, res.Compare = Overview{}, q.Compare
		if prev, ok := q.Previous(); ok {
			res.Previous, err = c.Overview(ctx, prev)
		}
	}
	return res, err
}

// partsParallel is how many of dashboardParts' requests are in flight
// at once: the store runs them one at a time, so more only saves round
// trips to a store on another server.
const partsParallel = 4

// dashboardParts is Dashboard for a store without DashboardPath: an
// overview for the range and the one before it, the series and each
// breakdown, a request each, partsParallel at a time. The first error
// cancels the rest and is the answer.
func (c *Client) dashboardParts(ctx context.Context, q DashboardQuery) (Dashboard, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	d := Dashboard{Compare: q.Compare}
	rows := make([][]Row, len(q.Dimensions))
	jobs := []func() error{
		func() (err error) { d.Overview, err = c.Overview(ctx, q.Query); return err },
		func() (err error) {
			if prev, ok := q.Previous(); ok {
				d.Previous, err = c.Overview(ctx, prev)
			}
			return err
		},
		func() (err error) {
			d.Series, err = c.Series(ctx, SeriesQuery{Query: q.Query, Bucket: q.Bucket})
			return err
		},
	}
	for i, dim := range q.Dimensions {
		jobs = append(jobs, func() (err error) {
			rows[i], err = c.Breakdown(ctx, BreakdownQuery{Query: q.Query, Dimension: dim, Limit: q.Limit})
			return err
		})
	}
	slots := make(chan struct{}, partsParallel)
	var wg sync.WaitGroup
	for _, job := range jobs {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := job(); err != nil {
				cancel(err)
			}
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return Dashboard{}, err
	}
	d.Breakdowns = make(map[Dimension][]Row, len(q.Dimensions))
	for i, dim := range q.Dimensions {
		d.Breakdowns[dim] = rows[i]
	}
	return d, nil
}

// Live implements Store.
func (c *Client) Live(ctx context.Context, q LiveQuery) (Live, error) {
	var res Live
	return res, c.post(ctx, LivePath, q, &res)
}

// Errors implements Store.
func (c *Client) Errors(ctx context.Context, q ErrorsQuery) (ErrorsResult, error) {
	var res ErrorsResult
	return res, c.post(ctx, ErrorsPath, q, &res)
}

// Error implements Store.
func (c *Client) Error(ctx context.Context, q ErrorQuery) (ErrorDetail, error) {
	var res ErrorDetail
	return res, c.post(ctx, ErrorPath, q, &res)
}

// Vitals implements Store.
func (c *Client) Vitals(ctx context.Context, q VitalsQuery) (VitalsResult, error) {
	var res VitalsResult
	return res, c.post(ctx, VitalsPath, q, &res)
}

// Traffic implements Store.
func (c *Client) Traffic(ctx context.Context, q TrafficQuery) ([]TrafficRow, error) {
	var res []TrafficRow
	return res, c.post(ctx, TrafficPath, q, &res)
}

// WriteReplayLines writes replay chunks that are already JSON lines, as
// the replay spool holds them, from source up to position.
func (c *Client) WriteReplayLines(ctx context.Context, source string, position uint64, lines []byte) (WriteResult, error) {
	q := url.Values{"source": {source}, "position": {strconv.FormatUint(position, 10)}}
	c.Limits.query(q)
	var res WriteResult
	err := c.do(ctx, http.MethodPost, ReplayWritePath+"?"+q.Encode(), bytes.NewReader(lines), &res)
	return res, err
}

// Replays implements Store.
func (c *Client) Replays(ctx context.Context, q ReplaysQuery) ([]Replay, error) {
	var res []Replay
	return res, c.post(ctx, ReplaysPath, q, &res)
}

// Replay implements Store.
func (c *Client) Replay(ctx context.Context, q ReplayQuery) (ReplayDetail, error) {
	var res ReplayDetail
	return res, c.post(ctx, ReplayPath, q, &res)
}

// ReplayData opens segments' rrweb events (ReplayDataPath) for the
// caller to stream and close. With gzipped the store may send them
// gzip-compressed, as they are passed on; zipped says whether it did.
func (c *Client) ReplayData(ctx context.Context, site int64, segments []string, gzipped bool) (body io.ReadCloser, zipped bool, err error) {
	q := url.Values{"site": {strconv.FormatInt(site, 10)}, "segment": segments}
	var h http.Header
	if gzipped {
		// Set by hand, the transport leaves the answer compressed.
		h = http.Header{"Accept-Encoding": {"gzip"}}
	}
	resp, err := c.sendWith(ctx, http.MethodGet, ReplayDataPath+"?"+q.Encode(), nil, -1, h)
	if err != nil {
		return nil, false, err
	}
	return resp.Body, resp.Header.Get("Content-Encoding") == "gzip", nil
}

// PruneReplays implements Store.
func (c *Client) PruneReplays(ctx context.Context, q ReplayPrune) (PruneResult, error) {
	var res PruneResult
	return res, c.post(ctx, ReplayPrunePath, q, &res)
}

// Goals implements Store.
func (c *Client) Goals(ctx context.Context, q GoalsQuery) ([]GoalResult, error) {
	var res []GoalResult
	return res, c.post(ctx, GoalsPath, q, &res)
}

// Bots implements Store. A store older than this client (see Dashboard)
// counted no bots: it answers an empty result.
func (c *Client) Bots(ctx context.Context, q BotsQuery) (BotsResult, error) {
	var res BotsResult
	err := c.post(ctx, BotsPath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return BotsResult{}, nil
	}
	return res, err
}

// Places implements Store. A store older than this client kept no
// coordinates: it answers no places.
func (c *Client) Places(ctx context.Context, q PlacesQuery) ([]Place, error) {
	var res []Place
	err := c.post(ctx, PlacesPath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return nil, nil
	}
	return res, err
}

// Servers implements Store. A store older than this client knew no
// servers: it answers an empty result.
func (c *Client) Servers(ctx context.Context, q ServersQuery) (ServersResult, error) {
	var res ServersResult
	err := c.post(ctx, ServersPath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return ServersResult{}, nil
	}
	return res, err
}

// Locate implements Store. A store older than this client places
// nothing.
func (c *Client) Locate(ctx context.Context, q LocateQuery) ([]Located, error) {
	var res []Located
	err := c.post(ctx, LocatePath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return nil, nil
	}
	return res, err
}

// Compare implements Store. A store older than this client compares
// nothing: it answers no spans.
func (c *Client) Compare(ctx context.Context, q CompareQuery) ([]WindowStats, error) {
	var res []WindowStats
	err := c.post(ctx, ComparePath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return nil, nil
	}
	return res, err
}

// Funnel implements Store.
func (c *Client) Funnel(ctx context.Context, q FunnelQuery) ([]FunnelStep, error) {
	var res []FunnelStep
	return res, c.post(ctx, FunnelPath, q, &res)
}

// Prune implements Store.
func (c *Client) Prune(ctx context.Context, q PruneQuery) (PruneResult, error) {
	var res PruneResult
	return res, c.post(ctx, PrunePath, q, &res)
}

// UpdateGeoIP implements Store.
func (c *Client) UpdateGeoIP(ctx context.Context) (GeoIP, error) {
	var res GeoIP
	return res, c.do(ctx, http.MethodPost, GeoIPPath, nil, &res)
}

// Health implements Store.
func (c *Client) Health(ctx context.Context) (Health, error) {
	var res Health
	return res, c.do(ctx, http.MethodGet, HealthPath, nil, &res)
}

// Snapshot is a store's database file as SnapshotPath sends it.
type Snapshot struct {
	io.ReadCloser
	// Size is its length; Events the events it holds.
	Size, Events int64
}

// Snapshot opens the store's database file (SnapshotPath); the caller
// reads and closes it. Writes wait until it is closed.
func (c *Client) Snapshot(ctx context.Context) (Snapshot, error) {
	resp, err := c.send(ctx, http.MethodGet, SnapshotPath, nil, -1)
	if err != nil {
		return Snapshot{}, err
	}
	events, err := strconv.ParseInt(resp.Header.Get(SnapshotEventsHeader), 10, 64)
	if resp.ContentLength < 0 || err != nil {
		_ = resp.Body.Close()
		return Snapshot{}, errors.New("the analytics store's snapshot has no length or event count")
	}
	return Snapshot{ReadCloser: resp.Body, Size: resp.ContentLength, Events: events}, nil
}

// Restore sends size bytes of another store's snapshot to this one
// (RestorePath), which must be empty, and answers what it wrote.
func (c *Client) Restore(ctx context.Context, r io.Reader, size int64) (Restored, error) {
	resp, err := c.send(ctx, http.MethodPut, RestorePath, r, size)
	if err != nil {
		return Restored{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var res Restored
	return res, json.UnmarshalRead(io.LimitReader(resp.Body, maxAnswer), &res)
}

// post sends in as JSON and decodes the answer into out.
func (c *Client) post(ctx context.Context, path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, path, bytes.NewReader(b), out)
}

// maxAnswer caps an answer from the store.
const maxAnswer = 8 << 20

// do makes one call. A store that can't be reached is ErrOffline
// (wrapped), a busy one ErrBusy; one that answers with an error returns
// its message as a StoreError.
func (c *Client) do(ctx context.Context, method, path string, body io.Reader, out any) error {
	resp, err := c.send(ctx, method, path, body, -1)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return json.UnmarshalRead(io.LimitReader(resp.Body, maxAnswer), out)
}

// send makes one call and returns the answer when it is 200, for the
// caller to read and close; size is the body's length, or -1 for do's
// small bodies. A store that can't be reached is ErrOffline (wrapped), a
// busy one ErrBusy; one that answers with an error returns its message as
// a StoreError.
func (c *Client) send(ctx context.Context, method, path string, body io.Reader, size int64) (*http.Response, error) {
	return c.sendWith(ctx, method, path, body, size, nil)
}

// sendWith is send with extra request headers.
func (c *Client) sendWith(ctx context.Context, method, path string, body io.Reader, size int64, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.BaseURL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if size >= 0 {
		req.ContentLength = size
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %w", ErrOffline, err)
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	switch resp.StatusCode {
	case http.StatusServiceUnavailable:
		return nil, fmt.Errorf("%w: %s", ErrOffline, strings.TrimSpace(string(msg)))
	case http.StatusTooManyRequests:
		return nil, ErrBusy
	}
	return nil, &StoreError{Status: resp.StatusCode, Message: strings.TrimSpace(string(msg))}
}

// StoreError is an error the store answered with: a bad query (400) or
// its own failure (500).
type StoreError struct {
	Status  int
	Message string
}

// Error implements error.
func (e *StoreError) Error() string { return "analytics store: " + e.Message }

// Sessions implements Store. A store older than this client has no
// sessions to list.
func (c *Client) Sessions(ctx context.Context, q SessionsQuery) (SessionsResult, error) {
	var res SessionsResult
	err := c.post(ctx, SessionsPath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return SessionsResult{}, nil
	}
	return res, err
}

// Session implements Store.
func (c *Client) Session(ctx context.Context, q SessionQuery) ([]SessionEvent, error) {
	var res []SessionEvent
	err := c.post(ctx, SessionPath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return nil, nil
	}
	return res, err
}

// Journeys implements Store.
func (c *Client) Journeys(ctx context.Context, q JourneysQuery) ([]Journey, error) {
	var res []Journey
	err := c.post(ctx, JourneysPath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return nil, nil
	}
	return res, err
}

// Pages implements Store. A store older than this client answers no
// pages (see Dashboard).
func (c *Client) Pages(ctx context.Context, q PagesQuery) ([]PageStats, error) {
	var res []PageStats
	err := c.post(ctx, PagesPath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return nil, nil
	}
	return res, err
}

// Events implements Store. A store older than this client answers no
// events.
func (c *Client) Events(ctx context.Context, q EventsQuery) ([]EventStats, error) {
	var res []EventStats
	err := c.post(ctx, EventsPath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return nil, nil
	}
	return res, err
}

// EventProps implements Store. A store older than this client answers
// no properties.
func (c *Client) EventProps(ctx context.Context, q EventPropsQuery) ([]EventProp, error) {
	var res []EventProp
	err := c.post(ctx, EventPropsPath, q, &res)
	if se, ok := errors.AsType[*StoreError](err); ok && (se.Status == http.StatusNotFound || se.Status == http.StatusMethodNotAllowed) {
		return nil, nil
	}
	return res, err
}
