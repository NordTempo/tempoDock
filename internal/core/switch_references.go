package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/shareddb"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/dbcopy"
	"github.com/NordTempo/tempoDock/internal/dbimport"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

var errDryRun = errors.New("dry run")

// SwitchReferences rewrites every ${{from.KEY}} reference in the
// environment's variables (shared and every service's but from's and
// to's own) to ${{to.KEY}} and applies it, so the services using from
// get config releases (ADR 0061): "use the restored database", and the
// same to switch back. It stages and applies like `dock env set --apply`,
// so it refuses while the environment has other staged changes, which
// would go live with it. to must be a live service of the environment
// with every key referenced, and not one whose restore is still running
// or failed (restore.Service.Holds): that one doesn't hold the data. With DryRun nothing changes and Services
// says who would. Scope: deploy.
func (c *Core) SwitchReferences(ctx context.Context, a Actor, ref ServiceRef, req apitypes.SwitchReferencesRequest) (apitypes.SwitchReferencesResult, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "switching references")
	if err != nil {
		return apitypes.SwitchReferencesResult{}, err
	}
	if err := notArchived(ss.project); err != nil {
		return apitypes.SwitchReferencesResult{}, err
	}
	if err := c.notMoving(ctx, ss.envScope, "switch references"); err != nil {
		return apitypes.SwitchReferencesResult{}, err
	}
	toName := strings.TrimSpace(req.To)
	if toName == ss.svc.Name {
		return apitypes.SwitchReferencesResult{}, invalid("the references already point at %s; give another service to switch to", ss.svc.Name)
	}
	to, err := c.loadService(ctx, a.OrgID, ServiceRef{ref.Project, ref.Environment, toName})
	if err != nil {
		return apitypes.SwitchReferencesResult{}, err
	}

	if err := c.restores.Holds(ctx, to.public()); err != nil {
		return apitypes.SwitchReferencesResult{}, err
	}
	if to.svc.ArchivedAt != nil || to.svc.Staged != "" {
		return apitypes.SwitchReferencesResult{}, invalid("service %s isn't live; switch to a running service of %s", to, ss.envScope)
	}
	out := apitypes.SwitchReferencesResult{From: ss.svc.Name, To: toName, Services: []string{}, Releases: []apitypes.ServiceRelease{}}
	changed := 0
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		staged, err := c.pendingChanges(ctx, q, ss.envScope, false)
		if err != nil {
			return err
		}
		if staged.Count > 0 {
			return conflict("%s has %d staged changes, which would go live with the switch; apply or discard them first (`dock apply`, `dock discard`)", ss.envScope, staged.Count)
		}
		vars, err := q.ListVariables(ctx, ss.env.ID)
		if err != nil {
			return err
		}
		has := map[string]bool{}
		for _, v := range vars {
			if v.ServiceID != nil && *v.ServiceID == to.svc.ID && v.Value != nil {
				has[v.Key] = true
			}
		}
		var missing []string
		if changed, missing, err = c.rewriteReferences(ctx, q, ss.envScope, ss.svc.Name, toName, has); err != nil {
			return err
		}
		if len(missing) > 0 {
			return invalid("%s has no variable %s, which the environment references on %s; set it on %s first, or switch to another service",
				to, strings.Join(missing, ", "), ss.svc.Name, toName)
		}
		if changed == 0 {
			return nil
		}
		after, err := c.pendingChanges(ctx, q, ss.envScope, false)
		if err != nil {
			return err
		}
		out.Services = append(out.Services, after.Affected...)
		if req.DryRun {
			return errDryRun
		}
		return nil
	})
	if errors.Is(err, errDryRun) || (err == nil && (req.DryRun || changed == 0)) {
		return out, nil
	}
	if err != nil {
		return apitypes.SwitchReferencesResult{}, err
	}
	c.audit(ctx, a, "service.switch_references", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("switched %d references from %s to %s (%s)", changed, ss.svc.Name, toName, strings.Join(out.Services, ", ")))
	applied, err := c.applyEnv(ctx, a, ss.envScope, nil)
	if err != nil {
		return out, err
	}
	for _, r := range applied.Releases {
		out.Releases = append(out.Releases, apitypes.ServiceRelease{Service: r.Service, Number: r.Number})
	}
	return out, nil
}

// rewriteReferences stages ${{to.KEY}} for every ${{from.KEY}} in an
// environment's variables, but not in those of from and to themselves. A
// variable with a staged value changes that, and one that gets its live
// value back is staged no more. missing are the keys that to doesn't have.
func (c *Core) rewriteReferences(ctx context.Context, q *store.Queries, es envScope, from, to string, has map[string]bool) (changed int, missing []string, err error) {
	svcs, err := q.ListServices(ctx, es.env.ID)
	if err != nil {
		return 0, nil, err
	}
	vars, err := q.ListVariables(ctx, es.env.ID)
	if err != nil {
		return 0, nil, err
	}
	live := map[int64]bool{}
	for _, s := range svcs {
		live[s.ID] = s.ArchivedAt == nil && s.Name != from && s.Name != to
	}
	for _, v := range vars {
		sealed := v.Value
		if v.PendingValue != nil {
			sealed = v.PendingValue
		}
		if v.ServiceID != nil && !live[*v.ServiceID] {
			continue
		}
		val, err := c.openValue(sealed, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
		if err != nil {
			return changed, missing, err
		}
		if val == nil {
			continue
		}
		hit := false
		next := refRe.ReplaceAllStringFunc(*val, func(m string) string {
			sub := refRe.FindStringSubmatch(m)
			if sub[1] != from {
				return m
			}
			hit = true
			if !has[sub[2]] && !slices.Contains(missing, sub[2]) {
				missing = append(missing, sub[2])
			}
			return "${{" + to + "." + sub[2] + "}}"
		})
		if !hit {
			continue
		}
		if err := c.stageSet(ctx, q, es.env.ID, v.ServiceID, v.Key, next); err != nil {
			return changed, missing, err
		}
		changed++
	}
	slices.Sort(missing)
	return changed, missing, nil
}

// dataPlace is a Postgres database that data moves from or to: that of a
// project's own service, or a project's in a shared database.
type dataPlace struct {
	// name is what the environment's variables call it, and keys are the
	// variables it offers.
	name string
	keys map[string]bool
	// ss is the service whose server holds it.
	ss   svcScope
	conn dbConn
}

func (c *Core) ownPlace(ctx context.Context, a Actor, es envScope, name string) (dataPlace, dbtemplates.Template, error) {
	ss, err := c.loadService(ctx, a.OrgID, ServiceRef{es.project.Name, es.env.Name, name})
	if err != nil {
		return dataPlace{}, dbtemplates.Template{}, err
	}
	t, err := importTemplate(ss)
	if err != nil {
		return dataPlace{}, t, err
	}
	if t.Backup != apitypes.BackupPostgres {
		return dataPlace{}, t, invalid("%s isn't a Postgres", ss)
	}
	conn, err := c.dbConnection(ctx, ss)
	if err != nil {
		return dataPlace{}, t, notRunningErr(ss, err)
	}
	env, err := c.activeEnv(ctx, ss)
	if err != nil {
		return dataPlace{}, t, err
	}
	keys := map[string]bool{}
	for k := range env {
		keys[k] = true
	}
	return dataPlace{name: name, keys: keys, ss: ss, conn: conn}, t, nil
}

// sharedPlace is a connection's database in ss, with the login the project
// has there.
func (c *Core) sharedPlace(ctx context.Context, ss svcScope, row store.ListEnvironmentConnectionsRow) (dataPlace, dbimport.Target, error) {
	conn, err := c.dbConnection(ctx, ss)
	if err != nil {
		return dataPlace{}, dbimport.Target{}, notRunningErr(ss, err)
	}
	all, err := c.shared.Variables([]store.ListEnvironmentConnectionsRow{row})
	if err != nil {
		return dataPlace{}, dbimport.Target{}, err
	}
	offers := all[row.DatabaseConnection.Name]
	keys := map[string]bool{}
	for k := range offers {
		keys[k] = true
	}
	conn.database = row.Data
	return dataPlace{name: row.DatabaseConnection.Name, keys: keys, ss: ss, conn: conn},
		dbimport.Target{Host: ss.svc.Name, Port: conn.port, User: offers["POSTGRES_USER"], Password: offers["POSTGRES_PASSWORD"], Database: row.Data, New: true}, nil
}

// moveIn connects es to ss with a new database that holds what its own
// Postgres named req.From does, and has its services use that one.
func (c *Core) moveIn(ctx context.Context, a Actor, es envScope, ss svcScope, req apitypes.ConnectDatabaseRequest) (store.DatabaseConnection, error) {
	var none store.DatabaseConnection
	if req.Data != "" || req.Service != "" || req.Variable != "" {
		return none, invalid("moving %s in makes a new database, and every service that uses %s uses that one: leave out the data, the service and the variable", req.From, req.From)
	}
	from, t, err := c.ownPlace(ctx, a, es, req.From)
	if err != nil {
		return none, err
	}
	if err := c.canUseInstead(ctx, es, from.name, dataPlace{name: ss.svc.Name, keys: shareddb.Offers}); err != nil {
		return none, err
	}
	if err := c.claimWhere(ctx, from.ss, 0, conflict("a backup, snapshot or restore of %s is running; wait for it to finish", from.ss), "move it"); err != nil {
		return none, err
	}
	defer c.claims.Release(from.ss.svc.ID)
	conn, err := c.shared.Connect(ctx, ss.public(), es.public(), shareddb.Request{Limit: req.Limit, By: a.Name})
	if err != nil {
		return none, err
	}
	row, err := c.connectionRow(ctx, conn)
	if err != nil {
		return none, err
	}
	to, login, err := c.sharedPlace(ctx, ss, row)
	var services []string
	if err == nil {
		services, err = c.moveData(ctx, a, es, from, to, func(ctx context.Context, dump io.Reader) error {
			d, err := dbimport.Open(dump, t.Backup)
			if err != nil {
				return err
			}
			defer d.Close()
			if err := c.loadDump(ctx, ss, t, d, login, nil); err != nil {
				return err
			}
			return c.shared.Sync(ctx, ss.svc.ID)
		})
	}
	if err != nil {
		ctx = context.WithoutCancel(ctx)
		if uerr := errors.Join(c.shared.Disconnect(ctx, ss.public(), conn), c.shared.DeleteData(ctx, ss.public(), row.Data)); uerr != nil {
			c.log.Error("remove what a failed move left in a shared database", "database", ss.String(), "data", row.Data, "err", uerr)
		}
		return none, conflict("%s stays on %s: %v", es, from.name, err)
	}
	c.audit(context.WithoutCancel(ctx), a, "database.move", &es.project, &es.env, from.ss.String(),
		fmt.Sprintf("moved into the shared database %s as %s (%s); %s is kept, read only", ss.svc.Name, row.Data, cmp.Or(strings.Join(services, ", "), "no service used it"), from.name))
	return conn, nil
}

// moveOut puts what a project has in a shared database into its own
// Postgres named into, has its services use that one and disconnects it.
func (c *Core) moveOut(ctx context.Context, a Actor, es envScope, ss svcScope, row store.ListEnvironmentConnectionsRow, into string) (apitypes.DatabaseDisconnected, error) {
	out := apitypes.DatabaseDisconnected{Unset: []string{}}
	if row.DatabaseConnection.Access != string(apitypes.DatabaseOwner) {
		return out, invalid("%s is another project's data, which %s only uses", row.Data, es)
	}
	conns, err := c.store.ListDatabaseConnections(ctx, ss.svc.ID)
	if err != nil {
		return out, err
	}
	if slices.ContainsFunc(conns, func(o store.ListDatabaseConnectionsRow) bool {
		return o.DatabaseConnection.DatabaseID == row.DatabaseConnection.DatabaseID && o.DatabaseConnection.ID != row.DatabaseConnection.ID
	}) {
		return out, conflict("other projects use %s too, and can't once it left %s: disconnect them first (`dock db connections %s` lists them)", row.Data, ss.svc.Name, ss.svc.Name)
	}
	from, _, err := c.sharedPlace(ctx, ss, row)
	if err != nil {
		return out, err
	}
	to, _, err := c.ownPlace(ctx, a, es, into)
	if err != nil {
		return out, err
	}
	if err := c.canUseInstead(ctx, es, from.name, to); err != nil {
		return out, err
	}
	if err := c.claimWhere(ctx, ss, 0, conflict("a backup or restore of %s is running; wait for it to finish", ss), "move data out of it"); err != nil {
		return out, err
	}
	defer c.claims.Release(ss.svc.ID)
	// It may be one that was moved in before.
	holder, target, err := c.holder(to)
	if err == nil {
		err = holder.Writable(ctx, target, to.conn.owner)
	}
	if err == nil {
		out.Moved, err = c.moveData(ctx, a, es, from, to, func(ctx context.Context, dump io.Reader) error {
			_, err := c.importDump(ctx, a, to.ss, row.Data+" from "+ss.svc.Name, dump)
			return err
		})
	}
	if err != nil {
		return out, conflict("%s stays on %s: %v", es, ss.svc.Name, err)
	}
	ctx = context.WithoutCancel(ctx)
	c.audit(ctx, a, "database.move", &es.project, &es.env, to.ss.String(),
		fmt.Sprintf("moved %s out of the shared database %s (%s); what it held there is kept", row.Data, ss.svc.Name, cmp.Or(strings.Join(out.Moved, ", "), "no service used it")))
	if err := c.shared.Disconnect(ctx, ss.public(), row.DatabaseConnection); err != nil {
		out.Note = fmt.Sprintf("Dock couldn't end the password on %s yet and keeps trying: %v", ss.svc.Name, err)
	}
	return out, nil
}

func (c *Core) connectionRow(ctx context.Context, conn store.DatabaseConnection) (store.ListEnvironmentConnectionsRow, error) {
	rows, err := c.store.ListEnvironmentConnections(ctx, conn.EnvironmentID)
	if err != nil {
		return store.ListEnvironmentConnectionsRow{}, err
	}
	for _, r := range rows {
		if r.DatabaseConnection.ID == conn.ID {
			return r, nil
		}
	}
	return store.ListEnvironmentConnectionsRow{}, conflict("%s was disconnected meanwhile", conn.Name)
}

func (c *Core) holder(p dataPlace) (data.Holder, data.Target, error) {
	engine, _ := detectDatabase(p.ss.svc)
	for _, e := range c.data {
		if h, ok := e.(data.Holder); ok && e.Kind() == engine {
			return h, data.Target{ServiceID: p.ss.svc.ID, Dial: c.dial(p.conn), Database: p.conn.database}, nil
		}
	}
	return nil, data.Target{}, invalid("Dock can't move the data of %s", p.ss)
}

// moveData copies from's data with load and has es's services use to, and
// waits until they do. Writing to from waits meanwhile, and is refused
// from then on. When anything fails, a deploy too, they use from again.
func (c *Core) moveData(ctx context.Context, a Actor, es envScope, from, to dataPlace, load func(ctx context.Context, dump io.Reader) error) (services []string, err error) {
	holder, target, err := c.holder(from)
	if err != nil {
		return nil, err
	}
	hold, err := holder.Hold(ctx, target, from.conn.owner)
	if err != nil {
		return nil, err
	}
	defer hold.End()
	if err := c.streamData(ctx, from, to, load); err != nil {
		return nil, err
	}
	// Whoever asked may leave now.
	ctx = context.WithoutCancel(ctx)
	if err = hold.ReadOnly(ctx); err == nil {
		if services, err = c.useInstead(ctx, a, es, from.name, to); err == nil {
			return services, nil
		}
	}
	hold.End()
	if werr := holder.Writable(ctx, target, from.conn.owner); werr != nil {
		err = errors.Join(err, fmt.Errorf("%s is still read only: %w", from.name, werr))
	}
	if _, berr := c.useInstead(ctx, a, es, to.name, from); berr != nil {
		err = errors.Join(err, fmt.Errorf("not every service is back on %s: %w", from.name, berr))
	}
	return nil, err
}

// streamData runs a dump of from into load, which gets an error in place
// of the end when the dump fails. Only a Postgres of the project's own can
// make the extension vector: a shared one has it, or never will.
func (c *Core) streamData(ctx context.Context, from, to dataPlace, load func(ctx context.Context, dump io.Reader) error) error {
	rt, err := c.runtimeFor(from.ss.env.ServerID)
	if err != nil {
		return err
	}
	image := dbtemplates.JobImage(from.ss.svc)
	if err := c.jobrun.EnsureImage(ctx, from.ss.env.ServerID, rt, image); err != nil {
		return err
	}
	env := map[string]string{
		"PGHOST": from.ss.svc.Name, "PGPORT": strconv.Itoa(from.conn.port), "PGUSER": from.conn.owner.User, "PGPASSWORD": from.conn.owner.Password,
		"PGDATABASE": from.conn.database, "PGOPTIONS": restic.PostgresOptions,
	}
	if to.ss.project.Kind == string(apitypes.ProjectDatabase) || to.ss.svc.Template != string(apitypes.TemplatePgvector) {
		env["DOCK_WITHOUT"] = "vector"
	}
	var (
		wg      sync.WaitGroup
		dumpErr error
		loaded  atomic.Bool
		out     tail
	)
	pr, pw := io.Pipe()
	goErr(&wg, c.log, "reading a database that moves", &dumpErr, func() (err error) {
		defer func() { _ = pw.CloseWithError(cmp.Or(err, io.EOF)) }()
		res, err := rt.RunJob(ctx, node.JobSpec{
			Name:  from.ss.public().DockerName(fmt.Sprintf("move_%d", now().UnixNano())),
			Image: image, Labels: c.labels(from.ss, 0), Env: env, Script: dbcopy.PostgresStream, Network: from.ss.public().Network(),
			Resources: node.Resources{MemoryBytes: jobrun.MemoryMB << 20, NanoCPUs: 1e9},
			Stream:    &node.JobStream{Stdout: pw, Stderr: &out},
		})
		switch {
		case loaded.Load():
			// The load ended first and says why.
			return nil
		case err != nil:
			return fmt.Errorf("read %s: %w", from.name, c.nodeErr(from.ss.env.ServerID, err))
		case res.ExitCode != 0:
			return fmt.Errorf("read %s: exit code %d%s", from.name, res.ExitCode, jobrun.WithOutput(jobrun.Mask(env, cmp.Or(out.String(), res.Output))))
		}
		return nil
	})
	loadErr := load(ctx, pr)
	loaded.Store(true)
	_ = pr.Close()
	wg.Wait()
	return cmp.Or(dumpErr, loadErr)
}

// canUseInstead checks that es's services can use to in place of from, and
// that nothing else goes live with that.
func (c *Core) canUseInstead(ctx context.Context, es envScope, from string, to dataPlace) error {
	staged, err := c.pendingChanges(ctx, c.store.Queries, es, false)
	if err != nil {
		return err
	}
	if staged.Count > 0 {
		return conflict("%s has %d staged changes, which would go live with the move; apply or discard them first (`dock apply`, `dock discard`)", es, staged.Count)
	}
	svcs, err := c.store.ListServices(ctx, es.env.ID)
	if err != nil {
		return err
	}
	for _, s := range svcs {
		if r, err := c.store.GetInFlightRelease(ctx, s.ID); err == nil {
			return deployInProgress(svcScope{es, s}, r)
		}
	}
	using, err := c.variablesUsing(ctx, es, from)
	if err != nil {
		return err
	}
	users, err := c.databaseUsers(ctx, []int64{es.env.ID}, map[int64][]store.Service{es.env.ID: svcs}, map[int64][]string{es.env.ID: {from}})
	if err != nil {
		return err
	}
	if have := users[es.env.ID][to.name]; len(have) > 0 {
		return conflict("%s uses %s, whose data would be replaced", strings.Join(have, ", "), to.name)
	}
	byAddress := slices.DeleteFunc(slices.Clone(users[es.env.ID][from]), func(s string) bool { return using[""] != nil || using[s] != nil })
	if len(byAddress) > 0 {
		return conflict("%s reaches %s by its address, which Dock can't change: use a variable like ${{%s.DATABASE_URL}} there first", strings.Join(byAddress, ", "), from, from)
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		_, missing, err := c.rewriteReferences(ctx, q, es, from, to.name, to.keys)
		if err == nil && len(missing) > 0 {
			err = invalid("%s uses %s's %s, which %s doesn't have; use its DATABASE_URL instead", es, from, strings.Join(missing, ", "), to.name)
		}
		return cmp.Or(err, errDryRun)
	})
	if errors.Is(err, errDryRun) {
		return nil
	}
	return err
}

// useInstead has es's services use to in place of from, and waits until
// they do. It names them.
func (c *Core) useInstead(ctx context.Context, a Actor, es envScope, from string, to dataPlace) ([]string, error) {
	if err := c.store.Tx(ctx, func(q *store.Queries) error {
		_, _, err := c.rewriteReferences(ctx, q, es, from, to.name, to.keys)
		return err
	}); err != nil {
		return nil, err
	}
	applied, err := c.applyEnv(ctx, a, es, nil)
	if err != nil {
		return nil, err
	}
	services := []string{}
	var errs []error
	if len(applied.Skipped) > 0 {
		errs = append(errs, fmt.Errorf("a deploy of %s started meanwhile", strings.Join(applied.Skipped, ", ")))
	}
	for _, r := range applied.Releases {
		services = append(services, r.Service)
		if run := c.deploys.get(r.ID); run != nil {
			<-run.done
		}
		rel, err := c.store.GetRelease(ctx, r.ID)
		if err != nil {
			errs = append(errs, err)
		} else if s := apitypes.ReleaseStatus(rel.Status); s != apitypes.ReleaseActive && s != apitypes.ReleaseSuperseded {
			errs = append(errs, fmt.Errorf("release %d of %s didn't start with it: %s", r.Number, r.Service, cmp.Or(rel.Error, rel.Status)))
		}
	}
	return services, errors.Join(errs...)
}
