package publicdomain

import (
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/store"
)

func TestPickIsYourOwnOnceItWorks(t *testing.T) {
	verified := time.Now()
	generated := store.Domain{ID: 1, ServiceID: 1, Hostname: "app-x.apps.example.com", Generated: true, Status: "active", VerifiedAt: &verified}
	waiting := store.Domain{ID: 2, ServiceID: 1, Hostname: "app.example.com", Status: "waiting_for_dns", VerifiedAt: &verified}
	working := waiting
	working.Status = "active"
	redirect := store.Domain{ID: 3, ServiceID: 1, Hostname: "www.example.com", Status: "active", VerifiedAt: &verified, RedirectTo: "app.example.com"}
	second := working
	second.ID, second.Hostname = 4, "second.example.com"
	wildcard := working
	wildcard.ID, wildcard.Hostname = 0, "*.example.com"
	for _, tc := range []struct {
		name    string
		domains []store.Domain
		want    string
	}{
		{"none", nil, ""},
		{"only a redirect", []store.Domain{redirect}, ""},
		{"first added while yours waits", []store.Domain{waiting, generated}, "app-x.apps.example.com"},
		{"yours once it works", []store.Domain{generated, working, redirect}, "app.example.com"},
		{"the first of yours", []store.Domain{second, working}, "app.example.com"},
		{"a wildcard last", []store.Domain{wildcard, generated}, "app-x.apps.example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Pick(tc.domains)[1]; got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStale(t *testing.T) {
	for _, tc := range []struct {
		value, address, old string
		stale               bool
		running             string
	}{
		{"https://app.example.com", "app.example.com", "app.example.com", false, ""},
		{"https://old.example.com", "app.example.com", "old.example.com", true, "old.example.com"},
		{"https://my-app.example.com", "app.example.com", "my-app.example.com", true, "my-app.example.com"},
		{"https://my-app.example.com", "my-app.example.com", "app.example.com", false, ""},
		{"s3cret", "app.example.com", "old.example.com", true, ""},
		{"https://old.example.com", "", "old.example.com", true, "old.example.com"},
	} {
		if old, running := stale(tc.value, tc.address, tc.old); old != tc.stale || running != tc.running {
			t.Errorf("stale(%q, %q, %q) = %v, %q", tc.value, tc.address, tc.old, old, running)
		}
	}
}
