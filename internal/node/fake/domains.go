package fake

import (
	"cmp"
	"context"
	"os"
	"strings"

	"github.com/NordTempo/tempoDock/internal/node"
)

// CheckDomain implements node.Proxy.
func (r *Runtime) CheckDomain(_ context.Context, hostname, zone string) (node.DomainCheck, error) {
	r.mu.Lock()
	fn := r.domainCheck
	if len(r.domainChecks) == 100 {
		r.domainChecks = r.domainChecks[1:]
	}
	r.domainChecks = append(r.domainChecks, hostname+" zone="+zone)
	r.mu.Unlock()
	if fn != nil {
		return fn(hostname), nil
	}
	if demoPendingDomain(hostname) {
		return node.DomainCheck{ExpectedIPs: []string{"127.0.0.1"}, Error: hostname + " doesn't resolve to this server yet"}, nil
	}
	if ip, ok := demoPrivateDomain(hostname); ok {
		dc := node.DomainCheck{ExpectedIPs: []string{"127.0.0.1"}, ResolvedIPs: []string{ip}, Private: true, DNSOK: ip == demoLocalIP}
		if !dc.DNSOK {
			dc.LocalIP, dc.Error = demoLocalIP, hostname+" points at "+ip+", a private address where this server doesn't answer"
		}
		return dc, nil
	}
	return node.DomainCheck{ExpectedIPs: []string{"127.0.0.1"}, ResolvedIPs: []string{"127.0.0.1"}, DNSOK: true, CertificateOK: true}, nil
}

const demoLocalIP = "192.168.1.20"

func demoPrivateDomain(hostname string) (ip string, ok bool) {
	for e := range strings.SplitSeq(os.Getenv("DOCK_FAKE_PRIVATE_DOMAINS"), ",") {
		if h, at, _ := strings.Cut(strings.TrimSpace(e), "="); h != "" && strings.EqualFold(h, hostname) {
			return cmp.Or(at, demoLocalIP), true
		}
	}
	return "", false
}

func demoPendingDomain(hostname string) bool {
	for h := range strings.SplitSeq(os.Getenv("DOCK_FAKE_PENDING_DOMAINS"), ",") {
		if strings.EqualFold(strings.TrimSpace(h), hostname) {
			return true
		}
	}
	return false
}
