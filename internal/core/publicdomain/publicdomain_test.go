package publicdomain

import (
	"fmt"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

func TestPickIsYourOwnOnceItWorks(t *testing.T) {
	verified := time.Now()
	generated := store.Domain{ID: 1, ServiceID: 1, Hostname: "app-x.apps.example.com", Generated: true, Worked: true, VerifiedAt: &verified}
	waiting := store.Domain{ID: 2, ServiceID: 1, Hostname: "app.example.com", VerifiedAt: &verified}
	working := waiting
	working.Worked = true
	redirect := store.Domain{ID: 3, ServiceID: 1, Hostname: "www.example.com", Worked: true, VerifiedAt: &verified, RedirectTo: "app.example.com"}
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

// What the running release has is read through the variable's own text:
// the hostname in the address's place, and nothing when the text can't
// have given that value.
func TestUses(t *testing.T) {
	const plain = "https://${{app.DOCK_PUBLIC_DOMAIN}}"
	for _, tc := range []struct {
		name, variable, value, address, had string
		current, stale                      bool
		running                             string
	}{
		{"the same", plain, "https://app.example.com", "app.example.com", "app.example.com", true, false, ""},
		{"an old one", plain, "https://old.example.com", "app.example.com", "old.example.com", false, true, "old.example.com"},
		{"an old one no one else has", plain, "https://old.example.com", "app.example.com", "app.example.com", false, true, ""},
		{"www left behind", plain, "https://www.example.com", "example.com", "example.com", false, true, ""},
		{"a name before it", "https://api.${{app.DOCK_PUBLIC_DOMAIN}}/v1", "https://api.example.com/v1", "example.com", "example.com", true, false, ""},
		{"through a shared one", "${{shared.URL}}/x?k=${{app.SECRET}}", "https://old.example.com/x?k=s3cret", "example.com", "old.example.com", false, true, "old.example.com"},
		{"a scheme of its own", "${{app.SCHEME}}${{app.DOCK_PUBLIC_DOMAIN}}", "https://old.example.com", "example.com", "old.example.com", false, true, "old.example.com"},
		{"a name of its own", "${{app.SUB}}${{app.DOCK_PUBLIC_DOMAIN}}", "www.example.com", "example.com", "example.com", true, false, ""},
		{"a changed scheme", "${{app.SCHEME}}${{app.DOCK_PUBLIC_DOMAIN}}", "http://old.example.com", "example.com", "old.example.com", false, true, "old.example.com"},
		{"no domain left", plain, "https://old.example.com", "", "old.example.com", false, true, "old.example.com"},
		{"never an address", plain, "http://localhost:3000", "app.example.com", "app.example.com", false, false, ""},
		{"a secret", "${{app.DOCK_PUBLIC_DOMAIN}}", "s3cret", "app.example.com", "app.example.com", false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shared := map[string]string{"URL": plain}
			got := Uses(map[string]Service{
				"app": {Address: tc.address, Variables: map[string]string{"SECRET": "s3cret", "SCHEME": "https://", "SUB": "www."}, Running: func() map[string]string { return map[string]string{Key: tc.had} }},
				"web": {Variables: map[string]string{"APP_URL": tc.variable}, Running: func() map[string]string { return map[string]string{"APP_URL": tc.value} }},
			}, shared)["web"]
			want := apitypes.AddressUse{Service: "web", Variable: "APP_URL", Of: "app", Address: tc.address, Current: tc.current, Stale: tc.stale, Running: tc.running}
			if len(got) != 1 || got[0] != want {
				t.Errorf("got %+v, want %+v", got, want)
			}
		})
	}
}

// A variable is read once however often others use it, so references that
// multiply can't make a page slow, and ones in a circle end.
func TestUsesOfManyReferences(t *testing.T) {
	vars := map[string]string{"A0": "${{app.DOCK_PUBLIC_DOMAIN}}${{app.A40}}"}
	for i := range 40 {
		ref := fmt.Sprintf("${{app.A%d}}", i)
		vars[fmt.Sprintf("A%d", i+1)] = ref + ref
	}
	got := Uses(map[string]Service{"app": {Address: "example.com", Variables: vars, Running: func() map[string]string { return vars }}}, nil)
	if len(got["app"]) != 41 {
		t.Errorf("%d uses, want 41", len(got["app"]))
	}
}
