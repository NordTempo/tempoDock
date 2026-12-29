// Package compose converts a Docker Compose file into a Dock project file
// (ADR 0049). It is a pure conversion: no network, no database, no core.
// The daemon calls Convert for `dock import compose` and the UI's "From
// Compose", then plans the result like any project file.
//
// Only the subset Dock can run is mapped. Everything else, including keys
// it doesn't know, is reported as a Warning: nothing is dropped silently.
package compose

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/pb33f/go-yaml"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/sorted"
)

// Input is a Compose file and the files it reads.
type Input struct {
	Compose []byte
	// Project is the Dock project's name. Empty: the Compose file's
	// top-level `name`, else "app".
	Project string
	// EnvFiles are file contents by path as written in the Compose file
	// (env_file entries), plus ".env", used for ${VAR} interpolation.
	EnvFiles map[string]string
}

// Result is the converted project.
type Result struct {
	// File is the project file: version 1, one environment "production"
	// of kind production.
	File apitypes.ProjectExport
	// Secrets are the secret variables: their names are in File's
	// variables, their values only here.
	Secrets []Secret
	// Warnings are everything that isn't mapped exactly, sorted by service
	// (top-level ones first), then key.
	Warnings []Warning
	// Builds say where to deploy each source service from.
	Builds []Build
	// MissingFiles are env files the Compose file reads that weren't in
	// Input.EnvFiles, sorted: a client can send them and convert again.
	MissingFiles []string
}

// Secret is a secret variable's value. Value is "" when it couldn't be
// resolved: the user must set it.
type Secret struct {
	Service, Key, Value string
}

// Warning is something not mapped exactly. Service is the Dock service
// name, "" for the top level. Key is the Compose key it is about
// ("ports", "deploy.replicas"), or the variable's name. Message is a
// sentence saying what happens and, where possible, what to do.
type Warning struct {
	Service, Key, Message string
}

// Build is where a source service is deployed from: Context is the build
// context as written in the Compose file, Dockerfile the Dockerfile's path
// inside it ("Dockerfile" when the Compose file doesn't name one).
type Build struct {
	Service, Context, Dockerfile string
}

const environmentName = "production"

// Convert converts a Compose file. It fails only when the file can't be
// read as Compose (bad YAML, a wrong shape, no services); anything it can
// read but not map is a warning.
func Convert(in Input) (Result, error) {
	var f file
	if err := yaml.Unmarshal(in.Compose, &f); err != nil {
		return Result{}, fmt.Errorf("the Compose file can't be read: %w", err)
	}
	if len(f.Services) == 0 {
		return Result{}, errors.New("the Compose file has no services; add at least one under `services:`")
	}
	c := newConverter(in, nil)
	c.findSecrets(f.Services)
	c.convert(&f)
	masked := newConverter(in, c)
	masked.convert(&f)
	c.warnings = maskedWarnings(c.warnings, masked.warnings)
	return c.result(), nil
}

func (c *converter) convert(f *file) {
	c.topLevel(f)
	c.services = c.newServices(f.Services)
	for _, s := range c.services {
		c.convertService(s)
	}
	c.sharedVolumes()
	c.references()
}

type converter struct {
	in       Input
	project  string
	dotenv   map[string]string
	files    map[string]string
	services []*svc
	byName   map[string]*svc
	volumes  map[string]map[string]any
	warnings []warning

	missing []string

	given map[string]bool
	// made are the ones of given only made of a secret, like /srv/${TOKEN}.
	made map[string]bool

	// masks are what the secret values read as while converting for the
	// warnings, by value; nil while converting for the result.
	masks map[string]string
	// masked counts the values masked by the name of their variable.
	masked map[string]int
}

type warning struct {
	Warning
	format string
}

type svc struct {
	compose string
	name    string
	def     *service
	out     apitypes.ServiceExport
	vars    map[string]*variable

	mounts []string

	password string

	pg *pgCreds

	portVar *variable

	build *Build
}

// newConverter reads in's env files. With one that found the secrets, every
// secret value reads as its ${NAME} (see mask).
func newConverter(in Input, found *converter) *converter {
	c := &converter{in: in, dotenv: map[string]string{}, files: map[string]string{}, given: map[string]bool{}, made: map[string]bool{}}
	if found != nil {
		c.given, c.made, c.masks, c.masked = found.given, found.made, map[string]string{}, map[string]int{}
	}
	for p, content := range in.EnvFiles {
		c.files[path.Clean(p)] = content
	}
	if content, ok := c.files[".env"]; ok {
		lines, bad := parseEnvFile(content, nil, c.mask)
		for _, l := range lines {
			if !l.bare {
				c.dotenv[l.key] = l.value
			}
		}
		for _, n := range bad {
			c.warn(nil, ".env", "Line %d of .env isn't a KEY=VALUE variable, so it is skipped.", n)
		}
	}
	return c
}

func (c *converter) lookup(name string) (string, bool) {
	v, ok := c.dotenv[name]
	return v, ok
}

func (c *converter) interpolate(text string) (out string, missing []string) {
	return interpolateHiding(text, c.lookup, c.mask)
}

func (c *converter) warn(s *svc, key, format string, args ...any) {
	w := Warning{Key: key, Message: fmt.Sprintf(format, args...)}
	if s != nil {
		w.Service = s.name
	}
	c.warnings = append(c.warnings, warning{w, format})
}

func (c *converter) str(s *svc, key string, v scalar) string {
	out, missing := c.interpolate(v.text)
	c.warnMissing(s, key, v.text, missing)
	return out
}

func (c *converter) warnMissing(s *svc, key, text string, missing []string) {
	for _, name := range missing {
		c.warn(s, key, "%s uses ${%s}, which isn't set in .env, so it is empty here.%s Add it to the .env file next to the Compose file and import again.", key, name, requiredNote(text))
	}
}

func (c *converter) topLevel(f *file) {
	for _, k := range f.keys {
		switch {
		case k == "version", k == "name", k == "services", k == "volumes", strings.HasPrefix(k, "x-"):
		case k == "networks":
			c.warn(nil, k, "Dock gives every environment one network, and services reach each other by service name, so the networks section is ignored.")
			c.networks(f.Networks)
		case k == "secrets":
			for _, name := range slices.Sorted(maps.Keys(f.Secrets)) {
				c.warn(nil, "secrets."+name, "Compose secret %s%s isn't supported, so no file is mounted for it. Set its value as a secret variable with `dock env set -s <service> NAME=...` on each service that uses it.", name, secretSource(f.Secrets[name]))
			}
		case k == "configs":
			for _, name := range slices.Sorted(maps.Keys(f.Configs)) {
				c.warn(nil, "configs."+name, "Compose config %s%s isn't supported, so no file is mounted for it. Build the file into the image with COPY in a Dockerfile instead.", name, secretSource(f.Configs[name]))
			}
		case k == "include":
			c.warn(nil, k, "include isn't supported, so the Compose files it names aren't converted. Import each of them separately, or merge them into this file.")
		default:
			c.warn(nil, k, "%s isn't a Compose key Dock knows, so it is ignored. Check it for a typo.", k)
		}
	}
	c.project = c.in.Project
	if c.project == "" && f.Name.set {
		name := c.str(nil, "name", f.Name)
		if c.holdsOne(f.Name.text) {
			safe, _ := c.hideSecrets([]string{f.Name.text})
			name = showHidden(safe[0])
		}
		c.project = normalizeName(name, "app")
		if c.project != name {
			c.warn(nil, "name", "The Compose project %q is named %q in Dock: project names are 1-32 lowercase letters, digits or dashes.", name, c.project)
		}
	}
	if c.project == "" {
		c.project = "app"
	}
	c.volumes = f.Volumes
	for _, name := range slices.Sorted(maps.Keys(f.Volumes)) {
		c.topVolume(name, f.Volumes[name])
	}
}

func (c *converter) networks(defs map[string]map[string]any) {
	for _, name := range slices.Sorted(maps.Keys(defs)) {
		def := defs[name]
		if !isTrue(fmt.Sprint(def["external"])) {
			continue
		}
		resolved := ""
		if n, ok := def["name"]; ok && fmt.Sprint(n) != name {
			resolved = fmt.Sprintf(" (%v)", n)
		}
		c.warn(nil, "networks."+name, "Network %s%s is external in Compose: it is made outside this file, often by a reverse proxy. Dock services don't join outside networks: Dock routes HTTP to services through their domains, and services in other projects aren't reachable by name.", name, resolved)
	}
}

func secretSource(def map[string]any) string {
	switch {
	case def["file"] != nil:
		return fmt.Sprintf(" (the file %v)", def["file"])
	case def["environment"] != nil:
		return fmt.Sprintf(" (the variable %v)", def["environment"])
	case def["content"] != nil:
		return " (inline content)"
	case isTrue(fmt.Sprint(def["external"])):
		return " (external)"
	}
	return ""
}

func (c *converter) topVolume(name string, def map[string]any) {
	key := "volumes." + name
	for _, k := range slices.Sorted(maps.Keys(def)) {
		v := fmt.Sprint(def[k])
		switch {
		case k == "name", strings.HasPrefix(k, "x-"):
		case k == "external":
			if isTrue(v) {
				c.warn(nil, key, "Volume %s is external in Compose (it already exists on that host). Dock creates a new, empty volume; copy the data over if you need it.", name)
			}
		case k == "driver":
			if v != "local" {
				c.warn(nil, key, "Volume %s uses the %s driver, which isn't supported; Dock creates a local volume on the service's server.", name, v)
			}
		case k == "driver_opts":
			c.warn(nil, key, "The driver options of volume %s aren't applied; Dock creates a plain local volume on the service's server.", name)
		case k == "labels":
			c.warn(nil, key, "The labels of volume %s are ignored.", name)
		default:
			c.warn(nil, key, "%s isn't a volume key Dock knows, so it is ignored.", k)
		}
	}
}

func (c *converter) newServices(defs map[string]*service) []*svc {
	names := slices.Sorted(maps.Keys(defs))
	dock := assignNames(names, "service", reservedNames)
	c.byName = make(map[string]*svc, len(names))
	out := make([]*svc, 0, len(names))
	for _, n := range names {
		def := defs[n]
		if def == nil {
			def = &service{}
		}
		s := &svc{compose: n, name: dock[n], def: def, vars: map[string]*variable{}}
		s.out.Name = s.name
		if s.name != n {
			why := "service names are 1-32 lowercase letters, digits or dashes"
			if slices.Contains(reservedNames, normalizeName(n, "")) {
				why = "shared and org are reserved for references"
			}
			c.warn(s, "", "Compose service %q is named %q in Dock: %s. Other services' variables that name it are updated.", n, s.name, why)
		}
		c.byName[n] = s
		out = append(out, s)
	}
	return out
}

func (c *converter) service(composeName string) *svc { return c.byName[composeName] }

func (c *converter) sharedVolumes() {
	users := map[string][]string{}
	for _, s := range c.services {
		for _, v := range s.mounts {
			users[v] = append(users[v], s.name)
		}
	}
	for _, s := range c.services {
		for _, v := range s.mounts {
			others := slices.DeleteFunc(slices.Clone(users[v]), func(n string) bool { return n == s.name })
			if len(others) > 0 {
				c.warn(s, "volumes", "Volume %s is also mounted by %s in Compose. In Dock every service has its own volumes, so they don't share these files.", v, strings.Join(others, ", "))
			}
		}
	}
}

func (c *converter) result() Result {
	var r Result
	env := apitypes.EnvironmentExport{Name: environmentName, Kind: apitypes.KindProduction}
	for _, s := range c.services {
		for _, key := range slices.Sorted(maps.Keys(s.vars)) {
			v := s.vars[key]
			secret := !v.ref && (isSecretKey(key) || v.holdsSecret() || v.unresolved())
			if !secret {
				if s.out.Values == nil {
					s.out.Values = map[string]string{}
				}
				s.out.Values[key] = v.value
				continue
			}
			s.out.Variables = append(s.out.Variables, key)
			sec := Secret{Service: s.name, Key: key}
			if !v.unresolved() {
				sec.Value = v.value
			}
			r.Secrets = append(r.Secrets, sec)
		}
		env.Services = append(env.Services, s.out)
	}
	sorted.By(env.Services, func(a, b apitypes.ServiceExport) int { return cmp.Compare(a.Name, b.Name) })
	r.File = apitypes.ProjectExport{Version: apitypes.ExportVersion, Project: c.project, Environments: []apitypes.EnvironmentExport{env}}
	sorted.By(r.Secrets, func(a, b Secret) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), cmp.Compare(a.Key, b.Key))
	})
	for _, s := range c.services {
		if s.build != nil {
			r.Builds = append(r.Builds, *s.build)
		}
	}
	sorted.By(r.Builds, func(a, b Build) int { return cmp.Compare(a.Service, b.Service) })
	for _, w := range c.warnings {
		r.Warnings = append(r.Warnings, w.Warning)
	}
	r.MissingFiles = slices.Sorted(slices.Values(c.missing))
	sorted.StableBy(r.Warnings, func(a, b Warning) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), cmp.Compare(a.Key, b.Key))
	})
	return r
}
