package store

import (
	"context"
	"testing"
	"time"
)

// SetDNSRecordAdded lands whatever the row's generation, but only on the
// row the worker loaded: not on one that reused its id for another
// hostname, nor on the same hostname through another connection.
func TestSetDNSRecordAddedKeepsToItsRecord(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	at := time.Now().UTC()
	conn := func(name string) int64 {
		c, err := s.CreateDNSConnection(ctx, CreateDNSConnectionParams{Name: name, Provider: "hetzner", Credentials: []byte{0}, CreatedAt: at, UpdatedAt: at, UpdatedBy: "op"})
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	a, b := conn("a"), conn("b")
	record := func(host string, connID int64) DnsRecord {
		if _, err := s.SaveDNSRecord(ctx, SaveDNSRecordParams{Hostname: host, ConnectionID: connID, ZoneID: "z", ZoneName: "example.com", UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
		r, err := s.GetDNSRecord(ctx, host)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	set := func(r DnsRecord, added string) {
		if err := s.SetDNSRecordAdded(ctx, SetDNSRecordAddedParams{Added: added, ID: r.ID, Hostname: r.Hostname, ConnectionID: r.ConnectionID}); err != nil {
			t.Fatal(err)
		}
	}
	added := func(host string) string {
		r, err := s.GetDNSRecord(ctx, host)
		if err != nil {
			t.Fatal(err)
		}
		return r.Added
	}

	old := record("shop.example.com", a)
	set(old, "A 203.0.113.10\n")
	if got := added("shop.example.com"); got != "A 203.0.113.10\n" {
		t.Fatalf("added = %q", got)
	}

	if _, err := s.DeleteDNSRecord(ctx, DeleteDNSRecordParams{ID: old.ID, Gen: old.Gen}); err != nil {
		t.Fatal(err)
	}
	reused := record("blog.example.com", b)
	if reused.ID != old.ID {
		t.Fatalf("id %d not reused (was %d)", reused.ID, old.ID)
	}
	set(old, "A 203.0.113.11\n")
	if got := added("blog.example.com"); got != "" {
		t.Errorf("a reused id took the old record's values: %q", got)
	}
}
