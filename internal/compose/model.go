package compose

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

type scalar struct {
	text string
	set  bool
}

// UnmarshalYAML keeps the scalar's text and refuses lists and maps.
func (s *scalar) UnmarshalYAML(unmarshal func(any) error) error {
	var v any
	if err := unmarshal(&v); err != nil {
		return err
	}
	switch v.(type) {
	case []any, map[string]any:
		return fmt.Errorf("expected a single value, not a list or map")
	}
	s.set = true
	return unmarshal(&s.text)
}

func keysOf(unmarshal func(any) error, out any) ([]string, error) {
	var m map[string]any
	if err := unmarshal(&m); err != nil {
		return nil, err
	}
	if err := unmarshal(out); err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(m)), nil
}

type file struct {
	keys     []string
	Name     scalar                    `yaml:"name"`
	Services map[string]*service       `yaml:"services"`
	Volumes  map[string]map[string]any `yaml:"volumes"`
	Networks map[string]map[string]any `yaml:"networks"`

	Secrets map[string]map[string]any `yaml:"secrets"`
	Configs map[string]map[string]any `yaml:"configs"`
}

// UnmarshalYAML records the top-level keys.
func (f *file) UnmarshalYAML(unmarshal func(any) error) error {
	type plain file
	keys, err := keysOf(unmarshal, (*plain)(f))
	f.keys = keys
	return err
}

type service struct {
	keys        []string
	Image       scalar       `yaml:"image"`
	Build       *build       `yaml:"build"`
	Environment environment  `yaml:"environment"`
	EnvFile     envFiles     `yaml:"env_file"`
	Ports       []port       `yaml:"ports"`
	Expose      []scalar     `yaml:"expose"`
	Volumes     []mount      `yaml:"volumes"`
	DependsOn   dependsOn    `yaml:"depends_on"`
	Healthcheck *healthcheck `yaml:"healthcheck"`
	Command     command      `yaml:"command"`
	Entrypoint  command      `yaml:"entrypoint"`
	MemLimit    scalar       `yaml:"mem_limit"`
	CPUs        scalar       `yaml:"cpus"`
	Deploy      *deploy      `yaml:"deploy"`
	Restart     scalar       `yaml:"restart"`
	NetworkMode scalar       `yaml:"network_mode"`

	Labels any `yaml:"labels"`

	Secrets  []any    `yaml:"secrets"`
	Configs  []any    `yaml:"configs"`
	Profiles []string `yaml:"profiles"`
	Extends  any      `yaml:"extends"`
}

// UnmarshalYAML records the service's keys.
func (s *service) UnmarshalYAML(unmarshal func(any) error) error {
	type plain service
	keys, err := keysOf(unmarshal, (*plain)(s))
	s.keys = keys
	return err
}

type build struct {
	keys       []string
	Context    scalar `yaml:"context"`
	Dockerfile scalar `yaml:"dockerfile"`
}

// UnmarshalYAML reads `build: ./dir` and `build: {context: ...}`.
func (b *build) UnmarshalYAML(unmarshal func(any) error) error {
	var v any
	if err := unmarshal(&v); err != nil {
		return err
	}
	if _, ok := v.(map[string]any); !ok {
		return unmarshal(&b.Context)
	}
	type plain build
	keys, err := keysOf(unmarshal, (*plain)(b))
	b.keys = keys
	return err
}

type envEntry struct {
	key   string
	value scalar
}

type environment []envEntry

// UnmarshalYAML reads both forms. Map entries come out sorted by key.
func (e *environment) UnmarshalYAML(unmarshal func(any) error) error {
	var v any
	if err := unmarshal(&v); err != nil {
		return err
	}
	if _, ok := v.([]any); ok {
		var list []scalar
		if err := unmarshal(&list); err != nil {
			return err
		}
		for _, item := range list {
			key, value, ok := strings.Cut(item.text, "=")
			*e = append(*e, envEntry{key: key, value: scalar{text: value, set: ok}})
		}
		return nil
	}
	var m map[string]scalar
	if err := unmarshal(&m); err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		*e = append(*e, envEntry{key: k, value: m[k]})
	}
	return nil
}

type envFileRef struct {
	path     scalar
	optional bool
}

type envFiles []envFileRef

// UnmarshalYAML reads every form.
func (e *envFiles) UnmarshalYAML(unmarshal func(any) error) error {
	var v any
	if err := unmarshal(&v); err != nil {
		return err
	}
	if _, ok := v.([]any); !ok {
		var s scalar
		if err := unmarshal(&s); err != nil {
			return err
		}
		*e = envFiles{{path: s}}
		return nil
	}
	var list []envFileItem
	if err := unmarshal(&list); err != nil {
		return err
	}
	for _, item := range list {
		*e = append(*e, envFileRef(item))
	}
	return nil
}

type envFileItem envFileRef

// UnmarshalYAML reads a path or a {path, required} map.
func (e *envFileItem) UnmarshalYAML(unmarshal func(any) error) error {
	var v any
	if err := unmarshal(&v); err != nil {
		return err
	}
	if _, ok := v.(map[string]any); !ok {
		return unmarshal(&e.path)
	}
	var long struct {
		Path     scalar `yaml:"path"`
		Required scalar `yaml:"required"`
	}
	if err := unmarshal(&long); err != nil {
		return err
	}
	e.path = long.Path
	e.optional = long.Required.set && isFalse(long.Required.text)
	return nil
}

type port struct {
	short scalar
	long  *portLong
}

type portLong struct {
	keys      []string
	Target    scalar `yaml:"target"`
	Published scalar `yaml:"published"`
	Protocol  scalar `yaml:"protocol"`
	HostIP    scalar `yaml:"host_ip"`
}

// UnmarshalYAML reads both forms.
func (p *port) UnmarshalYAML(unmarshal func(any) error) error {
	var v any
	if err := unmarshal(&v); err != nil {
		return err
	}
	if _, ok := v.(map[string]any); !ok {
		return unmarshal(&p.short)
	}
	p.long = &portLong{}
	type plain portLong
	keys, err := keysOf(unmarshal, (*plain)(p.long))
	p.long.keys = keys
	return err
}

type mount struct {
	short scalar
	long  *mountLong
}

type mountLong struct {
	keys     []string
	Type     scalar `yaml:"type"`
	Source   scalar `yaml:"source"`
	Target   scalar `yaml:"target"`
	ReadOnly scalar `yaml:"read_only"`
}

// UnmarshalYAML reads both forms.
func (m *mount) UnmarshalYAML(unmarshal func(any) error) error {
	var v any
	if err := unmarshal(&v); err != nil {
		return err
	}
	if _, ok := v.(map[string]any); !ok {
		return unmarshal(&m.short)
	}
	m.long = &mountLong{}
	type plain mountLong
	keys, err := keysOf(unmarshal, (*plain)(m.long))
	m.long.keys = keys
	return err
}

type dependency struct {
	service   string
	condition string
}

type dependsOn []dependency

// UnmarshalYAML reads both forms. Map entries come out sorted by name.
func (d *dependsOn) UnmarshalYAML(unmarshal func(any) error) error {
	var v any
	if err := unmarshal(&v); err != nil {
		return err
	}
	if _, ok := v.([]any); ok {
		var list []scalar
		if err := unmarshal(&list); err != nil {
			return err
		}
		for _, s := range list {
			*d = append(*d, dependency{service: s.text})
		}
		return nil
	}
	var m map[string]*struct {
		Condition scalar `yaml:"condition"`
	}
	if err := unmarshal(&m); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(m)) {
		dep := dependency{service: name}
		if m[name] != nil {
			dep.condition = m[name].Condition.text
		}
		*d = append(*d, dep)
	}
	return nil
}

type healthcheck struct {
	keys        []string
	Test        command `yaml:"test"`
	Interval    scalar  `yaml:"interval"`
	Retries     scalar  `yaml:"retries"`
	StartPeriod scalar  `yaml:"start_period"`
	Disable     scalar  `yaml:"disable"`
}

// UnmarshalYAML records the health check's keys.
func (h *healthcheck) UnmarshalYAML(unmarshal func(any) error) error {
	type plain healthcheck
	keys, err := keysOf(unmarshal, (*plain)(h))
	h.keys = keys
	return err
}

type command struct {
	set    bool
	isList bool
	text   string
	list   []string
}

// texts is the command as written: its words, or its one text.
func (c command) texts() []string {
	switch {
	case !c.set:
		return nil
	case c.isList:
		return slices.Clone(c.list)
	}
	return []string{c.text}
}

// UnmarshalYAML reads both forms.
func (c *command) UnmarshalYAML(unmarshal func(any) error) error {
	var v any
	if err := unmarshal(&v); err != nil {
		return err
	}
	c.set = true
	if _, ok := v.([]any); ok {
		var list []scalar
		if err := unmarshal(&list); err != nil {
			return err
		}
		c.isList = true
		for _, s := range list {
			c.list = append(c.list, s.text)
		}
		return nil
	}
	var s scalar
	if err := unmarshal(&s); err != nil {
		return err
	}
	c.text = s.text
	return nil
}

type deploy struct {
	keys      []string
	Replicas  scalar     `yaml:"replicas"`
	Mode      scalar     `yaml:"mode"`
	Resources *resources `yaml:"resources"`
}

// UnmarshalYAML records the section's keys.
func (d *deploy) UnmarshalYAML(unmarshal func(any) error) error {
	type plain deploy
	keys, err := keysOf(unmarshal, (*plain)(d))
	d.keys = keys
	return err
}

type resources struct {
	keys         []string
	Limits       *limits `yaml:"limits"`
	Reservations *limits `yaml:"reservations"`
}

// UnmarshalYAML records the section's keys.
func (r *resources) UnmarshalYAML(unmarshal func(any) error) error {
	type plain resources
	keys, err := keysOf(unmarshal, (*plain)(r))
	r.keys = keys
	return err
}

type limits struct {
	keys    []string
	Memory  scalar `yaml:"memory"`
	CPUs    scalar `yaml:"cpus"`
	Devices []any  `yaml:"devices"`
}

// UnmarshalYAML records the section's keys.
func (l *limits) UnmarshalYAML(unmarshal func(any) error) error {
	type plain limits
	keys, err := keysOf(unmarshal, (*plain)(l))
	l.keys = keys
	return err
}

func isFalse(s string) bool {
	switch strings.ToLower(s) {
	case "false", "no", "off", "n":
		return true
	}
	return false
}

func isTrue(s string) bool {
	switch strings.ToLower(s) {
	case "true", "yes", "on", "y":
		return true
	}
	return false
}

func labelsOf(v any) map[string]string {
	out := map[string]string{}
	switch l := v.(type) {
	case []any:
		for _, e := range l {
			k, val, _ := strings.Cut(fmt.Sprint(e), "=")
			out[k] = val
		}
	case map[string]any:
		for k, val := range l {
			out[fmt.Sprint(k)] = fmt.Sprint(val)
		}
	}
	return out
}

func sourceOf(v any) string {
	if m, ok := v.(map[string]any); ok {
		return fmt.Sprint(m["source"])
	}
	return fmt.Sprint(v)
}
