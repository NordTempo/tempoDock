// Package publicdomain says which hostname is a service's address,
// DOCK_PUBLIC_DOMAIN, and which services still run with an old one.
package publicdomain

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/links"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Key is the variable that holds a service's address.
const Key = "DOCK_PUBLIC_DOMAIN"

// Pick chooses each service's address, by service ID, among its domains
// that don't redirect: the first of its own that works, or else the first
// added. A wildcard is the last choice.
func Pick(domains []store.Domain) map[int64]string {
	rank := func(d store.Domain) int {
		switch {
		case strings.HasPrefix(d.Hostname, "*."):
			return 2
		case d.Generated || d.VerifiedAt == nil || d.Status != string(apitypes.DomainActive):
			return 1
		}
		return 0
	}
	best := map[int64]store.Domain{}
	for _, d := range domains {
		if b, ok := best[d.ServiceID]; d.RedirectTo == "" && (!ok || cmp.Or(rank(d)-rank(b), int(d.ID-b.ID)) < 0) {
			best[d.ServiceID] = d
		}
	}
	out := make(map[int64]string, len(best))
	for id, d := range best {
		out[id] = d.Hostname
	}
	return out
}

// Service is one service of an environment, as Uses reads it.
type Service struct {
	// Address is what Pick chose, or empty.
	Address string
	// Variables are its live ones, the shared ones it gets among them,
	// before references are filled in.
	Variables map[string]string
	// Running opens the environment its active release runs with; nil
	// without one.
	Running func() (map[string]string, error)
	// Settled says the running release is what counts: the service is
	// neither stopped nor deploying. Only then can it have an old address.
	Settled bool
}

// Uses lists, by service, the variables that get a service's address,
// directly or through other variables, and whether the running release
// still has another. shared are the environment's shared variables. It
// names variables and hostnames Dock gave out, and never tells a value.
func Uses(services map[string]Service, shared map[string]string) (map[string][]apitypes.AddressUse, error) {
	r := reader{services, shared}
	envs := map[string]map[string]string{}
	runs := func(name string) (env map[string]string, err error) {
		env, ok := envs[name]
		if open := services[name].Running; !ok && open != nil {
			if env, err = open(); err == nil {
				envs[name] = env
			}
		}
		return env, err
	}
	out := map[string][]apitypes.AddressUse{}
	for name, s := range services {
		for _, key := range slices.Sorted(maps.Keys(s.Variables)) {
			for _, of := range r.addresses(name, key, map[string]bool{}) {
				use := apitypes.AddressUse{Service: name, Variable: key, Of: of, Address: services[of].Address}
				if s.Settled {
					env, err := runs(name)
					if err != nil {
						return nil, err
					}
					ofs, err := runs(of)
					if err != nil {
						return nil, err
					}
					if value, ok := env[key]; ok {
						use.Stale, use.Running = stale(value, use.Address, ofs[Key])
					}
				}
				out[name] = append(out[name], use)
			}
		}
	}
	return out, nil
}

func stale(value, address, old string) (stale bool, running string) {
	rest := value
	if !strings.Contains(old, address) {
		rest = strings.ReplaceAll(value, address, "")
	}
	if old != "" && old != address && strings.Contains(rest, old) {
		return true, old
	}
	return address == "" || !strings.Contains(value, address), ""
}

type reader struct {
	services map[string]Service
	shared   map[string]string
}

func (r reader) addresses(scope, key string, read map[string]bool) []string {
	id := scope + "." + key
	if read[id] {
		return nil
	}
	read[id] = true
	vars := r.services[scope].Variables
	if scope == links.Shared {
		vars = r.shared
	}
	var out []string
	for _, m := range links.Reference.FindAllStringSubmatch(vars[key], -1) {
		found := []string{m[1]}
		if m[2] != Key {
			found = r.addresses(m[1], m[2], read)
		} else if _, ok := r.services[m[1]]; !ok {
			continue
		}
		for _, of := range found {
			if !slices.Contains(out, of) {
				out = append(out, of)
			}
		}
	}
	return out
}
