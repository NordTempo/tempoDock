package images

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/distribution/reference"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/httpkit"
)

// DockerHub is the registry of an image that names none.
const DockerHub = "docker.io"

// ValidateRef refuses an image someone may not deploy by name: one Dock
// built, one in the platform registry, or one on an address g forbids. It
// looks nothing up; CheckRegistry does, before the pull.
func ValidateRef(ref, registry string, g *egress.Guard) error {
	if _, ok := TagProject(ref); ok {
		return datapanel.Errorf(apitypes.CodeValidation, "image %q is a name Dock gives the images it builds, which are deployed by their service, not by name; deploy from source, or use an image's name on its own registry", ref)
	}
	if _, err := reference.ParseNormalizedNamed(ref); ref != "" && err != nil {
		return datapanel.Errorf(apitypes.CodeValidation, "image %q is not a valid image reference; write it in lower case as name[:tag] or registry/name[:tag], like nginx:1.27 or ghcr.io/acme/app:v1", ref)
	}
	host := RegistryHost(ref)
	if host == "" {
		return nil
	}
	if registry != "" && strings.EqualFold(host, registry) {
		return datapanel.Errorf(apitypes.CodeValidation, "image %q is in the platform registry, which only holds images the platform built; deploy from source or use another registry", ref)
	}
	h := registryAddr(host)
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return datapanel.Errorf(apitypes.CodeValidation, "image %q is on a localhost registry; use a public registry", ref)
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return addrErr(g, ref, ip)
	}
	return nil
}

func registryAddr(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

func addrErr(g *egress.Guard, ref string, ip netip.Addr) error {
	if g.AddrErr(ip) == nil {
		return nil
	}
	if ip = ip.Unmap(); httpkit.IsSelfAddr(ip) || httpkit.IsInternalAddr(ip) {
		return datapanel.Errorf(apitypes.CodeValidation, "image %q is on a registry at %s, a loopback, link-local or cloud metadata address, which servers never pull from; push it to a public registry", ref, ip)
	}
	return datapanel.Errorf(apitypes.CodeValidation, "image %q is on a registry at a private address (%s); push it to a public registry, or an operator lets apps and pulls reach that network with [network] allow_private", ref, ip)
}

const pullLookupTimeout = 5 * time.Second

// CheckRegistry looks up the registry host of ref and refuses it when it
// points somewhere servers may not pull from.
func (s *Service) CheckRegistry(ctx context.Context, ref, host string) error {
	if host == DockerHub {
		return nil
	}
	h := registryAddr(host)
	if ip, err := netip.ParseAddr(h); err == nil {
		return addrErr(s.d.Pulls, ref, ip)
	}
	lctx, cancel := context.WithTimeout(ctx, pullLookupTimeout)
	defer cancel()
	addrs, err := s.d.LookupIP(lctx, h)
	if err != nil {
		return fmt.Errorf("look up registry %s before pulling %s from it (check the image name): %w", host, ref, err)
	}
	for _, ip := range addrs {
		if err := addrErr(s.d.Pulls, ref, ip); err != nil {
			return err
		}
	}
	return nil
}

// RegistryHost is the registry ref names, or "" when it names none.
func RegistryHost(ref string) string {
	first, _, ok := strings.Cut(ref, "/")
	if !ok || !strings.ContainsAny(first, ".:") && first != "localhost" {
		return ""
	}
	return first
}
