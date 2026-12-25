// Package dnsconn is Dock's DNS connections besides Cloudflare (ADR
// 2026-12-16-dns-providers): credentials for Hetzner, Route 53,
// DigitalOcean, OVH or Porkbun, with which Dock adds A/AAAA records for
// domains from their zones and DNS-01 records for wildcard
// certificates. They are the platform's or an org's own, as Cloudflare
// connections are, and their zones are kept in memory to match
// hostnames. Credentials are sealed and never returned.
//
// Rows of dns_records say what Dock wants; one worker (Run) makes the
// provider match, one call at a time, adding the addresses that are
// missing and removing the values it added that are no longer the
// server's. Idle (nothing pending) it has no timer.
//
// Core keeps who may change a connection, the audits, and the domains
// that use the zones.
package dnsconn

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/dnsprovider"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Host is what the DNS connections need from the rest of the daemon.
type Host interface {
	// PublicIPs are the public addresses server srv takes traffic on
	// directly; none when it takes traffic through a tunnel.
	PublicIPs(srv store.Server) []string
	// ConnectionWorks resolves the connection alert under key.
	ConnectionWorks(ctx context.Context, key string)
	// ConnectionFailing raises the alert under key about connection conn
	// of org (0: the platform's).
	ConnectionFailing(ctx context.Context, org int64, key, conn, title, msg, command string)
	// RouteReady says hostname's DNS points at its server now.
	RouteReady(hostname string)
	// RecordChanged says the DNS status of hostname's domain changed.
	RecordChanged(ctx context.Context, hostname string)
}

// Deps is what New needs.
type Deps struct {
	Store *store.Store
	Log   *slog.Logger
	Host  Host
	// Box and Sealed seal each connection's credentials.
	Box    *secrets.Box
	Sealed secrets.Column
	// NewProvider makes a provider's client; nil makes the real one, at
	// API when it is set.
	NewProvider func(dnsprovider.Kind, dnsprovider.Credentials) (dnsprovider.Provider, error)
	API         string
	// Go starts a goroutine with recovery; Safely runs fn with it.
	Go     func(what string, fn func())
	Safely func(what string, fn func())
}

// Service is the DNS connections and their records. New makes one.
type Service struct {
	d    Deps
	kick chan struct{}

	mu    sync.Mutex
	zones []Zone
	pause map[int64]time.Time
}

// New returns d's DNS connections, with no zones until Load.
func New(d Deps) *Service {
	if d.NewProvider == nil {
		d.NewProvider = func(k dnsprovider.Kind, cr dnsprovider.Credentials) (dnsprovider.Provider, error) {
			return dnsprovider.New(k, cr, dnsprovider.Options{API: d.API})
		}
	}
	return &Service{d: d, kick: make(chan struct{}, 1), pause: map[int64]time.Time{}}
}

// Zone is a zone a DNS connection reaches.
type Zone struct {
	store.DnsZone
	// Org owns the connection, 0 for the platform's; Shared says the
	// platform's serves orgs too.
	Org    int64
	Shared bool
	// Connection is the connection's name.
	Connection string
	Provider   dnsprovider.Kind
}

func (z Zone) usableBy(org int64) bool {
	if z.Org == 0 {
		return org == 0 || z.Shared
	}
	return z.Org == org
}

// Ref is the zone as its provider's client takes it.
func (z Zone) Ref() dnsprovider.Zone { return dnsprovider.Zone{ID: z.ZoneID, Name: z.Name} }

// Kick has the worker look at the records again.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Load reads every connection's zones from the store.
func (s *Service) Load(ctx context.Context) error {
	rows, err := s.d.Store.ListDNSZones(ctx)
	if err != nil {
		return err
	}
	zones := toZones(rows)
	s.mu.Lock()
	s.zones = zones
	s.mu.Unlock()
	return nil
}

func toZones(rows []store.ListDNSZonesRow) []Zone {
	zones := make([]Zone, len(rows))
	for i, r := range rows {
		zones[i] = Zone{DnsZone: r.DnsZone, Org: r.OrgID, Shared: r.Shared, Connection: r.ConnectionName, Provider: dnsprovider.Kind(r.Provider)}
	}
	sorted.StableBy(zones, func(a, b Zone) int { return cmp.Compare(len(b.Name), len(a.Name)) })
	return zones
}

// pick is the zone of zones matching match that org may use: its own
// first, else the platform's (shared, unless org is 0); zones are
// longest name first.
func pick(zones []Zone, org int64, match func(Zone) bool) (Zone, bool) {
	var platform *Zone
	for i, z := range zones {
		if !z.usableBy(org) || !match(z) {
			continue
		}
		if z.Org != 0 {
			return z, true
		}
		if platform == nil {
			platform = &zones[i]
		}
	}
	if platform == nil {
		return Zone{}, false
	}
	return *platform, true
}

// ZoneFor is the longest zone org may use that holds hostname.
func (s *Service) ZoneFor(org int64, hostname string) (Zone, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return pick(s.zones, org, func(z Zone) bool { return hostname == z.Name || strings.HasSuffix(hostname, "."+z.Name) })
}

// ZoneByID is connection connID's zone called name.
func (s *Service) ZoneByID(connID int64, name string) (Zone, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, z := range s.zones {
		if z.ConnectionID == connID && z.Name == name {
			return z, true
		}
	}
	return Zone{}, false
}

// Usable lists the zones org may add domains from, one per name.
func (s *Service) Usable(org int64) []apitypes.DNSZone {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []apitypes.DNSZone
	for _, z := range s.zones {
		if !z.usableBy(org) || slices.ContainsFunc(out, func(o apitypes.DNSZone) bool { return o.Name == z.Name }) {
			continue
		}
		if z, ok := pick(s.zones, org, func(o Zone) bool { return o.Name == z.Name }); ok {
			out = append(out, apitypes.DNSZone{Name: z.Name, Provider: string(z.Provider), Connection: z.Connection, Platform: z.Org == 0})
		}
	}
	return out
}

func (s *Service) aad(org *int64, name string) secrets.AAD {
	if org == nil {
		return s.d.Sealed.AAD(name)
	}
	return s.d.Sealed.AAD(strconv.FormatInt(*org, 10) + "/" + name)
}

// Seal seals the credentials of connection name of org (nil: the
// platform's).
func (s *Service) Seal(org *int64, name string, creds dnsprovider.Credentials) ([]byte, error) {
	raw, err := json.Marshal(creds)
	if err != nil {
		return nil, err
	}
	return s.d.Box.Seal(raw, s.aad(org, name))
}

// Credentials opens a connection's credentials.
func (s *Service) Credentials(row store.DnsConnection) (dnsprovider.Credentials, error) {
	var cr dnsprovider.Credentials
	raw, err := s.d.Box.Open(row.Credentials, s.aad(row.OrgID, row.Name))
	if err != nil {
		return cr, fmt.Errorf("open the credentials of DNS connection %s: %w", row.Name, err)
	}
	return cr, json.Unmarshal(raw, &cr)
}

// Provider is a client of a connection's provider with its credentials.
func (s *Service) Provider(row store.DnsConnection) (dnsprovider.Provider, error) {
	cr, err := s.Credentials(row)
	if err != nil {
		return nil, err
	}
	return s.d.NewProvider(dnsprovider.Kind(row.Provider), cr)
}

// SetCommand is the command that gives a connection new credentials.
func SetCommand(row store.DnsConnection) string {
	flag := ""
	if row.OrgID == nil {
		flag = " --platform"
	}
	return "dock dns set " + row.Name + flag + " --credentials-stdin"
}

func owner(row store.DnsConnection) int64 {
	if row.OrgID == nil {
		return 0
	}
	return *row.OrgID
}

func alertKey(id int64) string { return "dns:" + strconv.FormatInt(id, 10) }

func (s *Service) failing(ctx context.Context, conn store.DnsConnection, msg, command string) {
	s.d.Host.ConnectionFailing(ctx, owner(conn), alertKey(conn.ID), "dns:"+conn.Name,
		"DNS connection "+conn.Name+" is failing", msg, command)
}

// AddrType is the record type of address ip: AAAA for IPv6, else A.
func AddrType(ip string) string {
	if a, err := netip.ParseAddr(ip); err == nil && a.Is6() && !a.Is4In6() {
		return "AAAA"
	}
	return "A"
}

func now() time.Time { return time.Now().UTC() }
