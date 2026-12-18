package dnsconn

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/store"
)

// A hostname's zone is the longest that holds it among those its org may
// use: the org's own before the platform's, and the platform's only when
// shared, except for the platform itself (org 0).
func TestZoneFor(t *testing.T) {
	zone := func(conn int64, name string, org int64, shared bool) store.ListDNSZonesRow {
		return store.ListDNSZonesRow{DnsZone: store.DnsZone{ConnectionID: conn, Name: name}, OrgID: org, Shared: shared}
	}
	s := &Service{zones: toZones([]store.ListDNSZonesRow{
		zone(1, "example.com", 0, true),
		zone(2, "example.com", 7, false),
		zone(3, "apps.example.com", 0, false),
		zone(4, "other.org", 0, false),
	})}
	for _, tc := range []struct {
		org  int64
		host string
		want int64
	}{
		{7, "shop.example.com", 2},
		{8, "shop.example.com", 1},
		{8, "web.apps.example.com", 1},
		{0, "web.apps.example.com", 3},
		{0, "shop.example.com", 1},
		{8, "other.org", 0},
		{8, "notexample.com", 0},
	} {
		z, ok := s.ZoneFor(tc.org, tc.host)
		if got := z.ConnectionID; got != tc.want || ok != (tc.want != 0) {
			t.Errorf("org %d, %s: connection %d (%v), want %d", tc.org, tc.host, got, ok, tc.want)
		}
	}
}
