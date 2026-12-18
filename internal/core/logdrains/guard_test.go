package logdrains

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/egress"
)

// A name that resolves to a private address is refused when connecting,
// for drains, unless apps may reach it; alert channels, which only
// operators configure, may still reach the LAN.
func TestGuardRefusesPrivateAddresses(t *testing.T) {
	s := New(Deps{Allow: []netip.Prefix{netip.MustParsePrefix("10.9.0.0/16")}})
	for _, addr := range []string{"10.0.0.5:80", "192.168.1.1:443", "100.64.1.1:3100", "[fd00::1]:514", "[::ffff:10.0.0.5]:80"} {
		if err := s.guard.Control("tcp", addr, nil); err == nil || !strings.Contains(err.Error(), "private address") {
			t.Errorf("drain connection to %s: %v", addr, err)
		}
	}
	if err := s.guard.Control("tcp", "203.0.113.7:443", nil); err != nil {
		t.Errorf("drain connection to a public address: %v", err)
	}
	// What the operator lets apps reach (`[network] allow_private`).
	if err := s.guard.Control("tcp", "10.9.4.2:3100", nil); err != nil {
		t.Errorf("drain connection to an allowed private address: %v", err)
	}
	alerts := egress.Guard{What: "alerts"}
	if err := alerts.Control("tcp", "192.168.1.1:443", nil); err != nil {
		t.Errorf("alert connection to the LAN: %v", err)
	}
}
