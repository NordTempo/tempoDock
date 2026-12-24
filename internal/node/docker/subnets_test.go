package docker

import (
	"context"
	"net/http"
	"net/netip"
	"slices"
	"testing"
)

func TestSubnets(t *testing.T) {
	r := fakeDocker(t, http.StatusOK, `[
		{"Name":"dock-1","IPAM":{"Config":[{"Subnet":"10.213.1.0/24"}]}},
		{"Name":"dock-old","IPAM":{"Config":[{"Subnet":"172.20.0.0/16"},{}]}},
		{"Name":"dock-host","IPAM":{}}]`)
	got, err := r.Subnets(context.Background())
	want := []netip.Prefix{netip.MustParsePrefix("10.213.1.0/24"), netip.MustParsePrefix("172.20.0.0/16")}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Subnets = %v, %v; want %v", got, err, want)
	}
}
