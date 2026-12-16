package docker

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/moby/moby/api/types/container"

	"github.com/NordTempo/tempoDock/internal/node"
)

func TestHostPortsKeepsPublishedOnce(t *testing.T) {
	got := hostPorts([]container.PortSummary{
		{IP: netip.MustParseAddr("::"), PrivatePort: 80, PublicPort: 8081, Type: "tcp"},
		{IP: netip.MustParseAddr("0.0.0.0"), PrivatePort: 80, PublicPort: 8081, Type: "tcp"},
		{IP: netip.MustParseAddr("0.0.0.0"), PrivatePort: 53, PublicPort: 53, Type: "udp"},
		{IP: netip.MustParseAddr("127.0.0.1"), PrivatePort: 5000, PublicPort: 5000, Type: "tcp"},
		{PrivatePort: 9000, Type: "tcp"},
	})
	want := []node.HostPort{
		{Public: 53, Private: 53, Proto: "udp"},
		{IP: "127.0.0.1", Public: 5000, Private: 5000, Proto: "tcp"},
		{Public: 8081, Private: 80, Proto: "tcp"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ports = %+v, want %+v", got, want)
	}
}
