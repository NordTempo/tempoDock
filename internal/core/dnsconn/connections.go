package dnsconn

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/dnsprovider"
	"github.com/NordTempo/tempoDock/internal/store"
)

const checkTimeout = 60 * time.Second

// checkParallel is how many zones Check reads at once: Route 53 allows
// an account five requests a second, and Porkbun answers each read with
// the whole zone.
func checkParallel(kind dnsprovider.Kind) int {
	switch kind {
	case dnsprovider.Route53, dnsprovider.Porkbun:
		return 1
	default:
		return 8
	}
}

// Check signs in to a provider with creds, lists the zones and reads one
// name in each, a few at a time; it returns the zones it may read.
func (s *Service) Check(ctx context.Context, kind dnsprovider.Kind, creds dnsprovider.Credentials) ([]dnsprovider.Zone, error) {
	p, err := s.d.NewProvider(kind, creds)
	if err != nil {
		return nil, datapanel.Errorf(apitypes.CodeValidation, "%v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	zones, err := p.Zones(ctx)
	if err != nil {
		return nil, CheckErr(err, "list zones")
	}
	readable := make([]bool, len(zones))
	errs := make([]error, len(zones))
	sem := make(chan struct{}, checkParallel(kind))
	var wg sync.WaitGroup
	for i, z := range zones {
		errs[i] = fmt.Errorf("checking the zone %s failed on a bug in Dock", z.Name)
		wg.Add(1)
		s.d.Go("checking a DNS zone", func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			_, err := p.Records(ctx, z, "_dock."+z.Name)
			if e, ok := dnsprovider.AsError(err); ok && (e.Denied() || e.Status == 404) {
				errs[i] = nil
				return
			}
			readable[i], errs[i] = err == nil, err
		})
	}
	wg.Wait()
	var usable []dnsprovider.Zone
	for i, z := range zones {
		if errs[i] != nil {
			return nil, CheckErr(errs[i], "read the records of "+z.Name)
		}
		if readable[i] {
			usable = append(usable, z)
		}
	}
	return usable, nil
}

// CheckErr is the error a person sees when Dock couldn't do what with a
// provider.
func CheckErr(err error, what string) error {
	e, ok := dnsprovider.AsError(err)
	switch {
	case !ok:
		return err
	case e.Temporary():
		return datapanel.Errorf(apitypes.CodeConflict, "could not %s: %v; try again", what, e)
	case e.Denied():
		return datapanel.Errorf(apitypes.CodeValidation, "%s refused the credentials when Dock tried to %s (%s); check that they were copied whole and may read and change DNS", e.Kind.Title(), what, e.Message)
	}
	return datapanel.Errorf(apitypes.CodeValidation, "could not %s: %v", what, e)
}

// Create saves a new connection, its credentials sealed (Seal), with
// the zones Check found.
func (s *Service) Create(ctx context.Context, p store.CreateDNSConnectionParams, zones []dnsprovider.Zone) error {
	return s.d.Store.Tx(ctx, func(q *store.Queries) error {
		row, err := q.CreateDNSConnection(ctx, p)
		if err != nil {
			return err
		}
		_, _, err = saveZones(ctx, q, row.ID, zones)
		return err
	})
}

// Change is what checking a connection again changed.
type Change struct {
	// Zones is how many zones it reaches now.
	Zones          int
	Added, Dropped []string
	// Failed are the hostnames whose zone no connection they may use
	// holds any more.
	Failed []string
}

// Recheck checks connection row with creds, saves them, lists its zones
// again, moves its records to the zones' new connections, and has its
// waiting records tried again.
func (s *Service) Recheck(ctx context.Context, row store.DnsConnection, creds dnsprovider.Credentials, by string) (Change, error) {
	zones, err := s.Check(ctx, dnsprovider.Kind(row.Provider), creds)
	if err != nil {
		return Change{}, err
	}
	sealed, err := s.Seal(row.OrgID, row.Name, creds)
	if err != nil {
		return Change{}, err
	}
	t := now()
	ch := Change{Zones: len(zones)}
	err = s.d.Store.Tx(ctx, func(q *store.Queries) error {
		if err := q.UpdateDNSConnection(ctx, store.UpdateDNSConnectionParams{Credentials: sealed, UpdatedAt: t, UpdatedBy: by, ID: row.ID}); err != nil {
			return err
		}
		if err := q.RetryConnectionDNSRecords(ctx, store.RetryConnectionDNSRecordsParams{UpdatedAt: t, ConnectionID: row.ID}); err != nil {
			return err
		}
		if ch.Added, ch.Dropped, err = saveZones(ctx, q, row.ID, zones); err != nil {
			return err
		}
		ch.Failed, err = rehome(ctx, q, row, false)
		return err
	})
	if err != nil {
		return Change{}, err
	}
	s.d.Host.ConnectionWorks(ctx, alertKey(row.ID))
	return ch, nil
}

// Remove deletes connection row. Its domains' records move to another
// connection that holds their zone; Dock forgets the rest.
func (s *Service) Remove(ctx context.Context, row store.DnsConnection) error {
	err := s.d.Store.Tx(ctx, func(q *store.Queries) error {
		if err := q.DeleteDNSZones(ctx, row.ID); err != nil {
			return err
		}
		if _, err := rehome(ctx, q, row, true); err != nil {
			return err
		}
		return q.DeleteDNSConnection(ctx, row.ID)
	})
	if err != nil {
		return err
	}
	s.d.Host.ConnectionWorks(ctx, alertKey(row.ID))
	return nil
}

// RetryServer has the records of a server's domains checked against its
// addresses again.
func (s *Service) RetryServer(ctx context.Context, serverID int64) {
	n, err := s.d.Store.RetryServerDNSRecords(ctx, store.RetryServerDNSRecordsParams{UpdatedAt: now(), ServerID: serverID})
	if err != nil {
		s.d.Log.Error("recheck DNS records of a server", "server_id", serverID, "err", err)
		return
	}
	if n > 0 {
		s.Kick()
	}
}

func saveZones(ctx context.Context, q *store.Queries, connID int64, zones []dnsprovider.Zone) (added, dropped []string, err error) {
	held, err := q.ListDNSZones(ctx)
	if err != nil {
		return nil, nil, err
	}
	before := map[string]bool{}
	for _, h := range held {
		if h.DnsZone.ConnectionID == connID {
			before[h.DnsZone.Name] = true
		}
	}
	if err := q.DeleteDNSZones(ctx, connID); err != nil {
		return nil, nil, err
	}
	for _, z := range zones {
		if err := q.SaveDNSZone(ctx, store.SaveDNSZoneParams{ConnectionID: connID, ZoneID: z.ID, Name: z.Name}); err != nil {
			return nil, nil, err
		}
		if !before[z.Name] {
			added = append(added, z.Name)
		}
		delete(before, z.Name)
	}
	for name := range before {
		dropped = append(dropped, name)
	}
	slices.Sort(added)
	slices.Sort(dropped)
	return added, dropped, nil
}

// rehome moves the records of conn whose zone it no longer holds (all
// of them when removing) to another connection the domain's org may use
// that holds the zone, and fails the rest; it returns the hostnames that
// failed. Removing, the rest go with the connection.
func rehome(ctx context.Context, q *store.Queries, conn store.DnsConnection, removing bool) ([]string, error) {
	recs, err := q.ListConnectionDNSRecords(ctx, conn.ID)
	if err != nil || len(recs) == 0 {
		return nil, err
	}
	rows, err := q.ListDNSZones(ctx)
	if err != nil {
		return nil, err
	}
	zones := toZones(rows)
	var failed []string
	t := now()
	for _, rr := range recs {
		r, org := rr.DnsRecord, rr.OrgID
		if rr.DnsRecord.DomainID == nil {
			org = owner(conn)
		}
		if !removing && slices.ContainsFunc(zones, func(z Zone) bool { return z.ConnectionID == conn.ID && z.Name == r.ZoneName }) {
			continue
		}
		if z, ok := pick(zones, org, func(z Zone) bool { return z.ConnectionID != conn.ID && z.Name == r.ZoneName }); ok {
			if err := q.MoveDNSRecord(ctx, store.MoveDNSRecordParams{ConnectionID: z.ConnectionID, ZoneID: z.ZoneID, UpdatedAt: t, ID: r.ID}); err != nil {
				return nil, err
			}
			continue
		}
		if removing {
			continue
		}
		reason := fmt.Sprintf("DNS connection %s no longer reaches the zone %s, and no other connection this domain may use has it; give a connection's credentials that zone, then refresh it (`dock dns refresh <name>`)", conn.Name, r.ZoneName)
		if r.Status == "error" && r.Reason == reason {
			continue
		}
		if err := q.FailDNSRecord(ctx, store.FailDNSRecordParams{Reason: reason, UpdatedAt: t, ID: r.ID}); err != nil {
			return nil, err
		}
		failed = append(failed, r.Hostname)
	}
	return failed, nil
}
