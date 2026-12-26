// Package publicdomain says which hostname is a service's address,
// DOCK_PUBLIC_DOMAIN, and which services still run with an old one. It also
// makes generated hostnames (ADR 0087): a readable prefix and a random part,
// web-shop-staging-k7m2q9x.<base>, so nobody finds another org's service,
// preview, status page or dashboard by guessing its names. The random part is
// fixed once made: the hostname is stored (domains, sites) or its random part
// is (status_pages.address_key).
package publicdomain

import (
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/links"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Key is the variable that holds a service's address.
const Key = "DOCK_PUBLIC_DOMAIN"

// Pick chooses each service's address, by service ID, among its domains
// that don't redirect: the first of its own that has worked, or else the
// first added. A wildcard is the last choice.
func Pick(domains []store.Domain) map[int64]string {
	rank := func(d store.Domain) int {
		switch {
		case strings.HasPrefix(d.Hostname, "*."):
			return 2
		case d.Generated || d.VerifiedAt == nil || !d.Worked:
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
	// Running opens the environment its active release runs with, nil when
	// it can't be read; nil itself without a release that counts, as while
	// the service is stopped or deploys.
	Running func() map[string]string
}

// Uses lists, by service, the variables that get a service's address,
// directly or through other variables, and whether the running release
// has it, has another, or can't tell: a value the variable's text can't
// have given isn't an old address. shared are the environment's shared
// variables. It names variables and hostnames Dock gave out, and never
// tells a value.
func Uses(services map[string]Service, shared map[string]string) map[string][]apitypes.AddressUse {
	r := reader{services, shared}
	envs := map[string]map[string]string{}
	runs := func(name string) map[string]string {
		env, ok := envs[name]
		if open := services[name].Running; !ok && open != nil {
			env = open()
			envs[name] = env
		}
		return env
	}
	out := map[string][]apitypes.AddressUse{}
	for name, s := range services {
		for _, key := range slices.Sorted(maps.Keys(s.Variables)) {
			for _, of := range r.addresses(name, key, map[string]bool{}) {
				use := apitypes.AddressUse{Service: name, Variable: key, Of: of, Address: services[of].Address}
				if value, ok := runs(name)[key]; ok {
					was := r.hostname(name, key, of, value, use.Address)
					use.Current = was != "" && was == use.Address
					use.Stale = was != "" && !use.Current
					if use.Stale && was == runs(of)[Key] {
						use.Running = was
					}
				}
				out[name] = append(out[name], use)
			}
		}
	}
	return out
}

const (
	anyHostname = `((?:[a-z0-9_*-]+\.)+[a-z0-9-]+)`

	addressMark = "\x00a"
	anyMark     = "\x00*"
)

func (r reader) hostname(scope, key, of, value, address string) string {
	for _, known := range []bool{true, false} {
		text, _ := r.pattern(scope, key, of, known, map[string]bool{})
		text = strings.ReplaceAll(text, anyMark+addressMark, `(?:.*[^a-z0-9_*.-])?`+addressMark)
		text = strings.ReplaceAll(text, addressMark+anyMark, addressMark+`(?:[^a-z0-9_*.-].*)?`)
		text = strings.ReplaceAll(text, anyMark, ".*")
		match := func(host string) []string {
			re, err := regexp.Compile("(?s)^" + strings.ReplaceAll(text, addressMark, host) + "$")
			if err != nil {
				return nil
			}
			return re.FindStringSubmatch(value)
		}
		if address != "" && match(regexp.QuoteMeta(address)) != nil {
			return address
		}
		if m := match(anyHostname); m != nil {
			return m[1]
		}
	}
	return ""
}

func (r reader) pattern(scope, key, of string, known bool, read map[string]bool) (text string, has bool) {
	read[scope+"."+key] = true
	value := r.value(scope, key)
	var b strings.Builder
	end := 0
	for _, m := range links.Reference.FindAllStringSubmatchIndex(value, -1) {
		b.WriteString(regexp.QuoteMeta(value[end:m[0]]))
		end = m[1]
		switch from, k := value[m[2]:m[3]], value[m[4]:m[5]]; {
		case k == Key && from == of:
			b.WriteString(addressMark)
			has = true
			continue
		case k != Key && !read[from+"."+k]:
			inner, ok := r.pattern(from, k, of, known, read)
			if ok || known && r.has(from, k) {
				b.WriteString(inner)
				has = has || ok
				continue
			}
		}
		b.WriteString(anyMark)
	}
	b.WriteString(regexp.QuoteMeta(value[end:]))
	return b.String(), has
}

type reader struct {
	services map[string]Service
	shared   map[string]string
}

func (r reader) value(scope, key string) string {
	if scope == links.Shared {
		return r.shared[key]
	}
	return r.services[scope].Variables[key]
}

func (r reader) has(scope, key string) bool {
	vars := r.shared
	if scope != links.Shared {
		vars = r.services[scope].Variables
	}
	_, ok := vars[key]
	return ok
}

func (r reader) addresses(scope, key string, read map[string]bool) []string {
	id := scope + "." + key
	if read[id] {
		return nil
	}
	read[id] = true
	var out []string
	for _, m := range links.Reference.FindAllStringSubmatch(r.value(scope, key), -1) {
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
