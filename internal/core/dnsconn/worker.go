package dnsconn

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/dnsprovider"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	present = "present"

	callTimeout    = 30 * time.Second
	retryMin       = 5 * time.Second
	retryMax       = 5 * time.Minute
	rateLimitPause = 5 * time.Minute

	batch      = 50
	maxBatches = 20
)

// Run works on the due records until ctx ends: when kicked, when the
// next one is due, and a minute after a pass that panicked.
func (s *Service) Run(ctx context.Context) {
	var timer *time.Timer
	for {
		var next time.Time
		passed := false
		s.d.Safely("a pass of the DNS worker", func() { next, passed = s.pass(ctx), true })
		if !passed {
			next = time.Now().Add(time.Minute)
		}
		if timer != nil {
			timer.Stop()
		}
		var wake <-chan time.Time
		if !next.IsZero() {
			timer = time.NewTimer(max(time.Until(next), 100*time.Millisecond))
			wake = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		case <-wake:
		}
	}
}

// Conn is a connection and its provider's client.
type Conn struct {
	Row      store.DnsConnection
	Provider dnsprovider.Provider
}

// Conn reads connection id and makes its provider's client.
func (s *Service) Conn(ctx context.Context, id int64) (*Conn, error) {
	return s.conn(ctx, map[int64]*Conn{}, id)
}

func (s *Service) conn(ctx context.Context, conns map[int64]*Conn, id int64) (*Conn, error) {
	if dc, ok := conns[id]; ok {
		return dc, nil
	}
	row, err := s.d.Store.GetDNSConnectionByID(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := s.Provider(row)
	if err != nil {
		return nil, err
	}
	dc := &Conn{Row: row, Provider: p}
	conns[id] = dc
	return dc, nil
}

func (s *Service) pass(ctx context.Context) time.Time {
	conns := map[int64]*Conn{}
	for range maxBatches {
		due, err := s.d.Store.ListDueDNSRecords(ctx, store.ListDueDNSRecordsParams{Now: new(now()), Max: batch})
		if err != nil {
			if ctx.Err() == nil {
				s.d.Log.Error("DNS worker", "err", err)
			}
			return now().Add(time.Minute)
		}
		for _, d := range due {
			if ctx.Err() != nil {
				return time.Time{}
			}
			if err := s.work(ctx, conns, d.DnsRecord, d.ServerID); err != nil && ctx.Err() == nil {
				s.d.Log.Error("DNS worker", "hostname", d.DnsRecord.Hostname, "err", err)
			}
		}
		if len(due) < batch {
			break
		}
	}
	at, err := s.d.Store.NextDNSRecordRetry(ctx)
	if err != nil || len(at) == 0 || at[0] == nil {
		return time.Time{}
	}
	return *at[0]
}

// parseAdded parses dns_records.added: "TYPE value" per line.
func parseAdded(s string) map[string][]string {
	out := map[string][]string{}
	for line := range strings.Lines(s) {
		typ, v, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok {
			out[typ] = append(out[typ], v)
		}
	}
	return out
}

func formatAdded(m map[string][]string) string {
	var b strings.Builder
	for _, typ := range []string{"A", "AAAA"} {
		for _, v := range m[typ] {
			b.WriteString(typ + " " + v + "\n")
		}
	}
	return b.String()
}

func (s *Service) work(ctx context.Context, conns map[int64]*Conn, r store.DnsRecord, serverID int64) error {
	dc, err := s.conn(ctx, conns, r.ConnectionID)
	if err != nil {
		return err
	}
	if dc.Row.Status != string(apitypes.CloudflareOK) {
		return nil
	}
	s.mu.Lock()
	pause := s.pause[dc.Row.ID]
	s.mu.Unlock()
	if now().Before(pause) {
		_, err := s.d.Store.UpdateDNSRecord(ctx, store.UpdateDNSRecordParams{
			Added: r.Added, Status: "pending", Reason: r.Reason, Attempts: r.Attempts, RetryAt: &pause, UpdatedAt: now(), ID: r.ID, Gen: r.Gen,
		})
		return err
	}
	isPresent := r.Want == present && r.DomainID != nil && serverID != 0
	want := map[string][]string{}
	if isPresent {
		srv, err := s.d.Store.GetServer(ctx, serverID)
		if err != nil {
			return err
		}
		ips := s.d.Host.PublicIPs(srv)
		if len(ips) == 0 {
			return s.saveOutcome(ctx, r, r.Added, Outcome{Status: "error", Reason: fmt.Sprintf(
				"server %s has no public address to point %s at (it takes traffic through a tunnel); move the environment to a server with one, or remove the domain", srv.Name, r.Hostname)})
		}
		for _, ip := range ips {
			want[AddrType(ip)] = append(want[AddrType(ip)], ip)
		}
	}
	added := parseAdded(r.Added)
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	stepErr := syncValues(cctx, dc, r, want, added)
	// What the provider holds now is saved even when the daemon is
	// stopping or the row changed meanwhile (the outcome is then dropped):
	// a value Dock added and forgot would never be taken away.
	sctx := context.WithoutCancel(ctx)
	if held := formatAdded(added); held != r.Added {
		if err := s.d.Store.SetDNSRecordAdded(sctx, store.SetDNSRecordAddedParams{Added: held, ID: r.ID, Hostname: r.Hostname, ConnectionID: r.ConnectionID, Loaded: r.Added}); err != nil {
			return err
		}
	}
	if stepErr == nil {
		s.d.Host.ConnectionWorks(sctx, alertKey(dc.Row.ID))
		if !isPresent {
			return s.d.Store.DeleteDNSRecord(sctx, store.DeleteDNSRecordParams{ID: r.ID, Gen: r.Gen})
		}
		err := s.saveOutcome(sctx, r, formatAdded(added), Outcome{Status: "ok"})
		if err == nil && r.Status != "ok" {
			s.d.Host.RouteReady(r.Hostname)
		}
		return err
	}
	out, err := s.Failed(ctx, dc, r.Attempts, stepErr)
	if out.Status != "" {
		if serr := s.saveOutcome(ctx, r, formatAdded(added), out); serr != nil {
			return serr
		}
	}
	return err
}

// syncValues adds the values of want the provider lacks and removes
// those Dock added (added, updated as it goes) that want no longer has.
// A value counts as added before the call, so one the provider made
// before failing is still Dock's to remove.
func syncValues(ctx context.Context, dc *Conn, r store.DnsRecord, want, added map[string][]string) error {
	z := dnsprovider.Zone{ID: r.ZoneID, Name: r.ZoneName}
	have := map[string][]string{}
	if len(want) > 0 {
		recs, err := dc.Provider.Records(ctx, z, r.Hostname)
		if err != nil {
			return err
		}
		for _, rec := range recs {
			have[rec.Type] = rec.Values
		}
	}
	for _, typ := range []string{"A", "AAAA"} {
		var add, drop []string
		for _, v := range want[typ] {
			if !slices.ContainsFunc(have[typ], func(h string) bool { return dnsprovider.Same(typ, v, h) }) {
				add = append(add, v)
			}
		}
		for _, v := range added[typ] {
			if !slices.ContainsFunc(want[typ], func(w string) bool { return dnsprovider.Same(typ, v, w) }) {
				drop = append(drop, v)
			}
		}
		if len(add) > 0 {
			for _, v := range add {
				if !slices.Contains(added[typ], v) {
					added[typ] = append(added[typ], v)
				}
			}
			if err := dc.Provider.Add(ctx, z, r.Hostname, typ, add); err != nil {
				return err
			}
		}
		if len(drop) > 0 {
			if err := dc.Provider.Remove(ctx, z, r.Hostname, typ, drop); err != nil {
				return err
			}
			added[typ] = slices.DeleteFunc(added[typ], func(v string) bool { return slices.Contains(drop, v) })
		}
	}
	return nil
}

func (s *Service) saveOutcome(ctx context.Context, r store.DnsRecord, added string, out Outcome) error {
	n, err := s.d.Store.UpdateDNSRecord(ctx, store.UpdateDNSRecordParams{
		Added: added, Status: out.Status, Reason: out.Reason, Attempts: out.Attempts, RetryAt: out.RetryAt, UpdatedAt: now(), ID: r.ID, Gen: r.Gen,
	})
	if err == nil && n > 0 && r.DomainID != nil {
		s.d.Host.RecordChanged(ctx, r.Hostname)
	}
	return err
}

// Outcome is what a call to a provider that failed means for the record
// or certificate it was for: its status, why, and when to try again.
type Outcome struct {
	Status, Reason string
	RetryAt        *time.Time
	Attempts       int64
}

// Failed is the outcome of a call through dc that failed with err,
// after attempts tries. A rate limit pauses the connection; refused
// credentials mark it invalid and raise its alert. The error is ctx's
// when it ended, or one saving the connection's status.
func (s *Service) Failed(ctx context.Context, dc *Conn, attempts int64, err error) (Outcome, error) {
	e, ok := dnsprovider.AsError(err)
	if !ok && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		e, ok = &dnsprovider.Error{Kind: dnsprovider.Kind(dc.Row.Provider), Op: "call the provider", Message: "no answer in time"}, true
	}
	switch {
	case ctx.Err() != nil:
		return Outcome{}, ctx.Err()
	case !ok:
		return Outcome{Status: "error", Reason: err.Error()}, nil
	case e.RateLimited():
		wait := e.RetryAfter
		if wait <= 0 {
			wait = rateLimitPause
		}
		until := now().Add(wait)
		s.mu.Lock()
		s.pause[dc.Row.ID] = until
		s.mu.Unlock()
		at := until.UTC()
		return Outcome{Status: "pending", Reason: fmt.Sprintf("%s is rate limiting Dock; trying again at %s", e.Kind.Title(), at.Format("15:04 MST")), RetryAt: &at, Attempts: attempts}, nil
	case e.Temporary():
		at := now().Add(min(retryMin<<min(attempts, 10), retryMax))
		return Outcome{Status: "pending", Reason: e.Error() + "; retrying", RetryAt: &at, Attempts: attempts + 1}, nil
	case e.Denied():
		vctx, cancel := context.WithTimeout(ctx, callTimeout)
		_, verr := dc.Provider.Zones(vctx)
		cancel()
		ve, vok := dnsprovider.AsError(verr)
		if verr != nil && (!vok || ve.Temporary()) {
			return s.Failed(ctx, dc, attempts, verr)
		}
		if vok && ve.Denied() {
			set := SetCommand(dc.Row)
			reason := fmt.Sprintf("%s refused the credentials (%s); give the connection new ones with `%s`", e.Kind.Title(), ve.Message, set)
			if err := s.d.Store.SetDNSConnectionStatus(ctx, store.SetDNSConnectionStatusParams{
				Status: string(apitypes.CloudflareInvalid), StatusReason: reason, ID: dc.Row.ID,
			}); err != nil {
				return Outcome{}, err
			}
			dc.Row.Status = string(apitypes.CloudflareInvalid)
			s.d.Log.Warn("a DNS provider refused a connection's credentials", "connection", dc.Row.Name)
			s.failing(ctx, dc.Row, reason+". Its records wait until then.", set)
			return Outcome{Status: "pending", Reason: "waiting for working credentials for DNS connection " + dc.Row.Name, Attempts: attempts}, nil
		}
		retry := "dock dns retry"
		if dc.Row.OrgID != nil {
			retry = "dock dns refresh " + dc.Row.Name
		}
		reason := fmt.Sprintf("%s refused (%s); the credentials of connection %s need to change DNS records, then `%s`", e.Kind.Title(), e.Message, dc.Row.Name, retry)
		s.failing(ctx, dc.Row, reason+".", retry)
		return Outcome{Status: "error", Reason: reason}, nil
	}
	return Outcome{Status: "error", Reason: e.Error()}, nil
}
