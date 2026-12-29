package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/core/shareddb"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

var sharedTemplates = []apitypes.Template{apitypes.TemplatePostgres, apitypes.TemplatePgvector, apitypes.TemplateMySQL, apitypes.TemplateMariaDB}

// CreateSharedDatabase makes a database that several projects can use, or
// adds one for another environment to a shared database that exists: a
// service named as it in a project of its own. It deploys at once.
func (c *Core) CreateSharedDatabase(ctx context.Context, a Actor, req apitypes.CreateDatabaseRequest) (apitypes.Service, error) {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "creating a shared database"); err != nil {
		return apitypes.Service{}, err
	}
	if err := validProjectName(req.Name); err != nil {
		return apitypes.Service{}, err
	}
	if req.Name == sharedScope || req.Name == orgScope {
		return apitypes.Service{}, invalid("%q is reserved for variable references (${{%s.KEY}})", req.Name, req.Name)
	}
	if req.Template == "" {
		req.Template = apitypes.TemplatePostgres
	}
	if !slices.Contains(sharedTemplates, req.Template) {
		return apitypes.Service{}, invalid("a shared database is Postgres, pgvector, MySQL or MariaDB, not %q", req.Template)
	}
	if req.Environment == "" {
		req.Environment = "production"
	}
	if err := validName("environment", req.Environment); err != nil {
		return apitypes.Service{}, err
	}
	kind, err := c.kindFor(ctx, a.OrgID, req.Environment, req.Kind)
	if err != nil {
		return apitypes.Service{}, err
	}
	if err := c.mayChooseServer(a, req.Server); err != nil {
		return apitypes.Service{}, err
	}
	var es envScope
	err = c.placeTx(ctx, func(q *store.Queries, week *weekMemory) error {
		p, err := q.GetProjectByName(ctx, store.GetProjectByNameParams{OrgID: a.OrgID, Name: req.Name})
		switch {
		case store.IsNotFound(err):
			p, err = q.CreateDatabaseProject(ctx, store.CreateDatabaseProjectParams{OrgID: a.OrgID, Name: req.Name})
		case err == nil && p.ArchivedAt != nil && a.seesProject(p.ID):
			return archivedName(p)
		case err == nil && (p.ArchivedAt != nil || p.Kind != string(apitypes.ProjectDatabase)):
			return conflict("a project is named %s; pick another name for the database", req.Name)
		}
		if err != nil {
			return err
		}
		e, err := q.GetEnvironmentByName(ctx, store.GetEnvironmentByNameParams{ProjectID: p.ID, Name: req.Environment})
		switch {
		case store.IsNotFound(err):
			e, err = c.createEnv(ctx, q, week, p, newEnv{name: req.Environment, kind: kind, server: req.Server})
		case err == nil:
			// One without its service is left from a create that was cut short.
			_, held := q.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: e.ID, Name: p.Name})
			if !store.IsNotFound(held) {
				return cmp.Or(held, conflict("the shared database %s already has one for %s", req.Name, req.Environment))
			}
		}
		es = envScope{p, e}
		return err
	})
	if err != nil {
		return apitypes.Service{}, err
	}
	c.audit(ctx, a, "database.create", &es.project, &es.env, es.String(), fmt.Sprintf("created a shared database for %s", es.env.Name))
	ss, err := c.createFromTemplate(ctx, a, es, req.Name, sharedTemplate(req.Template), templateOptions{})
	if ss.svc.ID == 0 {
		return apitypes.Service{}, err
	}
	svc, terr := c.toService(ctx, a, ss, apitypes.PendingChanges{})
	if err != nil {
		return svc, err
	}
	return svc, terr
}

// sharedTemplate is a database template with room for several projects'
// connections. A MySQL server that keeps a binary log lets nobody but its
// superuser make triggers.
func sharedTemplate(name apitypes.Template) dbtemplates.Template {
	t := dbtemplates.All[name]
	t.Cmd = strings.NewReplacer("max_connections=50", "max_connections=100", "max-connections=50", "max-connections=100").Replace(t.Cmd)
	if name == apitypes.TemplateMySQL {
		t.Cmd += " --skip-log-bin"
	}
	return t
}

// sharedPostgres refuses doing what in a shared database that isn't a
// Postgres.
func sharedPostgres(ss svcScope, what string) error {
	if engine, _ := detectDatabase(ss.svc); engine != apitypes.EnginePostgres {
		return invalid("%s isn't a Postgres, and only a shared Postgres can %s", ss.svc.Name, what)
	}
	return nil
}

// sharedHost is core as the shared databases' shareddb.Host.
type sharedHost struct{ c *Core }

var _ shareddb.Host = sharedHost{}

func (h sharedHost) Service(ctx context.Context, id int64) (scope.Service, error) {
	ss, err := h.c.scopeOf(ctx, id)
	return ss.public(), err
}

func (h sharedHost) NameFree(ctx context.Context, q *store.Queries, env scope.Env, name string) error {
	return h.c.notAnswered(ctx, q, env.Env.ID, 0, name)
}

func (h sharedHost) Deleted(ctx context.Context, svc scope.Service, name string) {
	h.c.audit(ctx, System, "database.delete_data", &svc.Project, &svc.Env, svc.String(), fmt.Sprintf("deleted %s, which nothing used any more, from the shared database %s", name, svc.Svc.Name))
}

func (h sharedHost) Open(ctx context.Context, svc scope.Service) (shareddb.Server, error) {
	conn, err := h.c.dbConnection(ctx, svcScope{envScope{svc.Project, svc.Env}, svc.Svc})
	if err != nil {
		return shareddb.Server{}, err
	}
	rt, err := h.c.runtimeFor(conn.serverID)
	if err != nil {
		return shareddb.Server{}, err
	}
	engine, _ := detectDatabase(svc.Svc)
	for _, e := range h.c.data {
		if sharer, ok := e.(data.Sharer); ok && e.Kind() == engine {
			return shareddb.Server{
				Engine: sharer, Runtime: rt, Container: conn.containerID, Owner: conn.owner,
				Target: data.Target{ServiceID: svc.Svc.ID, Dial: h.c.dial(conn), Database: conn.database},
			}, nil
		}
	}
	return shareddb.Server{}, invalid("%s can't be shared between projects", svc)
}

// sharedFor finds the shared database name for an environment to connect
// to: the one for an environment of its name, else the only one of its
// kind.
func (c *Core) sharedFor(ctx context.Context, a Actor, name string, to envScope) (svcScope, error) {
	p, err := sharedProject(ctx, c.store.Queries, a.OrgID, name)
	if err != nil {
		return svcScope{}, err
	}
	return pickShared(ctx, c.store.Queries, p, to)
}

// pickShared is sharedFor once the shared database's project is known. An
// environment that is still to be made has no server yet.
func pickShared(ctx context.Context, q *store.Queries, p store.Project, to envScope) (svcScope, error) {
	// That of a project still to be made has no name before the slash.
	name, who := p.Name, strings.TrimPrefix(to.String(), "/")
	envs, err := q.ListEnvironments(ctx, p.ID)
	if err != nil {
		return svcScope{}, err
	}
	envs = slices.DeleteFunc(envs, func(e store.Environment) bool { return e.ArchivedAt != nil || e.Kind != to.env.Kind })
	i := slices.IndexFunc(envs, func(e store.Environment) bool { return e.Name == to.env.Name })
	switch {
	case i >= 0:
	case len(envs) == 1:
		i = 0
	case len(envs) == 0 && to.env.Kind == string(apitypes.KindProduction):
		return svcScope{}, invalid("%s has no database for production, which %s is", name, who)
	case len(envs) == 0:
		return svcScope{}, invalid("%s has no database outside production, and %s isn't production: create one with `dock db create %s -e %s`", name, who, name, to.env.Name)
	default:
		return svcScope{}, invalid("%s has several databases outside production and none for %s: create one with `dock db create %s -e %s`", name, to.env.Name, name, to.env.Name)
	}
	svcs, err := q.ListServices(ctx, envs[i].ID)
	if err != nil {
		return svcScope{}, err
	}
	at := envScope{p, envs[i]}
	if to.env.ServerID != 0 && envs[i].ServerID != to.env.ServerID {
		return svcScope{}, invalid("%s is on another server than %s: a shared database is reached only by projects on its own server", who, name)
	}
	j := slices.IndexFunc(svcs, func(s store.Service) bool { return s.ArchivedAt == nil })
	if j < 0 {
		return svcScope{}, notFound("%s has no database", at)
	}
	return svcScope{at, svcs[j]}, nil
}

// copyConnections gives dst, a copy of an environment with connections, a
// database of its own in each of their servers. It answers with those
// connections it has none for, and why.
func (c *Core) copyConnections(ctx context.Context, q *store.Queries, dst envScope, connections []store.ListEnvironmentConnectionsRow, rules cloneRules) (made []madeConnection, lost []lostConnection, err error) {
	for _, from := range connections {
		ss, conn, err := svcScope{}, store.DatabaseConnection{}, rules.mayNotConnect
		if err == nil {
			ss, conn, err = c.copyConnection(ctx, q, dst, from, rules.by)
		}
		switch {
		case err == nil:
			made = append(made, newConnection(ss, conn))
		case CodeOf(err) == apitypes.CodeInternal:
			return nil, nil, err
		default:
			lost = append(lost, lostConnection{from.DatabaseConnection.Name, err.Error()})
		}
	}
	return made, lost, nil
}

// connectOp is a connection to a shared database that a project file makes,
// or changes the limit of.
type connectOp struct {
	database string
	ss       svcScope
	req      shareddb.Request
	have     *store.ListEnvironmentConnectionsRow
}

// planSharedDatabases compares a project file's shared databases with an
// environment's connections. One that isn't there is an error.
func (c *Core) planSharedDatabases(ctx context.Context, q *store.Queries, a Actor, ep *envPlan, line func(*[]apitypes.PlanChange, apitypes.PlanChange), fe apitypes.EnvironmentExport, kind apitypes.EnvironmentKind, le *liveEnv) error {
	to := envScope{env: le.row}
	to.env.Name, to.env.Kind = fe.Name, cmp.Or(le.row.Kind, string(kind))
	inFile := map[string]bool{}
	for _, want := range fe.SharedDatabases {
		inFile[want.Name] = true
		op := connectOp{database: cmp.Or(want.Database, want.Name), req: shareddb.Request{
			Name: want.Name, Data: want.Data, Access: want.Access, Limit: cmp.Or(want.ConnectionLimit, shareddb.DefaultLimit), By: ep.by,
		}}
		want.Database, want.ConnectionLimit = op.database, op.req.Limit
		if want.Data != "" {
			want.Access = cmp.Or(want.Access, apitypes.DatabaseRead)
		}
		ch := apitypes.PlanChange{Kind: apitypes.PlanSharedDatabase, Name: want.Name, New: sharedText(want)}
		i := slices.IndexFunc(le.connections, func(r store.ListEnvironmentConnectionsRow) bool { return r.DatabaseConnection.Name == want.Name })
		if i < 0 {
			if !shareddb.ValidName(want.Name) {
				return invalid("shared database name %q must be 1-63 lowercase letters, digits or dashes, not starting or ending with a dash", want.Name)
			}
			if want.Name == sharedScope || want.Name == orgScope {
				return invalid("shared database name %q is reserved for variable references (${{%s.KEY}})", want.Name, want.Name)
			}
			if le.svcs[want.Name] != nil {
				return conflict("%s has a service named %s; give the shared database another name in the file, and say which it is with database = %q", fe.Name, want.Name, op.database)
			}
			p, err := sharedProject(ctx, q, a.OrgID, op.database)
			if err != nil {
				return err
			}
			if op.ss, err = pickShared(ctx, q, p, to); err != nil {
				return err
			}
			if to.env.Preview {
				return invalid("%s is a pull request's environment; connect the one it is cloned from", fe.Name)
			}
			ch.Action, ch.Note = apitypes.ChangeAdd, "connected at once, by an admin"
			line(&ep.changes, ch)
			ep.connect = append(ep.connect, op)
			continue
		}
		have := liveShared(le.connections[i])
		ch.Action, ch.Old = apitypes.ChangeUpdate, sharedText(have)
		same := have
		same.ConnectionLimit = want.ConnectionLimit
		switch {
		case have == want:
		case same == want:
			ch.Note = "changed at once, by an admin"
			line(&ep.changes, ch)
			op.have = &le.connections[i]
			var err error
			if op.ss, err = scopeIn(ctx, q, op.have.Service); err != nil {
				return err
			}
			ep.connect = append(ep.connect, op)
		default:
			ch.Note = fmt.Sprintf("a file doesn't change what a connection uses: disconnect it (`dock db disconnect %s -e %s --data %s`), then apply the file again", have.Database, fe.Name, le.connections[i].Data)
			line(&ep.manual, ch)
		}
	}
	for _, r := range le.connections {
		if !inFile[r.DatabaseConnection.Name] {
			have := liveShared(r)
			line(&ep.kept, apitypes.PlanChange{Kind: apitypes.PlanSharedDatabase, Action: apitypes.ChangeRemove, Name: have.Name, Old: sharedText(have),
				Note: "not in the file; kept (a file never disconnects: `dock db disconnect`)"})
		}
	}
	return nil
}

// liveShared is a connection as a file with nothing left out has it.
func liveShared(r store.ListEnvironmentConnectionsRow) apitypes.SharedDatabaseExport {
	out := sharedDatabaseExport(r.DatabaseConnection, r.Service.Name, r.Data)
	out.Database, out.ConnectionLimit = r.Service.Name, int(r.DatabaseConnection.ConnectionLimit)
	return out
}

func sharedText(d apitypes.SharedDatabaseExport) string {
	what := "a database of its own"
	if d.Data != "" {
		what = d.Data + " to " + string(d.Access)
	}
	return fmt.Sprintf("%s in %s, %s", what, d.Database, count(d.ConnectionLimit, "connection"))
}

// mayConnect checks that the actor may do what a project file says of
// shared databases.
func mayConnect(ctx context.Context, q *store.Queries, a Actor, ops []connectOp) error {
	if len(ops) == 0 {
		return nil
	}
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "connecting a project to a shared database"); err != nil {
		return err
	}
	for _, op := range ops {
		if op.have != nil {
			continue
		}
		if err := mayShareData(ctx, q, a, op.ss, op.req.Data); err != nil {
			return err
		}
	}
	return nil
}

// connectShared makes a project file's connections in es (mayConnect).
// followConnections has the servers follow.
func (c *Core) connectShared(ctx context.Context, q *store.Queries, es envScope, ops []connectOp) ([]madeConnection, error) {
	if len(ops) == 0 {
		return nil, nil
	}
	if err := notMovingIn(ctx, q, es, "connect a database"); err != nil {
		return nil, err
	}
	// Those that take fewer connections make room for the others.
	more := func(op connectOp) int {
		if op.have == nil {
			return op.req.Limit
		}
		return op.req.Limit - int(op.have.DatabaseConnection.ConnectionLimit)
	}
	ops = sorted.CopyBy(ops, func(x, y connectOp) int { return cmp.Compare(more(x), more(y)) })
	var out []madeConnection
	for _, op := range ops {
		ss := op.ss
		if op.have != nil {
			conn := op.have.DatabaseConnection
			if err := c.shared.SetLimit(ctx, q, ss.public(), conn, op.req.Limit); err != nil {
				return nil, err
			}
			out = append(out, madeConnection{ss, conn, fmt.Sprintf("may have %d connections to the shared database %s open", op.req.Limit, op.database)})
			continue
		}
		if err := notMovingIn(ctx, q, ss.envScope, "connect to it"); err != nil {
			return nil, err
		}
		conn, _, err := c.shared.Add(ctx, q, ss.public(), es.public(), op.req)
		if err != nil {
			return nil, err
		}
		if op.req.Data != "" && conn.Access == string(apitypes.DatabaseOwner) {
			return nil, conflict("no project owns %s in %s any more, and a file doesn't take it over: `dock db connect %s -p <project> -e %s --data %s` does", op.req.Data, op.database, op.database, es.env.Name, op.req.Data)
		}
		out = append(out, newConnection(ss, conn))
	}
	return out, nil
}

// tryShared makes the connections of a project file, with the project and
// the environments they need, and takes it all back: what is in their way
// comes to light before there is anything. A nil p is a new project.
func (c *Core) tryShared(ctx context.Context, a Actor, project string, p *store.Project, f parsedFile, pr pruning) error {
	if !slices.ContainsFunc(f.envs, func(fe apitypes.EnvironmentExport) bool { return len(fe.SharedDatabases) > 0 }) {
		return nil
	}
	var made []madeConnection
	err := c.placeTx(ctx, func(q *store.Queries, week *weekMemory) (err error) {
		made = nil
		in := store.Project{}
		if p != nil {
			in = *p
		} else if in, err = q.CreateProject(ctx, store.CreateProjectParams{OrgID: a.OrgID, Name: project}); err != nil {
			return err
		}
		for _, fe := range f.envs {
			isNew := p == nil
			e, err := q.GetEnvironmentByName(ctx, store.GetEnvironmentByNameParams{ProjectID: in.ID, Name: fe.Name})
			if store.IsNotFound(err) {
				e, err = c.createEnv(ctx, q, week, in, newEnv{name: fe.Name, kind: fe.Kind})
				isNew = true
			}
			if err != nil {
				return err
			}
			le, err := loadLiveEnv(ctx, q, c, e)
			if err != nil {
				return err
			}
			ep, err := c.planEnv(ctx, q, a, fe, le, f.values, pr)
			if err != nil {
				return err
			}
			if isNew {
				// It may start locked. There is nothing yet to ask access to.
				if err := a.checkEnv(apitypes.ScopeDeploy, "applying a project file", in, e); err != nil {
					return errf(apitypes.CodeForbidden, "%v", err)
				}
			}
			if err := mayConnect(ctx, q, a, ep.connect); err != nil {
				return err
			}
			conns, err := c.connectShared(ctx, q, envScope{in, e}, ep.connect)
			if err != nil {
				return err
			}
			made = append(made, conns...)
		}
		return errDryRun
	})
	if !errors.Is(err, errDryRun) {
		return err
	}
	for _, m := range made {
		if _, err := c.dbConnection(ctx, m.ss); err != nil {
			if errors.Is(err, errNotRunning) {
				err = conflict("%s isn't running; start it, then apply the file", m.ss.svc.Name)
			}
			return err
		}
	}
	return nil
}

// scopeIn is a service's scope inside q's transaction.
func scopeIn(ctx context.Context, q *store.Queries, svc store.Service) (svcScope, error) {
	e, err := q.GetEnvironment(ctx, svc.EnvironmentID)
	if err != nil {
		return svcScope{}, err
	}
	p, err := q.GetProject(ctx, e.ProjectID)
	return svcScope{envScope{p, e}, svc}, err
}

// madeConnection is a connection in the store that its server doesn't
// know of yet, and what the audit log says of it.
type madeConnection struct {
	ss      svcScope
	conn    store.DatabaseConnection
	summary string
}

func newConnection(ss svcScope, conn store.DatabaseConnection) madeConnection {
	return madeConnection{ss, conn, fmt.Sprintf("connected to the shared database %s as %s (%s)", ss.svc.Name, conn.Login, conn.Access)}
}

type lostConnection struct{ name, why string }

func (c *Core) copyConnection(ctx context.Context, q *store.Queries, dst envScope, from store.ListEnvironmentConnectionsRow, by string) (svcScope, store.DatabaseConnection, error) {
	var none store.DatabaseConnection
	was, err := scopeIn(ctx, q, from.Service)
	if err != nil {
		return was, none, err
	}
	ss, err := pickShared(ctx, q, was.project, dst)
	if err != nil {
		return ss, none, err
	}
	if err := notMovingIn(ctx, q, ss.envScope, "connect to it"); err != nil {
		return ss, none, err
	}
	conn, err := c.shared.Copy(ctx, q, ss.public(), dst.public(), from.DatabaseConnection, by)
	return ss, conn, err
}

// followConnections has the servers follow what was made for dst in the
// store. Dock tries again what fails.
func (c *Core) followConnections(ctx context.Context, a Actor, dst envScope, made []madeConnection) {
	done := map[int64]bool{}
	for _, m := range made {
		c.audit(ctx, a, "database.connect", &dst.project, &dst.env, dst.String(), m.summary)
		if done[m.ss.svc.ID] {
			continue
		}
		done[m.ss.svc.ID] = true
		if err := c.shared.Sync(ctx, m.ss.svc.ID); err != nil && !errors.Is(err, datapanel.ErrNotRunning) {
			c.log.Warn("let an environment into a shared database; Dock keeps trying", "environment", dst.String(), "database", m.ss.String(), "err", err)
		}
	}
}

func sharedProject(ctx context.Context, q *store.Queries, orgID int64, name string) (store.Project, error) {
	p, err := q.GetProjectByName(ctx, store.GetProjectByNameParams{OrgID: orgID, Name: name})
	if store.IsNotFound(err) || err == nil && (p.Kind != string(apitypes.ProjectDatabase) || p.ArchivedAt != nil) {
		return p, notFound("no shared database is named %q (`dock db list` lists them)", name)
	}
	return p, err
}

// ConnectDatabase connects a project's environment to a shared database,
// to a database of its own in it or to one another project has there, and
// gives a service the variable with its address, which deploys it.
func (c *Core) ConnectDatabase(ctx context.Context, a Actor, name string, req apitypes.ConnectDatabaseRequest) (apitypes.DatabaseConnection, error) {
	const action = "connecting a project to a shared database"
	var none apitypes.DatabaseConnection
	if err := a.requireUnlimited(apitypes.ScopeAdmin, action); err != nil {
		return none, err
	}
	es, err := c.envFor(ctx, a, EnvRef{req.Project, cmp.Or(req.Environment, "production")}, apitypes.ScopeDeploy, action)
	if err != nil {
		return none, err
	}
	if err := errors.Join(notArchived(es.project), notShared(es.project, "connect")); err != nil {
		return none, err
	}
	if es.env.Preview {
		return none, invalid("%s is a pull request's environment; connect the one it is cloned from", es)
	}
	if err := c.notMoving(ctx, es, "connect a database"); err != nil {
		return none, err
	}
	ss, err := c.sharedFor(ctx, a, name, es)
	if err != nil {
		return none, err
	}
	if err := c.notMoving(ctx, ss.envScope, "connect to it"); err != nil {
		return none, err
	}
	if req.From != "" {
		conn, err := c.moveIn(ctx, a, es, ss, req)
		if err != nil {
			return none, err
		}
		return c.describeConnection(context.WithoutCancel(ctx), a, es, ss, conn)
	}
	key := cmp.Or(req.Variable, "DATABASE_URL")
	if err := validKey(key); err != nil {
		return none, err
	}
	svc, err := c.connectingService(ctx, es, req.Service, key)
	if err != nil {
		return none, err
	}
	if err := mayShareData(ctx, c.store.Queries, a, ss, req.Data); err != nil {
		return none, err
	}
	conn, err := c.shared.Connect(ctx, ss.public(), es.public(), shareddb.Request{Data: req.Data, Access: req.Access, Limit: req.Limit, By: a.Name})
	if err != nil {
		return none, err
	}
	c.audit(ctx, a, "database.connect", &es.project, &es.env, svcScope{es, svc}.String(), fmt.Sprintf("connected to the shared database %s as %s (%s)", name, conn.Login, conn.Access))
	set, err := c.SetVariables(ctx, a, EnvRef{es.project.Name, es.env.Name}, apitypes.SetVariablesRequest{
		Service: svc.Name, Set: map[string]string{key: "${{" + conn.Name + ".DATABASE_URL}}"}, Apply: true,
	})
	if err != nil {
		return none, fmt.Errorf("%s is connected to %s, but %s didn't get %s: %w", es, name, svc.Name, key, err)
	}
	if set.Applied != nil && len(set.Applied.Skipped) > 0 {
		return none, conflict("%s is connected to %s, but a deploy of %s started meanwhile, so %s is staged; run `dock apply` when it finishes", es, name, svc.Name, key)
	}
	return c.describeConnection(ctx, a, es, ss, conn)
}

func (c *Core) describeConnection(ctx context.Context, a Actor, es envScope, ss svcScope, conn store.DatabaseConnection) (apitypes.DatabaseConnection, error) {
	all, err := c.databaseConnections(ctx, a, ss)
	if err != nil {
		return apitypes.DatabaseConnection{}, err
	}
	for _, got := range all {
		if got.Login == conn.Login {
			return got, nil
		}
	}
	return apitypes.DatabaseConnection{}, conflict("%s was disconnected from %s meanwhile", es, ss.svc.Name)
}

// mayShareData checks that the actor may let another project use the data
// of the one that owns database, which is empty for a new one.
func mayShareData(ctx context.Context, q *store.Queries, a Actor, ss svcScope, database string) error {
	if database == "" {
		return nil
	}
	conns, err := q.ListDatabaseConnections(ctx, ss.svc.ID)
	if err != nil {
		return err
	}
	for _, o := range conns {
		if o.Data == database && o.DatabaseConnection.Access == string(apitypes.DatabaseOwner) {
			return a.checkEnv(apitypes.ScopeDeploy, "connecting a project to a shared database", o.Project, o.Environment)
		}
	}
	return nil
}

// connectingService is the service a connection's variable goes to.
func (c *Core) connectingService(ctx context.Context, es envScope, name, key string) (store.Service, error) {
	staged, err := c.pendingChanges(ctx, c.store.Queries, es, false)
	if err != nil {
		return store.Service{}, err
	}
	if staged.Count > 0 {
		return store.Service{}, conflict("%s has %d staged changes, which would go live with the connection; apply or discard them first (`dock apply`, `dock discard`)", es, staged.Count)
	}
	svcs, err := c.store.ListServices(ctx, es.env.ID)
	if err != nil {
		return store.Service{}, err
	}
	var names []string
	svcs = slices.DeleteFunc(svcs, func(s store.Service) bool {
		engine, _ := detectDatabase(s)
		return s.ArchivedAt != nil || (name != "" && s.Name != name) || (name == "" && engine != "")
	})
	for _, s := range svcs {
		names = append(names, s.Name)
	}
	switch {
	case len(svcs) == 0 && name != "":
		return store.Service{}, notFound("service %q not found in %s", name, es)
	case len(svcs) == 0:
		return store.Service{}, invalid("%s has no service to connect; create one first", es)
	case len(svcs) > 1:
		return store.Service{}, invalid("%s has several services: say which one connects (%s)", es, strings.Join(names, ", "))
	}
	if r, err := c.store.GetInFlightRelease(ctx, svcs[0].ID); err == nil {
		return store.Service{}, deployInProgress(svcScope{es, svcs[0]}, r)
	}
	_, err = c.store.GetVariable(ctx, store.GetVariableParams{EnvironmentID: es.env.ID, ServiceID: &svcs[0].ID, Key: key})
	if err == nil {
		return store.Service{}, conflict("%s has %s already; unset it first, or give the new one another name", svcs[0].Name, key)
	}
	if !store.IsNotFound(err) {
		return store.Service{}, err
	}
	return svcs[0], nil
}

// DisconnectDatabase ends a project's access to a shared database: its
// password stops working at once and the variables that used it go. Its
// data stays in the database. databaseName tells which connection, when
// the environment has several. With into, a Postgres service of the
// environment, its data moves there first and its services use that one.
func (c *Core) DisconnectDatabase(ctx context.Context, a Actor, name string, from EnvRef, databaseName, into string) (apitypes.DatabaseDisconnected, error) {
	out := apitypes.DatabaseDisconnected{Unset: []string{}}
	es, ss, found, err := c.connectionFor(ctx, a, "disconnecting a project from a shared database", name, from, databaseName)
	if err != nil {
		return out, err
	}
	if es.env.Preview {
		return out, invalid("%s is a pull request's environment: its database goes when that closes", es)
	}
	if into != "" {
		return c.moveOut(ctx, a, es, ss, found, into)
	}
	conn := found.DatabaseConnection
	switch err := c.shared.Disconnect(ctx, ss.public(), conn); {
	case errors.Is(err, datapanel.ErrNotRunning):
	case err != nil:
		out.Note = fmt.Sprintf("Dock couldn't end the password on %s yet and keeps trying: %v", name, err)
	}
	c.audit(ctx, a, "database.disconnect", &es.project, &es.env, es.String(), fmt.Sprintf("disconnected from the shared database %s; its data (%s) stays there", name, found.Data))
	using, err := c.variablesUsing(ctx, es, conn.Name)
	if err != nil || len(using) == 0 {
		return out, err
	}
	staged, err := c.pendingChanges(ctx, c.store.Queries, es, false)
	if err != nil {
		return out, err
	}
	ref := EnvRef{es.project.Name, es.env.Name}
	for service, keys := range using {
		if _, err := c.SetVariables(ctx, a, ref, apitypes.SetVariablesRequest{Service: service, Unset: keys}); err != nil {
			return out, fmt.Errorf("%s is disconnected, but its variables that used %s are still there: %w", es, name, err)
		}
		for _, k := range keys {
			out.Unset = append(out.Unset, cmp.Or(service, sharedScope)+"."+k)
		}
	}
	slices.Sort(out.Unset)
	if staged.Count > 0 {
		out.Note = strings.TrimPrefix(out.Note+"; unsetting the variables is staged with the environment's other changes: apply them", "; ")
		return out, nil
	}
	res, err := c.SetVariables(ctx, a, ref, apitypes.SetVariablesRequest{Apply: true})
	if err == nil && res.Applied != nil && len(res.Applied.Skipped) > 0 {
		out.Note = strings.TrimPrefix(fmt.Sprintf("%s; unsetting the variables of %s is staged, as it is deploying: run `dock apply` when it finishes", out.Note, strings.Join(res.Applied.Skipped, ", ")), "; ")
	}
	return out, err
}

// connectionFor finds the connection of an environment to a shared
// database, for an admin. databaseName tells which, when it has several.
func (c *Core) connectionFor(ctx context.Context, a Actor, action, name string, from EnvRef, databaseName string) (es envScope, ss svcScope, conn store.ListEnvironmentConnectionsRow, err error) {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, action); err != nil {
		return es, ss, conn, err
	}
	if es, err = c.envFor(ctx, a, from, apitypes.ScopeDeploy, action); err != nil {
		return es, ss, conn, err
	}
	p, err := sharedProject(ctx, c.store.Queries, a.OrgID, name)
	if err != nil {
		return es, ss, conn, err
	}
	if err := notMovingData(ctx, c.store.Queries, es); err != nil {
		return es, ss, conn, err
	}
	if err := c.notMoving(ctx, es, "try again"); err != nil {
		return es, ss, conn, err
	}
	conns, err := c.store.ListEnvironmentConnections(ctx, es.env.ID)
	if err != nil {
		return es, ss, conn, err
	}
	var found int
	for _, o := range conns {
		at, err := c.scopeOf(ctx, o.Service.ID)
		if err != nil {
			return es, ss, conn, err
		}
		if at.project.ID == p.ID && (databaseName == "" || o.Data == databaseName) {
			ss, conn = at, o
			found++
		}
	}
	switch {
	case found == 0:
		return es, ss, conn, notFound("%s isn't connected to %s", es, strings.TrimSuffix(name+"'s "+databaseName, "'s "))
	case found > 1:
		return es, ss, conn, invalid("%s has %d connections to %s: say which database's", es, found, name)
	}
	return es, ss, conn, nil
}

// NewDatabasePassword gives a project a new login to a shared database
// and deploys the services that use it. The old one works until they all
// run with the new one (EndDatabasePassword ends it at once). Asked again
// before that, it deploys those that are left.
func (c *Core) NewDatabasePassword(ctx context.Context, a Actor, name string, of EnvRef, databaseName string) (apitypes.NewDatabasePassword, error) {
	out := apitypes.NewDatabasePassword{Deploying: []string{}, Left: []string{}}
	es, ss, row, err := c.connectionFor(ctx, a, "giving a project a new password", name, of, databaseName)
	if err != nil {
		return out, err
	}
	if err := c.canDeploy(es.env); err != nil {
		return out, err
	}
	conn, made, err := c.shared.Renew(ctx, ss.public(), es.public(), row.DatabaseConnection.ID)
	if err != nil {
		return out, err
	}
	out.Made = made
	if made {
		c.audit(ctx, a, "database.password", &es.project, &es.env, es.String(), "gave it a new password for the shared database "+name)
	}
	// A service may have missed more than the latest.
	replaced, err := c.store.ListReplacedDatabaseLogins(ctx, es.env.ID)
	if err != nil {
		return out, err
	}
	var before []string
	for _, r := range replaced {
		if r.DatabaseConnection.ID == conn.ID {
			before = append(before, r.Login)
		}
	}
	uses, err := c.runWith(ctx, es, before...)
	if err != nil {
		return out, err
	}
	for _, u := range uses {
		switch {
		case u.replacing:
			out.Deploying = append(out.Deploying, u.svc.Name)
			continue
		case !u.newest:
			continue
		case u.svc.StoppedAt != nil:
			out.Left = append(out.Left, u.svc.Name)
			continue
		}
		at, spec := svcScope{es, u.svc}, releaseSpec{source: apitypes.SourceConfig}
		var rel store.Release
		err := c.store.Tx(ctx, func(q *store.Queries) (err error) {
			at, rel, err = c.createRelease(ctx, q, a, at, spec, c.liveVars(q, es))
			return err
		})
		if err != nil {
			c.log.Warn("deploy a service with its new database password", "service", at.String(), "err", err)
			out.Left = append(out.Left, u.svc.Name)
			continue
		}
		c.launch(ctx, a, at, rel, spec)
		out.Deploying = append(out.Deploying, u.svc.Name)
	}
	c.endOldPasswords(ctx)
	return out, nil
}

// EndDatabasePassword ends the password a project had before its latest
// new one: what still runs with it loses the database until it deploys.
func (c *Core) EndDatabasePassword(ctx context.Context, a Actor, name string, of EnvRef, databaseName string) error {
	es, ss, row, err := c.connectionFor(ctx, a, "giving a project a new password", name, of, databaseName)
	if err != nil {
		return err
	}
	if row.DatabaseConnection.OldLogin == "" {
		return conflict("%s has no older password for %s that still works", es, name)
	}
	return c.endOldPassword(ctx, a, es, ss.svc.ID, row.DatabaseConnection)
}

func (c *Core) endOldPassword(ctx context.Context, a Actor, es envScope, serviceID int64, conn store.DatabaseConnection) error {
	ended, err := c.shared.EndOld(ctx, serviceID, conn)
	if ended {
		c.audit(ctx, a, "database.end_password", &es.project, &es.env, es.String(), "ended its old password for "+conn.Name)
	}
	return err
}

// loginUse is a service that something runs of with a login: a release
// that serves, deploys or is on its way out, or a command or job.
type loginUse struct {
	svc store.Service
	// newest says its newest release has the login, so it takes a deploy to
	// be rid of it; replacing, that one is on its way.
	newest, replacing bool
}

// runWith are the services of an environment that something runs of with
// one of logins in a variable.
func (c *Core) runWith(ctx context.Context, es envScope, logins ...string) ([]loginUse, error) {
	has := func(rel store.Release, err error) (bool, error) {
		if store.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		cfg, err := c.openConfig(rel)
		return slices.ContainsFunc(slices.Collect(maps.Values(cfg.Env)), func(v string) bool {
			return slices.ContainsFunc(logins, func(login string) bool { return strings.Contains(v, login) })
		}), err
	}
	others, err := c.store.ListRunningRunReleases(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	svcs, err := c.store.ListServices(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	var out []loginUse
	for _, s := range svcs {
		if s.ArchivedAt != nil {
			continue
		}
		// In the order a release goes through them, so one that moves on
		// meanwhile is in the next.
		next, err := c.store.GetInFlightRelease(ctx, s.ID)
		deploying := err == nil
		soon, err := has(next, err)
		if err != nil {
			return nil, err
		}
		live, err := has(c.store.GetActiveRelease(ctx, s.ID))
		if err != nil {
			return nil, err
		}
		u, uses := loginUse{svc: s, newest: live}, live || soon
		if deploying {
			u.newest, u.replacing = soon, live && !soon
		}
		stopping, err := c.stoppingReleases(ctx)
		if err != nil {
			return nil, err
		}
		for _, rel := range slices.Concat(others, stopping) {
			if rel.ServiceID != s.ID || uses {
				continue
			}
			if uses, err = has(rel, nil); err != nil {
				return nil, err
			}
		}
		if uses {
			out = append(out, u)
		}
	}
	return out, nil
}

// stoppingReleases are the releases that a later one of their service has
// taken over from and whose containers may still be there.
func (c *Core) stoppingReleases(ctx context.Context) ([]store.Release, error) {
	var out []store.Release
	for _, id := range c.deploys.going() {
		rel, err := c.store.GetRelease(ctx, id)
		if store.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if s := apitypes.ReleaseStatus(rel.Status); s != apitypes.ReleaseActive && s != apitypes.ReleaseSuperseded {
			continue
		}
		before, err := c.store.GetReplacedRelease(ctx, store.GetReplacedReleaseParams{ServiceID: rel.ServiceID, Number: rel.Number})
		if err != nil && !store.IsNotFound(err) {
			return nil, err
		}
		if err == nil {
			out = append(out, before)
		}
	}
	return out, nil
}

// renewLogins gives a config from an earlier release the logins to shared
// databases that its environment has now, for those it had then.
func (c *Core) renewLogins(ctx context.Context, q *store.Queries, ss svcScope, cfg *relconfig.Config) error {
	current, err := c.shared.Current(ctx, q, ss.env.ID)
	if err != nil || current == nil {
		return err
	}
	for k, v := range cfg.Env {
		cfg.Env[k] = current.Replace(v)
	}
	return nil
}

// endOldPasswords ends the logins from before a new password that nothing
// runs with any more.
func (c *Core) endOldPasswords(ctx context.Context) {
	conns, err := c.store.ListOldDatabaseLogins(ctx)
	if err != nil {
		c.log.Error("list the old logins of shared databases", "err", err)
		return
	}
	for _, o := range conns {
		conn := o.DatabaseConnection
		es, err := c.envByID(ctx, conn.EnvironmentID)
		if err != nil {
			c.log.Error("find the environment of an old database login", "login", conn.OldLogin, "err", err)
			continue
		}
		left, err := c.runWith(ctx, es, conn.OldLogin)
		if err == nil && len(left) == 0 {
			err = c.endOldPassword(ctx, System, es, o.ServiceID, conn)
		}
		if err != nil {
			c.log.Warn("end an old login to a shared database", "login", conn.OldLogin, "err", err)
		}
	}
}

// DeleteSharedData deletes a database inside a shared one that no project
// is connected to any more.
func (c *Core) DeleteSharedData(ctx context.Context, a Actor, name, environment, database string) error {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "deleting data of a shared database"); err != nil {
		return err
	}
	ss, err := c.sharedIn(ctx, a, name, environment, apitypes.ScopeRead, "deleting data of a shared database")
	if err != nil {
		return err
	}
	if err := c.claimWhere(ctx, ss, 0, conflict("a backup or restore of %s is running; wait for it to finish", ss), "delete its data"); err != nil {
		return err
	}
	defer c.claims.Release(ss.svc.ID)
	if err := c.shared.DeleteData(ctx, ss.public(), database); err != nil {
		return err
	}
	c.audit(ctx, a, "database.delete_data", &ss.project, &ss.env, ss.String(), fmt.Sprintf("deleted %s, which no project used, from the shared database %s", database, name))
	return nil
}

// variablesUsing are the keys of an environment's variables that
// reference scope, by service ("" for shared ones).
func (c *Core) variablesUsing(ctx context.Context, es envScope, scope string) (map[string][]string, error) {
	svcs, err := c.store.ListServices(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	names := map[int64]string{}
	for _, s := range svcs {
		if s.ArchivedAt == nil {
			names[s.ID] = s.Name
		}
	}
	vars, err := c.store.ListVariables(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, v := range vars {
		var service string
		if v.ServiceID != nil {
			if service = names[*v.ServiceID]; service == "" {
				continue
			}
		}
		for _, sealed := range [][]byte{v.Value, v.PendingValue} {
			val, err := c.openValue(sealed, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
			if err != nil {
				return nil, err
			}
			if val != nil && slices.ContainsFunc(refRe.FindAllStringSubmatch(*val, -1), func(m []string) bool { return m[1] == scope }) {
				out[service] = append(out[service], v.Key)
				break
			}
		}
	}
	return out, nil
}

// sharedIn finds a shared database's service in an environment; default
// production, else its first.
func (c *Core) sharedIn(ctx context.Context, a Actor, name, environment string, need apitypes.Scope, action string) (svcScope, error) {
	p, err := c.projectFor(ctx, a, name, apitypes.ScopeRead, action)
	if err != nil {
		return svcScope{}, err
	}
	if p.Kind != string(apitypes.ProjectDatabase) {
		return svcScope{}, notFound("no shared database is named %q (`dock db list` lists them)", name)
	}
	if environment == "" {
		envs, err := c.store.ListEnvironments(ctx, p.ID)
		if err != nil {
			return svcScope{}, err
		}
		for _, e := range envs {
			if environment == "" || e.Kind == string(apitypes.KindProduction) {
				environment = e.Name
			}
		}
	}
	return c.serviceFor(ctx, a, ServiceRef{name, environment, name}, need, action)
}

// SharedDatabase describes a shared database: who is connected to it, and
// how. environment picks one when it has several; default production, else
// its first.
func (c *Core) SharedDatabase(ctx context.Context, a Actor, name, environment string) (apitypes.SharedDatabase, error) {
	const action = "reading a shared database"
	var out apitypes.SharedDatabase
	ss, err := c.sharedIn(ctx, a, name, environment, apitypes.ScopeRead, action)
	if err != nil {
		return out, err
	}
	conns, err := c.databaseConnections(ctx, a, ss)
	if err != nil {
		return out, err
	}
	all, err := c.store.ListDatabaseConnections(ctx, ss.svc.ID)
	if err != nil {
		return out, err
	}
	databases, err := c.store.ListSharedDatabases(ctx, ss.svc.ID)
	if err != nil {
		return out, err
	}
	c.addUsage(ctx, ss, conns)
	out = apitypes.SharedDatabase{
		Name: name, Environment: ss.env.Name, EnvironmentKind: apitypes.EnvironmentKind(ss.env.Kind),
		Connections: conns, Hidden: len(all) - len(conns), Unused: []string{},
		MaxConnections: shareddb.MaxConnections(ss.svc), ConnectionsLeft: shareddb.ConnectionsLeft(ss.svc, all),
	}
	for _, d := range databases {
		if !c.shared.Busy(ss.svc.ID, d.Name) && !slices.ContainsFunc(all, func(o store.ListDatabaseConnectionsRow) bool { return o.DatabaseConnection.DatabaseID == d.ID }) {
			out.Unused = append(out.Unused, d.Name)
		}
	}
	if err := c.shared.Trouble(ss.svc.ID); err != nil {
		out.Trouble = err.Error()
	}
	return out, nil
}

// lastDatabase says whether ss is a shared database in the only
// environment it has left.
func (c *Core) lastDatabase(ctx context.Context, ss svcScope) (bool, error) {
	if ss.project.Kind != string(apitypes.ProjectDatabase) || ss.svc.ArchivedAt != nil {
		return false, nil
	}
	svcs, err := c.store.ListProjectServices(ctx, ss.project.ID)
	return !slices.ContainsFunc(svcs, func(s store.Service) bool { return s.ArchivedAt == nil && s.ID != ss.svc.ID }), err
}

// archiveSharedDatabase archives a shared database with its project, which
// lists it among the archived projects.
func (c *Core) archiveSharedDatabase(ctx context.Context, a Actor, ss svcScope) (apitypes.Service, error) {
	p, err := c.ArchiveProject(ctx, a, ss.project.Name)
	if err != nil {
		return apitypes.Service{}, err
	}
	if ss, err = c.scopeOf(ctx, ss.svc.ID); err != nil {
		return apitypes.Service{}, err
	}
	svc, err := c.toService(ctx, a, ss, apitypes.PendingChanges{})
	svc.ArchiveNotes = p.ArchiveNotes
	return svc, err
}

// addUsage puts what the server says of each connection in conns, and
// leaves them as they are when it doesn't answer soon.
func (c *Core) addUsage(ctx context.Context, ss svcScope, conns []apitypes.DatabaseConnection) {
	if len(conns) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	usage, err := c.shared.Usage(ctx, ss.public())
	if err != nil {
		return
	}
	old := map[string]string{}
	if rows, err := c.store.ListOldDatabaseLogins(ctx); err == nil {
		for _, r := range rows {
			old[r.DatabaseConnection.Login] = r.DatabaseConnection.OldLogin
		}
	}
	for i := range conns {
		conns[i].OpenConnections = new(usage.Open[conns[i].Login] + usage.Open[old[conns[i].Login]])
		if size, ok := usage.Bytes[conns[i].Data]; ok && conns[i].Access == apitypes.DatabaseOwner {
			conns[i].SizeBytes = &size
		}
	}
}

// databaseConnections are a shared database's connections of the projects
// the actor sees.
func (c *Core) databaseConnections(ctx context.Context, a Actor, ss svcScope) ([]apitypes.DatabaseConnection, error) {
	rows, err := c.store.ListDatabaseConnections(ctx, ss.svc.ID)
	if err != nil {
		return nil, err
	}
	owners := map[int64]string{}
	names, siblings := map[int64][]string{}, map[int64][]store.Service{}
	var envs []int64
	for _, r := range rows {
		if r.DatabaseConnection.Access == string(apitypes.DatabaseOwner) && a.checkEnv(apitypes.ScopeRead, "listing databases", r.Project, r.Environment) == nil {
			owners[r.DatabaseConnection.DatabaseID] = r.Project.Name
		}
		if a.checkEnv(apitypes.ScopeRead, "listing variables", r.Project, r.Environment) != nil {
			continue
		}
		if names[r.Environment.ID] == nil {
			envs = append(envs, r.Environment.ID)
			if siblings[r.Environment.ID], err = c.store.ListServices(ctx, r.Environment.ID); err != nil {
				return nil, err
			}
		}
		names[r.Environment.ID] = append(names[r.Environment.ID], r.DatabaseConnection.Name)
	}
	usedBy, err := c.databaseUsers(ctx, envs, siblings, names)
	if err != nil {
		return nil, err
	}
	out := []apitypes.DatabaseConnection{}
	for _, r := range rows {
		if a.checkEnv(apitypes.ScopeRead, "listing databases", r.Project, r.Environment) != nil {
			continue
		}
		conn := r.DatabaseConnection
		d := apitypes.DatabaseConnection{
			Name: conn.Name, Project: r.Project.Name, Environment: r.Environment.Name, Services: usedBy[r.Environment.ID][conn.Name],
			Data: r.Data, DataCreatedAt: r.DataCreatedAt, Access: apitypes.DatabaseAccess(conn.Access), Login: conn.Login, ConnectionLimit: int(conn.ConnectionLimit),
			CreatedAt: conn.CreatedAt, CreatedBy: conn.CreatedBy, PasswordSetAt: conn.CreatedAt,
		}
		if conn.PasswordSetAt != nil {
			d.PasswordSetAt = *conn.PasswordSetAt
		}
		if conn.OldLogin != "" {
			left, err := c.runWith(ctx, envScope{r.Project, r.Environment}, conn.OldLogin)
			if err != nil {
				return nil, err
			}
			for _, u := range left {
				d.OldPassword = append(d.OldPassword, u.svc.Name)
			}
		}
		if d.Services == nil {
			d.Services = []string{}
		}
		if d.Access != apitypes.DatabaseOwner {
			d.Owner = owners[conn.DatabaseID]
		}
		out = append(out, d)
	}
	return out, nil
}

// dropConnections ends the connections of environments that go away.
func (c *Core) dropConnections(ctx context.Context, envs []store.Environment) {
	for _, e := range envs {
		conns, err := c.store.ListEnvironmentConnections(ctx, e.ID)
		if err != nil {
			c.log.Error("read an environment's connections to shared databases", "environment", e.ID, "err", err)
			continue
		}
		for _, conn := range conns {
			ss, err := c.scopeOf(ctx, conn.Service.ID)
			if err == nil {
				err = c.shared.Disconnect(ctx, ss.public(), conn.DatabaseConnection)
			}
			if err != nil && !errors.Is(err, datapanel.ErrNotRunning) {
				c.log.Warn("end a connection to a shared database; Dock keeps trying", "environment", e.ID, "connection", conn.DatabaseConnection.Name, "err", err)
			}
		}
	}
}

// movesTogether are the environments that go to another server with es, as
// they share databases with it, or with one another: es too, and those of
// shared databases first.
func movesTogether(ctx context.Context, q *store.Queries, es envScope) ([]envScope, error) {
	found := map[int64]bool{es.env.ID: true}
	var envs []envScope
	next := []envScope{es}
	add := func(p store.Project, e store.Environment) {
		if !found[e.ID] {
			found[e.ID] = true
			next = append(next, envScope{p, e})
		}
	}
	for len(next) > 0 {
		at := next[0]
		envs, next = append(envs, at), next[1:]
		if at.project.Kind == string(apitypes.ProjectDatabase) {
			svcs, err := q.ListServices(ctx, at.env.ID)
			if err != nil {
				return nil, err
			}
			for _, s := range svcs {
				conns, err := q.ListDatabaseConnections(ctx, s.ID)
				if err != nil {
					return nil, err
				}
				for _, conn := range conns {
					add(conn.Project, conn.Environment)
				}
			}
		}
		conns, err := q.ListEnvironmentConnections(ctx, at.env.ID)
		if err != nil {
			return nil, err
		}
		for _, conn := range conns {
			ss, err := scopeIn(ctx, q, conn.Service)
			if err != nil {
				return nil, err
			}
			add(ss.project, ss.env)
		}
	}
	sorted.By(envs, databaseFirst)
	return envs, nil
}

// databaseFirst orders environments as they start: shared databases before
// the projects that use them.
func databaseFirst(a, b envScope) int {
	rank := func(es envScope) int {
		if es.project.Kind == string(apitypes.ProjectDatabase) {
			return 0
		}
		return 1
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.env.ID, b.env.ID))
}

func envNames(envs []envScope) string {
	names := make([]string, len(envs))
	for i, es := range envs {
		names[i] = es.String()
	}
	return strings.Join(names, ", ")
}

// createService adds a service row, unless its name isn't nameFree.
func (c *Core) createService(ctx context.Context, q *store.Queries, p store.CreateServiceParams) (store.Service, error) {
	if err := c.nameFree(ctx, q, p.EnvironmentID, p.Name); err != nil {
		return store.Service{}, err
	}
	return q.CreateService(ctx, p)
}

// nameFree refuses name for a new service of an environment when a
// connection to a shared database has it or another service answers to it.
func (c *Core) nameFree(ctx context.Context, q *store.Queries, envID int64, name string) error {
	conns, err := q.ListEnvironmentConnections(ctx, envID)
	if err != nil {
		return err
	}
	return cmp.Or(notAConnection(conns, name), c.notAnswered(ctx, q, envID, 0, name))
}

func notAConnection(conns []store.ListEnvironmentConnectionsRow, service string) error {
	if slices.ContainsFunc(conns, func(c store.ListEnvironmentConnectionsRow) bool { return shareddb.Named(c.DatabaseConnection, service) }) {
		return conflict("%s is the name of a connection to a shared database here; pick another", service)
	}
	return nil
}

// movePart is one environment of those that move together, databases that
// projects share first.
type movePart struct {
	es   envScope
	m    store.EnvironmentMove
	svcs []movingService
	// routed are the services with domains, and fresh those of them whose
	// requests wait on a port of the hold's own.
	routed, fresh map[int64]bool
	// snapshots are those copied to the new server.
	snapshots []int64
	// back is set once a move that failed runs on its old server again.
	back bool
}

func (p movePart) shared() bool { return p.es.project.Kind == string(apitypes.ProjectDatabase) }

// named says which environment err is of, when several move.
func (p movePart) named(parts []movePart, err error) error {
	if err == nil || len(parts) == 1 {
		return err
	}
	return fmt.Errorf("%s: %w", p.es, err)
}

// databasesFirst splits parts into those of shared databases and the
// projects that use them.
func databasesFirst(parts []movePart) (databases, rest []movePart) {
	i := slices.IndexFunc(parts, func(p movePart) bool { return !p.shared() })
	if i < 0 {
		i = len(parts)
	}
	return parts[:i], parts[i:]
}

// atOnce runs f for all of parts side by side.
func (c *Core) atOnce(ctx context.Context, parts []movePart, what string, f func(context.Context, *movePart) error) error {
	var wg sync.WaitGroup
	errs := make([]error, len(parts))
	for i := range parts {
		p := &parts[i]
		goErr(&wg, c.log, what, &errs[i], func() error { return p.named(parts, f(ctx, p)) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// onlyWaits reports whether nothing is left of err once the server is back.
func onlyWaits(err error) bool {
	type joined interface {
		error
		Unwrap() []error
	}
	if all, ok := errors.AsType[joined](err); ok {
		return !slices.ContainsFunc(all.Unwrap(), func(e error) bool { return !onlyWaits(e) })
	}
	return errors.Is(err, errMoveWaits)
}

// readyAgain waits until a shared database that was started again answers
// and its projects reach it, as they start next. What fails here is only
// logged: they are better off started, and Run tries the networks again.
func (c *Core) readyAgain(ctx context.Context, s movingService, src node.Runtime) {
	err := func() error {
		rel, err := c.store.GetRelease(ctx, s.rel.ID)
		if err != nil {
			return err
		}
		cfg, err := c.openConfig(rel)
		if err != nil {
			return err
		}
		if err := c.shared.Join(ctx, s.ss.public(), src, rel.ContainerID); err != nil {
			return err
		}
		ctr, err := src.Inspect(ctx, rel.ContainerID)
		if err != nil {
			return err
		}
		return src.HealthCheck(ctx, ctr, cfg.HealthCheck(healthGrace))
	}()
	if err != nil {
		c.log.Warn("a shared database that was started again isn't ready", "database", s.ss.String(), "err", err)
	}
}

// nameHolder is who has a name, and since when. service is 0 for a
// connection to a shared database.
type nameHolder struct {
	service int64
	since   time.Time
}

// nameHolders maps the names in an environment to who has them. places are
// the names its services had before, oldest first.
func nameHolders(ctx context.Context, q *store.Queries, envID int64, places []store.ServicePlace) (map[string]nameHolder, error) {
	svcs, err := q.ListServices(ctx, envID)
	if err != nil {
		return nil, err
	}
	conns, err := q.ListEnvironmentConnections(ctx, envID)
	if err != nil {
		return nil, err
	}
	renamed := map[int64]time.Time{}
	for _, p := range places {
		renamed[p.ServiceID] = p.LeftAt
	}
	holders := map[string]nameHolder{}
	for _, s := range svcs {
		since := s.CreatedAt
		if at, ok := renamed[s.ID]; ok {
			since = at
		}
		holders[s.Name] = nameHolder{service: s.ID, since: since}
	}
	for _, conn := range conns {
		d := conn.DatabaseConnection
		for _, name := range []string{d.Name, d.Host} {
			if _, ok := holders[name]; !ok {
				holders[name] = nameHolder{since: d.CreatedAt}
			}
		}
	}
	return holders, nil
}

// calledThen is the service of an environment that had name at a time.
func (c *Core) calledThen(ctx context.Context, envID int64, name string, at time.Time) (store.Service, error) {
	places, err := c.store.ListEnvironmentPlaces(ctx, &envID)
	if err != nil {
		return store.Service{}, err
	}
	for _, p := range places {
		if p.EnvironmentID != nil && *p.EnvironmentID == envID && p.Name == name && !at.Before(p.Since) && at.Before(p.LeftAt) {
			return c.store.GetService(ctx, p.ServiceID)
		}
	}
	return c.store.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: envID, Name: name})
}

// sameDatabases maps the connections of one environment to those another
// has to the same database, by name.
func sameDatabases(from, to []store.ListEnvironmentConnectionsRow) map[string]store.ListEnvironmentConnectionsRow {
	out := map[string]store.ListEnvironmentConnectionsRow{}
	for _, f := range from {
		for _, t := range to {
			if t.DatabaseConnection.DatabaseID == f.DatabaseConnection.DatabaseID {
				out[f.DatabaseConnection.Name] = t
			}
		}
	}
	return out
}
