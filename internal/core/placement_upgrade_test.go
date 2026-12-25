package core

import (
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// before is an install from before organizations' lists replaced the
// servers' switches and the projects' placements. IDs are index + 1.
type before struct {
	servers  []beforeServer
	runs     map[string][]int64 // "org/name": the servers named for it, nil for any
	projects []beforeProject
}

type beforeServer struct {
	prod, nonProd, disabled, online bool
	full                            bool    // less than a fifth of its memory is free
	orgs                            []int64 // nil: every one
}

type beforeProject struct {
	org        int64
	kind       apitypes.ProjectKind
	envs       []beforeEnv
	placements map[apitypes.EnvironmentKind]beforePlacement
}

type beforeEnv struct {
	name   string
	kind   apitypes.EnvironmentKind
	server int64
}

type beforePlacement struct {
	server int64
	pinned bool
}

var upgradeNames = []string{"production", "staging", "live", previewsName}

func randomBefore(rng *rand.Rand) before {
	chance := func(percent int) bool { return rng.IntN(100) < percent }
	w := before{runs: map[string][]int64{}}
	for i := range 1 + rng.IntN(4) {
		s := beforeServer{prod: chance(60), nonProd: chance(60), disabled: chance(25), online: i == 0 || chance(85), full: chance(25)}
		if chance(35) {
			s.orgs = [][]int64{{}, {1}, {2}}[rng.IntN(3)]
		}
		w.servers = append(w.servers, s)
	}
	server := func() int64 { return 1 + rng.Int64N(int64(len(w.servers))) }
	for org := range int64(2) {
		for _, name := range upgradeNames {
			if chance(65) {
				continue
			}
			on := []int64{}
			for id := range w.servers {
				if chance(50) {
					on = append(on, int64(id)+1)
				}
			}
			w.runs[fmt.Sprintf("%d/%s", org+1, name)] = on
		}
	}
	for range 5 {
		p := beforeProject{org: 1 + rng.Int64N(2), kind: apitypes.ProjectPlain, placements: map[apitypes.EnvironmentKind]beforePlacement{}}
		for _, name := range upgradeNames {
			if chance(50) {
				continue
			}
			e := beforeEnv{name: name, kind: defaultKind(name), server: server()}
			if name == "live" && p.org == 1 {
				e.kind = apitypes.KindProduction
			}
			p.envs = append(p.envs, e)
			if chance(70) {
				p.placements[e.kind] = beforePlacement{server: e.server, pinned: chance(20)}
			}
		}
		if chance(30) {
			p.kind = apitypes.ProjectDatabase
		}
		if chance(20) {
			p.placements[apitypes.KindNonProduction] = beforePlacement{server: server(), pinned: chance(50)}
		}
		w.projects = append(w.projects, p)
	}
	return w
}

func (w before) mayUse(org, server int64) bool {
	s := w.servers[server-1]
	return s.orgs == nil || slices.Contains(s.orgs, org)
}

func (w before) kindOf(org int64, name string) apitypes.EnvironmentKind {
	for _, p := range w.projects {
		if p.org == org && slices.ContainsFunc(p.envs, func(e beforeEnv) bool { return e.name == name && e.kind == apitypes.KindProduction }) {
			return apitypes.KindProduction
		}
	}
	return defaultKind(name)
}

// place is where the old rules put a project's next environment of this
// name (0: refused), and every server they could have picked from.
func (w before) place(p beforeProject, name string) (int64, []int64) {
	kind := w.kindOf(p.org, name)
	named, isNamed := w.runs[fmt.Sprintf("%d/%s", p.org, name)]
	var open, room []int64 // the best, the one with the most memory, first
	for i := len(w.servers); i > 0; i-- {
		s := w.servers[i-1]
		takes := kind == apitypes.KindProduction && s.prod || kind != apitypes.KindProduction && s.nonProd
		if takes && !s.disabled && s.online && w.mayUse(p.org, int64(i)) && (!isNamed || slices.Contains(named, int64(i))) {
			open = append(open, int64(i))
			if !s.full {
				room = append(room, int64(i))
			}
		}
	}
	own, placed := p.placements[kind]
	placed = placed && w.mayUse(p.org, own.server)
	if placed && !own.pinned && !isNamed && w.servers[own.server-1].full && len(room) > 0 {
		return room[0], open
	}
	if placed && (own.pinned || !isNamed) {
		return own.server, open
	}
	if isNamed {
		for _, near := range []func(beforeEnv) bool{
			func(e beforeEnv) bool { return e.kind == kind },
			func(beforeEnv) bool { return true },
		} {
			for _, id := range room {
				if slices.ContainsFunc(p.envs, func(e beforeEnv) bool { return e.server == id && near(e) }) {
					return id, open
				}
			}
		}
	}
	switch {
	case len(room) > 0:
		return room[0], open
	case len(open) > 0:
		return open[0], open
	}
	return 0, nil
}

func (w before) rows() []string {
	rows := []string{`INSERT INTO orgs (id, slug, name) VALUES (1, 'one', 'One'), (2, 'two', 'Two')`}
	add := func(format string, args ...any) { rows = append(rows, fmt.Sprintf(format, args...)) }
	bit := map[bool]int{true: 1}
	for i, s := range w.servers {
		id := i + 1
		add(`INSERT INTO servers (id, name, local, memory_bytes, accepts_production, accepts_non_production, disabled_for_placement, all_orgs)
			VALUES (%d, 's%d', %d, %d, %d, %d, %d, %d)`, id, id, bit[i == 0], int64(id)*gib, bit[s.prod], bit[s.nonProd], bit[s.disabled], bit[s.orgs == nil])
		for _, org := range s.orgs {
			add(`INSERT INTO server_orgs (server_id, org_id) VALUES (%d, %d)`, id, org)
		}
	}
	for org := 1; org <= 2; org++ {
		for _, name := range upgradeNames {
			on, named := w.runs[fmt.Sprintf("%d/%s", org, name)]
			add(`INSERT INTO org_environments (org_id, name, any_server) VALUES (%d, '%s', %d)`, org, name, bit[!named])
			for _, id := range on {
				add(`INSERT INTO org_environment_servers (org_id, name, server_id) VALUES (%d, '%s', %d)`, org, name, id)
			}
		}
	}
	// What fills servers belongs to an organization of its own.
	add(`INSERT INTO orgs (id, slug, name) VALUES (3, 'three', 'Three')`)
	add(`INSERT INTO projects (id, org_id, name) VALUES (100, 3, 'filler')`)
	for i, s := range w.servers {
		if s.full {
			add(`INSERT INTO environments (id, project_id, name, kind, server_id) VALUES (%d, 100, 'on-%d', 'non_production', %d)`, 1000+i, i+1, i+1)
			add(`INSERT INTO services (environment_id, name, memory_mb, created_at) VALUES (%d, 'web', %d, strftime('%%Y-%%m-%%d %%H:%%M:%%S', 'now'))`, 1000+i, (i+1)*1024*7/8)
		}
	}
	for i, p := range w.projects {
		add(`INSERT INTO projects (id, org_id, name, kind) VALUES (%d, %d, 'p%d', '%s')`, i+1, p.org, i+1, p.kind)
		for _, e := range p.envs {
			add(`INSERT INTO environments (project_id, name, kind, server_id, preview) VALUES (%d, '%s', '%s', %d, %d)`, i+1, e.name, e.kind, e.server, bit[e.name == previewsName])
		}
		for kind, pl := range p.placements {
			add(`INSERT INTO project_placements (project_id, kind, server_id, pinned) VALUES (%d, '%s', %d, %d)`, i+1, kind, pl.server, bit[pl.pinned])
		}
	}
	return rows
}

// databaseBefore is a database as the last version before the migration
// with this suffix made it.
func databaseBefore(t *testing.T, suffix string) []byte {
	t.Helper()
	files, err := filepath.Glob("../store/migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	path := filepath.Join(t.TempDir(), "before.db")
	execAll(t, path, func(yield func(string) bool) {
		version := 0
		for _, f := range files {
			if strings.HasSuffix(f, suffix) {
				yield("PRAGMA user_version = " + strconv.Itoa(version))
				return
			}
			body, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if !yield(string(body)) {
				return
			}
			num, _, _ := strings.Cut(filepath.Base(f), "_")
			version, _ = strconv.Atoi(num)
		}
		t.Fatalf("no migration %s", suffix)
	})
	db, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func execAll(t *testing.T, path string, statements func(yield func(string) bool)) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=synchronous(off)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	for stmt := range statements {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
}

// After the update a project's next environment lands where it would have
// before, for any mix of switches, pins, placements, named lists and
// servers limited to some organizations or full. Three things may differ,
// always within the servers the old rules allowed: a project with nothing
// of the kind yet goes near what it runs, so does one whose usual server
// is full (or to the least full, when all are), and one whose usual
// server is offline goes to another, or is refused when there is none.
func TestUpgradeKeepsWhereEnvironmentsLand(t *testing.T) {
	t.Parallel()
	template := databaseBefore(t, "_environments_replace_server_switches.sql")
	var kept atomic.Int64
	t.Run("installs", func(t *testing.T) {
		for seed := range uint64(120) {
			t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
				t.Parallel()
				path := filepath.Join(t.TempDir(), "p.db")
				if err := os.WriteFile(path, template, 0o600); err != nil {
					t.Fatal(err)
				}
				kept.Add(checkUpgrade(t, path, randomBefore(rand.New(rand.NewPCG(seed, 1)))))
			})
		}
	})
	if kept.Load() == 0 {
		t.Error("no project needed to keep a server: the installs are too simple")
	}
}

// checkUpgrade updates the install w in the database at path, compares
// where environments land, and returns how many names projects keep on a
// server.
func checkUpgrade(t *testing.T, path string, w before) (kept int64) {
	execAll(t, path, slices.Values(w.rows()))
	st, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	nodes := newFakeNodes()
	for i, s := range w.servers[1:] {
		nodes.add(int64(i)+2, fake.New(), remote.Hello{Protocol: remote.Protocol})
		nodes.setOffline(int64(i)+2, !s.online)
	}
	c := &Core{store: st, localID: 1, rt: fake.New(), nodes: nodes}
	week, err := c.week.read(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range w.projects {
		project, err := st.GetProject(t.Context(), int64(i)+1)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range upgradeNames {
			kind := w.kindOf(p.org, name)
			got, err := c.placeEnvironment(t.Context(), st.Queries, week, project, newEnv{name: name, kind: kind, preview: name == previewsName})
			want, allowed := w.place(p, name)
			own, placed := p.placements[kind]
			placed = placed && w.mayUse(p.org, own.server)
			_, named := w.runs[fmt.Sprintf("%d/%s", p.org, name)]
			ok := got == want
			switch {
			case ok || named:
			case placed && !w.servers[own.server-1].online:
				ok = got == 0 || slices.Contains(allowed, got)
			case placed && w.servers[own.server-1].full:
				ok = slices.Contains(allowed, got) && (slices.ContainsFunc(p.envs, func(e beforeEnv) bool { return e.server == got }) ||
					!slices.ContainsFunc(allowed, func(id int64) bool { return !w.servers[id-1].full }))
			case !placed && len(p.envs) > 0:
				ok = slices.Contains(allowed, got)
			}
			if !ok {
				t.Errorf("project %d's next %s lands on %d (%v), before the update on %d of %v\n%+v", i+1, name, got, err, want, allowed, w)
			}
		}
		rows, err := st.ListProjectEnvironmentServers(t.Context(), project.ID)
		if err != nil {
			t.Fatal(err)
		}
		kept += int64(len(rows))
	}
	return kept
}
