package errorissues

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/errparse"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	maxPendingPerService = 50
	maxPending           = 2000

	trafficErrorMin   = 5
	trafficErrorShare = 0.05

	trafficFingerprint = "traffic:5xx"
	frontendPrefix     = "fe:"
)

// Error is errors of one fingerprint a source found in a service, for
// Add.
type Error struct {
	Source                 apitypes.ErrorSource
	Title, Culprit, Sample string
	Count                  int64
	First, Last            time.Time
	// Release is the number of the release the errors came from, and
	// ReleaseID its row when only that is known; with neither, they count
	// for the release that is live.
	Release, ReleaseID int64
	// Server, when set, is where the errors were seen: they are dropped
	// unless the service runs there.
	Server int64
	// Expected, when set, hides the issue from the start: it opens when it
	// spikes, as one a person ignored until then.
	Expected bool
}

// FrontendIgnored says whether the issue of Dock Analytics' browser
// error group in a service is ignored at t.
func (s *Service) FrontendIgnored(ctx context.Context, serviceID int64, group string, t time.Time) bool {
	i, err := s.d.Store.GetErrorIssueByFingerprint(ctx, store.GetErrorIssueByFingerprintParams{ServiceID: serviceID, Fingerprint: frontendPrefix + group})
	return err == nil && i.IgnoredAt != nil && !ignoreEnds(i.IgnoredUntil, i.IgnoredUntilCount, i.Count, t)
}

type sink struct {
	mu      sync.Mutex
	pending map[key]*Error

	perService map[int64]int

	dropped int
}

type key struct {
	service     int64
	fingerprint string
}

func (s *sink) add(service int64, fingerprint string, e Error) {
	k := key{service, fingerprint}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.pending[k]; p != nil {
		p.Count += e.Count
		if e.First.Before(p.First) {
			p.First = e.First
		}
		if !e.Last.Before(p.Last) {
			p.Last, p.Title, p.Culprit, p.Sample = e.Last, e.Title, e.Culprit, e.Sample
			p.Release, p.ReleaseID, p.Server = e.Release, e.ReleaseID, e.Server
		}
		return
	}
	if s.perService[service] >= maxPendingPerService || len(s.pending) >= maxPending {
		s.dropped++
		return
	}
	if s.pending == nil {
		s.pending, s.perService = map[key]*Error{}, map[int64]int{}
	}
	s.pending[k] = &e
	s.perService[service]++
}

func (s *sink) take() (map[key]*Error, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out, dropped := s.pending, s.dropped
	s.pending, s.perService, s.dropped = nil, nil, 0
	return out, dropped
}

// Add queues errors of a service for the next Tick, without blocking.
func (s *Service) Add(service int64, fingerprint string, e Error) {
	s.sink.add(service, fingerprint, e)
}

// Traffic adds a service's minute of traffic as an error when enough of
// its requests were answered with a 5xx status.
func (s *Service) Traffic(service int64, failed, requests uint64, minute time.Time) {
	if failed < trafficErrorMin || float64(failed) < trafficErrorShare*float64(requests) {
		return
	}
	minute = minute.UTC()
	sample := fmt.Sprintf("%d of %d requests answered with a 5xx status in the minute from %s UTC.",
		failed, requests, minute.Format("2006-01-02 15:04"))
	s.sink.add(service, trafficFingerprint, Error{
		Source: apitypes.ErrorFromTraffic, Title: "5xx answers", Sample: sample,
		Count: int64(min(failed, math.MaxInt64)), First: minute, Last: minute,
	})
}

type spooledBrowserError struct {
	Time    int64                `json:"t"`
	Service int64                `json:"sv"`
	Release int64                `json:"rl"`
	Kind    analytics.Kind       `json:"k"`
	Message string               `json:"n"`
	Path    string               `json:"p"`
	Error   *analytics.ErrorInfo `json:"er"`
}

var errorKind = []byte(`"k":4`)

// Frontend adds the browser errors in a batch of Dock Analytics events
// that server serverID forwarded.
func (s *Service) Frontend(serverID int64, lines []byte) {
	if !bytes.Contains(lines, errorKind) {
		return
	}
	for line := range bytes.SplitSeq(lines, []byte{'\n'}) {
		if !bytes.Contains(line, errorKind) {
			continue
		}
		var e spooledBrowserError
		if json.Unmarshal(line, &e) != nil || e.Kind != analytics.KindError || e.Error == nil || e.Service == 0 {
			continue
		}
		title := e.Message
		if e.Error.Type != "" {
			title = e.Error.Type + ": " + e.Message
		}
		sample := e.Error.Stack
		if e.Path != "" {
			sample = "Page: " + e.Path + "\n\n" + sample
		}
		at := time.UnixMilli(e.Time).UTC()
		s.sink.add(e.Service, frontendPrefix+fmt.Sprintf("%016x", e.Error.Group), Error{
			Source: apitypes.ErrorFromFrontend, Title: CutText(title, 200), Culprit: e.Error.Frame,
			Sample: cutBytes(sample, errparse.MaxSample), Count: 1, First: at, Last: at,
			ReleaseID: e.Release, Server: serverID,
		})
	}
}

func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// CutText is s on one line, its runs of spaces made one, cut to n runes
// with an ellipsis.
func CutText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
