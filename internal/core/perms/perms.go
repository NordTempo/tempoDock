// Package perms is the org's permission model (ADR 0080): a fixed list
// of permissions, built-in area roles that bundle them with levels, the
// groups every org starts with, and the kinds of environment a grant
// reaches. The Data panel's permissions decide data access like any other
// (ADR 0115). Core decides who holds what; this package names it.
package perms

import (
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Perm is one permission. Its value is an index into permTable and a bit
// in Set; names are the stable identifiers stored and shown.
type Perm uint8

// Level is where a permission applies: in an environment (granted at
// the org, a project or one environment, and decided per environment), on
// a whole project, or on the org.
type Level uint8

// Permission levels.
const (
	AtEnv Level = iota
	AtProject
	AtOrg
)

// Permissions. A new feature adds its own here and names it in its
// checks (actionPerms until checks take a Perm).
const (
	// Deploy
	EnvView Perm = iota
	ServiceOperate
	Deploy
	Run
	// Shell opens a shell in a service's running container (`dock
	// exec`, ADR 0111): admin on the environment today.
	Shell
	ConfigWrite
	EnvironmentsCreate
	ProjectsCreate
	// Variables and secrets
	VariablesRead
	VariablesWrite
	VariablesReadSecret
	// Logs, errors and traces
	LogsRead
	ErrorsManage
	// Data panel
	DataSchema
	DataRead
	DataPropose
	DataWrite
	DataSensitive
	DataApprove
	// Shared databases
	DatabasesManage
	// Domains
	DomainsRead
	DomainsWrite
	CertificatesManage
	// Analytics
	AnalyticsRead
	AnalyticsReplays
	AnalyticsWrite
	AnalyticsManage
	// Status pages
	StatusPagesRead
	StatusPagesPost
	StatusPagesManage
	// Alerts and Inbox
	AlertsRead
	AlertsResolve
	AlertsManage
	UptimeManage
	RequestsRead
	Approve
	// Projects
	ProjectManage
	EnvManage
	// Org settings
	OrgSettings
	ConnectionsManage
	OrgVariables
	// Members and access
	MembersRead
	MembersManage
	RolesManage
	AgentsManage
	// Usage, Activity
	UsageRead
	ActivityRead

	Count
)

type permInfo struct {
	name  string
	level Level

	secret bool

	read bool
}

var permTable = [Count]permInfo{
	EnvView:             {"env.view", AtEnv, false, true},
	ServiceOperate:      {"service.operate", AtEnv, false, false},
	Deploy:              {"deploy", AtEnv, true, false},
	Run:                 {"run", AtEnv, true, false},
	Shell:               {"shell", AtEnv, true, false},
	ConfigWrite:         {"config.write", AtEnv, false, false},
	EnvironmentsCreate:  {"environments.create", AtProject, false, false},
	ProjectsCreate:      {"projects.create", AtOrg, false, false},
	VariablesRead:       {"variables.read", AtEnv, false, true},
	VariablesWrite:      {"variables.write", AtEnv, false, false},
	VariablesReadSecret: {"variables.read_secret", AtEnv, true, false},
	LogsRead:            {"logs.read", AtEnv, false, true},
	ErrorsManage:        {"errors.manage", AtEnv, false, false},
	DataSchema:          {"data.schema", AtEnv, false, true},
	DataRead:            {"data.read", AtEnv, false, true},
	DataPropose:         {"data.propose", AtEnv, false, false},
	DataWrite:           {"data.write", AtEnv, false, false},
	DataSensitive:       {"data.sensitive", AtEnv, true, false},
	DataApprove:         {"data.approve", AtEnv, false, false},
	// Making one and connecting projects to it reaches past any project.
	DatabasesManage: {"databases.manage", AtOrg, false, false},
	DomainsRead:     {"domains.read", AtEnv, false, true},
	DomainsWrite:    {"domains.write", AtEnv, false, false},
	// An uploaded certificate serves every project's domains it covers
	// (ADR 0112), so managing them takes the whole org.
	CertificatesManage: {"certificates.manage", AtOrg, false, false},
	AnalyticsRead:      {"analytics.read", AtEnv, false, true},

	AnalyticsReplays:  {"analytics.replays", AtEnv, false, true},
	AnalyticsWrite:    {"analytics.write", AtEnv, false, false},
	AnalyticsManage:   {"analytics.manage", AtOrg, false, false},
	StatusPagesRead:   {"status_pages.read", AtEnv, false, true},
	StatusPagesPost:   {"status_pages.post", AtEnv, false, false},
	StatusPagesManage: {"status_pages.manage", AtOrg, false, false},
	AlertsRead:        {"alerts.read", AtEnv, false, true},
	AlertsResolve:     {"alerts.resolve", AtEnv, false, false},
	AlertsManage:      {"alerts.manage", AtOrg, false, false},
	UptimeManage:      {"uptime.manage", AtEnv, false, false},
	RequestsRead:      {"requests.read", AtEnv, false, true},
	Approve:           {"approve", AtEnv, false, false},
	ProjectManage:     {"project.manage", AtProject, false, false},
	EnvManage:         {"env.manage", AtEnv, false, false},
	OrgSettings:       {"org.settings", AtOrg, false, false},
	ConnectionsManage: {"connections.manage", AtOrg, false, false},
	OrgVariables:      {"org.variables", AtOrg, false, false},
	MembersRead:       {"members.read", AtOrg, false, true},
	MembersManage:     {"members.manage", AtOrg, false, false},
	RolesManage:       {"roles.manage", AtOrg, false, false},
	AgentsManage:      {"agents.manage", AtOrg, false, false},
	UsageRead:         {"usage.read", AtOrg, false, true},
	ActivityRead:      {"activity.read", AtEnv, false, true},
}

// String is the permission's name.
func (p Perm) String() string { return permTable[p].name }

// Level is where p applies.
func (p Perm) Level() Level { return permTable[p].level }

// Read reports whether p only reads.
func (p Perm) Read() bool { return permTable[p].read }

var byName = func() map[string]Perm {
	m := make(map[string]Perm, Count)
	for p := range Count {
		m[p.String()] = p
	}
	return m
}()

// ByName returns the permission with the stored name, like "deploy".
func ByName(name string) (Perm, bool) {
	p, ok := byName[name]
	return p, ok
}

// Set is a set of permissions.
type Set uint64

// Of returns the set holding ps.
func Of(ps ...Perm) Set {
	var s Set
	for _, p := range ps {
		s |= 1 << p
	}
	return s
}

// Has reports whether s holds p.
func (s Set) Has(p Perm) bool { return s&(1<<p) != 0 }

// First returns the lowest permission in s, 0 for an empty set.
func (s Set) First() Perm {
	for p := range Count {
		if s.Has(p) {
			return p
		}
	}
	return 0
}

// All holds every permission: Full access.
const All = Set(1<<Count - 1)

// Area is a built-in building block (ADR 0080): one area of Dock, with
// levels that each add to the one before.
type Area struct {
	Key, Name string
	Levels    []AreaLevel
}

// AreaLevel is one level of an Area: its name ("" for an area with one
// level) and what it adds to the levels below it.
type AreaLevel struct {
	Name string
	Adds Set
}

// OnOrg reports whether a is an org role: its first permission applies
// to the whole org (Members, Org settings), not per environment.
func (a Area) OnOrg() bool { return a.Levels[0].Adds.First().Level() == AtOrg }

// Areas lists the built-in roles, the same in every org.
var Areas = []Area{
	{"deploy", "Deploy", []AreaLevel{
		{"view", Of(EnvView)},
		{"operate", Of(ServiceOperate)},
		{"edit", Of(Deploy, Run, ConfigWrite, EnvironmentsCreate, ProjectsCreate)},

		{"shell", Of(Shell)},
	}},
	{"variables", "Variables and secrets", []AreaLevel{
		{"view", Of(VariablesRead)},
		{"edit", Of(VariablesWrite)},
		{"reveal", Of(VariablesReadSecret)},
	}},
	{"logs", "Logs, errors and traces", []AreaLevel{
		{"view", Of(LogsRead)},
		{"edit", Of(ErrorsManage)},
	}},
	{"data", "Data panel", []AreaLevel{
		{"schema", Of(DataSchema)},
		{"read", Of(DataRead)},
		{"propose", Of(DataPropose)},
		{"write", Of(DataWrite)},
		{"full", Of(DataSensitive)},
	}},

	{"sensitive", "Sensitive columns", []AreaLevel{{"", Of(DataSensitive)}}},
	{"databases", "Shared databases", []AreaLevel{{"edit", Of(DatabasesManage)}}},
	{"domains", "Domains", []AreaLevel{
		{"view", Of(DomainsRead)},
		{"edit", Of(DomainsWrite, CertificatesManage)},
	}},
	{"analytics", "Analytics", []AreaLevel{
		{"view", Of(AnalyticsRead, AnalyticsReplays)},
		{"edit", Of(AnalyticsWrite)},
	}},
	{"status_pages", "Status pages", []AreaLevel{
		{"view", Of(StatusPagesRead)},
		{"post", Of(StatusPagesPost)},
		{"edit", Of(StatusPagesManage)},
	}},
	{"alerts", "Alerts and Inbox", []AreaLevel{
		{"view", Of(AlertsRead, RequestsRead)},
		{"resolve", Of(AlertsResolve)},
		{"edit", Of(AlertsManage, UptimeManage)},
	}},
	{"projects", "Projects", []AreaLevel{
		{"edit", Of(ProjectManage, EnvManage)},
	}},
	{"org_settings", "Org settings", []AreaLevel{
		{"edit", Of(OrgSettings, ConnectionsManage, OrgVariables, AnalyticsManage)},
	}},
	{"members", "Members and access", []AreaLevel{
		{"view", Of(MembersRead)},
		{"edit", Of(MembersManage, RolesManage, AgentsManage)},
	}},
	{"usage", "Usage and billing", []AreaLevel{{"view", Of(UsageRead)}}},
	{"activity", "Activity", []AreaLevel{{"view", Of(ActivityRead)}}},
	{"approver", "Approver", []AreaLevel{{"", Of(Approve, DataApprove)}}},
	{"full", "Full access", []AreaLevel{{"", All}}},
}

func builtin(key, level string) (Set, bool) {
	for _, r := range Areas {
		if r.Key != key {
			continue
		}
		var s Set
		for _, l := range r.Levels {
			s |= l.Adds
			if l.Name == level {
				return s, true
			}
		}
	}
	return 0, false
}

func mustRole(key, level string) Set {
	s, ok := builtin(key, level)
	if !ok {
		panic("no built-in role " + key + ":" + level)
	}
	return s
}

// Seeded groups (ADR 0080): what Admins, Developers and Viewers hold
// outside the Data panel, which Developers hold outside production only
// (SeededGroup.Data). Developers and Viewers are exactly the deploy and
// read roles; the shadow and its tests hold them to that.
var (
	SeedAdmins  = mustRole("full", "")
	SeedViewers = mustRole("deploy", "view") | mustRole("variables", "view") | mustRole("logs", "view") |
		mustRole("domains", "view") | mustRole("status_pages", "view") | mustRole("alerts", "view") |
		mustRole("analytics", "view") | mustRole("activity", "view")
	SeedDevelopers = SeedViewers | mustRole("deploy", "edit") | mustRole("variables", "edit") |
		mustRole("domains", "edit") | mustRole("alerts", "resolve") | mustRole("logs", "edit") |
		mustRole("analytics", "edit") | mustRole("status_pages", "post")
)

// Data holds the Data panel's permissions.
const Data = Set(1<<DataSchema | 1<<DataRead | 1<<DataPropose | 1<<DataWrite |
	1<<DataSensitive | 1<<DataApprove)

// Role returns what a built-in role named like "deploy:edit" or "full"
// holds.
func Role(role string) (Set, bool) {
	key, level, _ := strings.Cut(role, ":")
	return builtin(key, level)
}

// Parts returns what an org's own role holds from its stored parts:
// built-in roles and single permissions, space-separated. A part Dock no
// longer knows gives nothing.
func Parts(parts string) Set {
	var s Set
	for part := range strings.FieldsSeq(parts) {
		if p, ok := Role(part); ok {
			s |= p
		} else if p, ok := byName[part]; ok {
			s |= 1 << p
		}
	}
	return s
}

// OfGrant returns what a grant holds: its own role's parts when it has
// them, else its built-in role.
func OfGrant(role string, parts *string) (Set, bool) {
	if parts != nil {
		return Parts(*parts), true
	}
	return Role(role)
}

// SeededGroup is one of the groups every org starts with.
type SeededGroup struct {
	Key, Name string

	// Role is the member role that puts a person in it, "" for none.
	Role  apitypes.Scope
	Roles []string
	// Data is the Data panel role it holds outside production (other
	// environments and previews), "" for none (ADR 0115).
	Data string
}

// SeedDataKinds is where a seeded group's Data role reaches.
const SeedDataKinds = int64(Other | Previews)

// SeededGroups are the groups every org starts with. A person's role
// (`dock org member role`, an invite's role) puts them in Admins,
// Developers or Viewers.
var SeededGroups = []SeededGroup{
	{"admins", "Admins", apitypes.ScopeAdmin, []string{"full"}, ""},
	{"developers", "Developers", apitypes.ScopeDeploy, []string{
		"deploy:edit", "variables:edit", "logs:edit", "domains:edit", "status_pages:post", "alerts:resolve", "analytics:edit", "activity:view",
	}, "data:read"},
	{"viewers", "Viewers", apitypes.ScopeRead, []string{
		"deploy:view", "variables:view", "logs:view", "domains:view", "status_pages:view", "alerts:view", "analytics:view", "activity:view",
	}, ""},
	{"approvers", "Approvers", "", []string{"approver"}, ""},
}

// SeedGroup returns what the seeded group key holds through its roles.
func SeedGroup(key string) Set {
	for _, g := range SeededGroups {
		if g.Key != key {
			continue
		}
		var s Set
		for _, r := range g.Roles {
			p, ok := Role(r)
			if !ok {
				panic("seeded group " + key + ": no built-in role " + r)
			}
			s |= p
		}
		return s
	}
	panic("no seeded group " + key)
}

// OfScope returns what a scope's seeded group holds outside the Data
// panel: what a token of that scope may do.
func OfScope(s apitypes.Scope) Set {
	switch s {
	case apitypes.ScopeAdmin:
		return SeedAdmins &^ Data
	case apitypes.ScopeDeploy:
		return SeedDevelopers &^ Data
	case apitypes.ScopeRead:
		return SeedViewers &^ Data
	}
	return 0
}

// The kinds of environment a grant reaches, as bits.
const (
	Production uint8 = 1
	Other      uint8 = 2
	Previews   uint8 = 4
	AllKinds         = int64(Production | Other | Previews)
)

// EnvKind returns e's kind bit.
func EnvKind(e store.Environment) uint8 {
	switch {
	case e.Preview:
		return Previews
	case e.Kind == string(apitypes.KindProduction):
		return Production
	}
	return Other
}

// KindNames names the kinds in k, nil for all of them.
func KindNames(k uint8) []string {
	if k == uint8(AllKinds) {
		return nil
	}
	var out []string
	for _, x := range []struct {
		bit  uint8
		name string
	}{{Production, "production"}, {Other, "other"}, {Previews, "previews"}} {
		if k&x.bit != 0 {
			out = append(out, x.name)
		}
	}
	return out
}

// KindBits reads kind names back into bits, all of them for none.
func KindBits(names []string) (int64, error) {
	if len(names) == 0 {
		return AllKinds, nil
	}
	var k uint8
	for _, n := range names {
		switch n {
		case "production":
			k |= Production
		case "other", "non_production":
			k |= Other
		case "previews":
			k |= Previews
		default:
			return 0, datapanel.Errorf(apitypes.CodeValidation, "environment kind %q isn't one; use production, other or previews", n)
		}
	}
	return int64(k), nil
}
