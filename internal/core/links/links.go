// Package links reads which services of an environment point at which from
// their variables' values.
package links

import (
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/sorted"
)

// Reference matches a ${{scope.KEY}} reference in a value: the scope (a
// service's name, Shared or the organization's) and the key.
var Reference = regexp.MustCompile(`\$\{\{\s*([a-z0-9-]+)\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)

// Repoint has value's references to service from point at to.
func Repoint(value, from, to string) string {
	return Reference.ReplaceAllStringFunc(value, func(ref string) string {
		if m := Reference.FindStringSubmatch(ref); m[1] == from {
			return "${{" + to + "." + m[2] + "}}"
		}
		return ref
	})
}

// Host finds a host name used as an address.
type Host struct {
	name string
	re   *regexp.Regexp
}

// NewHost finds name.
func NewHost(name string) Host {
	h := regexp.QuoteMeta(name)
	const before, after = `(?:^|[\s=,;'"@(\[|]|//)`, `(?:$|[^\w.-])`
	return Host{name, regexp.MustCompile(before + h + `(?::\d|\s+\d{2,5}\b)` +
		`|(?:@|//)` + h + after +
		`|(?i:(?:^|[\s;&?{"'-])\w*(?:host|hostname|server|addr|address))["']?(?:\s*[=:]\s*|\s+)["']?` + h + after +
		`|(?:^|\s)-h\s*["']?` + h + after)}
}

// InText reports whether a command, or a value with several addresses, has
// it: "db:5432", "nc db 5432", "postgres://app@db/app", "--db-host=db".
func (h Host) InText(text string) bool {
	return h.re.MatchString(userRe.ReplaceAllString(text, "@"))
}

// userRe matches who signs in to an address: "app:pw@" in
// "postgres://app:pw@db/app".
var userRe = regexp.MustCompile(`[^\s/@:=,;'"(\[|]+(?::[^\s/@,;'"?]*)?@`)

// InVariable reports whether a variable has it. A value that is the name
// and nothing else is an address unless the key says it names something
// (APP_NAME=web). A reference is none.
func (h Host) InVariable(key, value string) bool {
	if value == h.name {
		return !nameKeyRe.MatchString(key)
	}
	value = Reference.ReplaceAllString(value, unread)
	return h.InText(value) || len(Find(map[string]string{h.name: h.name}, []Variable{{Key: key, Value: value}})) > 0
}

var nameKeyRe = regexp.MustCompile(`(?i)(^|_|^pg)(name|app|application|service|project|env|environment|database|db|schema|user|username|role|owner|tag|id|key|password|secret|token|mode|type|connection|driver|dialect|engine|client|adapter)$`)

// Shared is the scope of the environment's shared variables.
const Shared = "shared"

// Variable is a live variable. Service is empty for a shared one.
type Variable struct{ Service, Key, Value string }

// Find says which services point at which: a reference to one (also one
// behind a shared variable), or an address whose host is one. hosts maps
// every service's name, domains and paths (shop.example.com/api) to its
// name, and paths that go elsewhere to "". A link from shared variables has
// no From. It names variables and never tells a value.
func Find(hosts map[string]string, vars []Variable) []apitypes.ServiceLink {
	f := finder{hosts: hosts, shared: map[string]string{}}
	for _, v := range vars {
		if v.Service == "" {
			f.shared[v.Key] = v.Value
		}
	}
	type pair struct{ from, to string }
	keys := map[pair][]string{}
	for _, v := range vars {
		for _, to := range f.targets(v.Key, v.Value) {
			if p := (pair{v.Service, to}); to != v.Service {
				keys[p] = append(keys[p], v.Key)
			}
		}
	}
	out := make([]apitypes.ServiceLink, 0, len(keys))
	for p, ks := range keys {
		slices.Sort(ks)
		out = append(out, apitypes.ServiceLink{From: p.from, To: p.to, Variables: ks})
	}
	sorted.By(out, func(a, b apitypes.ServiceLink) int {
		return cmp.Or(strings.Compare(a.From, b.From), strings.Compare(a.To, b.To))
	})
	return out
}

// With adds more uses to those of Find: typed has where each service is
// named, as service.KEY.
func With(uses []apitypes.ServiceLink, typed map[string][]string) []apitypes.ServiceLink {
	for _, to := range slices.Sorted(maps.Keys(typed)) {
		for _, at := range typed[to] {
			from, key, _ := strings.Cut(at, ".")
			if from == Shared {
				from = ""
			}
			i := slices.IndexFunc(uses, func(l apitypes.ServiceLink) bool { return l.From == from && l.To == to })
			switch {
			case from == to:
			case i < 0:
				uses = append(uses, apitypes.ServiceLink{From: from, To: to, Variables: []string{key}})
			case !slices.Contains(uses[i].Variables, key):
				uses[i].Variables = append(uses[i].Variables, key)
			}
		}
	}
	return uses
}

// finder finds the services a variable's value points at.
type finder struct {
	// hosts maps a service's name, its domains and its paths to its name.
	hosts  map[string]string
	shared map[string]string
}

// targets lists the services value points at, each once. A shared value is
// read as part of the value that asks for it, as a release gets it, up to
// maxShared bytes of them.
func (f finder) targets(key, value string) []string {
	var out []string
	reading, room := map[string]bool{}, maxShared
	add := func(host string) {
		if name := f.hosts[host]; name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	var fill func(value string) string
	fill = func(value string) string {
		return Reference.ReplaceAllStringFunc(value, func(ref string) string {
			m := Reference.FindStringSubmatch(ref)
			switch scope, k := m[1], m[2]; {
			case scope != Shared:
				add(scope)
			case !reading[k] && len(f.shared[k]) <= room:
				room -= len(f.shared[k])
				reading[k] = true
				defer delete(reading, k)
				return fill(f.shared[k])
			}
			return unread
		})
	}
	for part := range strings.SplitSeq(fill(value), ",") {
		for _, pair := range pairRe.FindAllStringSubmatch(part, -1) {
			host, _ := address("host", pair[1])
			add(host)
		}
		host, path := address(key, part)
		for path != "" {
			if _, ok := f.hosts[host+path]; ok {
				break
			}
			path = path[:strings.LastIndexByte(path, '/')]
		}
		add(host + path)
	}
	return out
}

// maxShared is how much of shared values one value is read with: far more
// than addresses take, and an end to ones that multiply each other.
const maxShared = 64 << 10

// unread stands for a reference's value inside an address. No host has it.
const unread = "$"

var (
	portRe    = regexp.MustCompile(`:(\d+|\$)$`)
	hostKeyRe = regexp.MustCompile(`(?i)(^|_|^(pg|db|database|postgres|mysql|redis|mongo))(host|hostname|server|addr|address)(_(rw?|ro|read|write|reader|writer|primary|replica))?$`)
	// pairRe matches the host in "host=db user=app", "Server=db;Port=1",
	// "postgresql:///app?host=db" and `{"host":"db"}`.
	pairRe = regexp.MustCompile(`(?i)(?:^|[;\s?&{"'])(?:host|hostaddr|hostname|server|data source)["']?\s*[=:]\s*["']?([^;\s"'&}]+)`)
)

// address is the host of a URL or host:port, or of a bare name when the
// variable's own name says it holds one (DB_HOST=db), and the path after
// it ("/api"); else "".
func address(key, value string) (host, path string) {
	value = strings.ToLower(strings.TrimSpace(value))
	_, rest, isURL := strings.Cut(value, "://")
	if !isURL {
		rest = value
	}
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest, path = rest[:i], rest[i:]
	}
	rest = rest[strings.LastIndex(rest, "@")+1:]
	host = portRe.ReplaceAllString(rest, "")
	if !isURL && host == rest && !hostKeyRe.MatchString(key) {
		return "", ""
	}
	return host, path
}
