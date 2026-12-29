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
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/links"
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
	// name is what the environment's variables call it, host its address
	// there, and keys are the variables it offers.
	name, host string
	keys       map[string]bool
	// login is the project's in a shared database, empty in its own.
	login data.Credentials
	// ss is the service whose server holds it.
	ss   svcScope
	conn dbConn
}

func (c *Core) ownPlace(ctx context.Context, ss svcScope) (dataPlace, dbtemplates.Template, error) {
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
	return dataPlace{name: ss.svc.Name, host: ss.svc.Name, keys: keys, ss: ss, conn: conn}, t, nil
}

// sharedPlace is a connection's database in ss.
func (c *Core) sharedPlace(ctx context.Context, ss svcScope, row store.ListEnvironmentConnectionsRow) (dataPlace, error) {
	conn, err := c.dbConnection(ctx, ss)
	if err != nil {
		return dataPlace{}, notRunningErr(ss, err)
	}
	conn.database = row.Data
	all, err := c.shared.Variables([]store.ListEnvironmentConnectionsRow{row})
	if err != nil {
		return dataPlace{}, err
	}
	name := row.DatabaseConnection.Name
	return dataPlace{
		name: name, host: row.DatabaseConnection.Host, keys: shareddb.Offers(ss.svc), ss: ss, conn: conn,
		login: data.Credentials{User: row.DatabaseConnection.Login, Password: all[name]["POSTGRES_PASSWORD"]},
	}, nil
}

// moveIn connects es to ss with a new database that holds what its own
// Postgres named req.From does, and has its services use that one.
func (c *Core) moveIn(ctx context.Context, a Actor, es envScope, ss svcScope, req apitypes.ConnectDatabaseRequest) (store.DatabaseConnection, error) {
	var none store.DatabaseConnection
	if req.Data != "" || req.Service != "" || req.Variable != "" {
		return none, invalid("moving %s in makes a new database, and every service that uses %s uses that one: leave out the data, the service and the variable", req.From, req.From)
	}
	if err := sharedPostgres(ss, "take in a project's own database"); err != nil {
		return none, err
	}
	own, err := c.loadService(ctx, a.OrgID, ServiceRef{es.project.Name, es.env.Name, req.From})
	if err != nil {
		return none, err
	}
	from, t, err := c.ownPlace(ctx, own)
	if err != nil {
		return none, err
	}
	name, err := shareddb.ConnectionName(ctx, c.store.Queries, ss.public(), es.public())
	if err != nil {
		return none, err
	}
	if err := c.canUseInstead(ctx, es, from, dataPlace{name: name, keys: shareddb.Offers(ss.svc)}); err != nil {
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
	var services []string
	outcome := moveUntried
	to, err := c.sharedPlace(ctx, ss, row)
	if err == nil {
		services, outcome, err = c.moveData(ctx, a, es, store.DatabaseMove{ConnectionID: conn.ID, ServiceID: from.ss.svc.ID}, from, to, func(ctx context.Context, dump io.Reader) error {
			d, err := dbimport.Open(dump, t.Backup)
			if err != nil {
				return err
			}
			defer d.Close()
			target := dbimport.Target{Host: ss.svc.Name, Port: to.conn.port, User: to.login.User, Password: to.login.Password, Database: row.Data, New: true}
			if err := c.loadDump(ctx, ss, t, d, target, nil); err != nil {
				return err
			}
			return c.shared.SyncFor(ctx, ss.svc.ID, row.Data)
		})
	}
	ctx = context.WithoutCancel(ctx)
	switch {
	case err == nil:
		c.audit(ctx, a, "database.move", &es.project, &es.env, from.ss.String(),
			fmt.Sprintf("moved into the shared database %s as %s (%s); %s is kept, read only", ss.svc.Name, row.Data, cmp.Or(strings.Join(services, ", "), "no service used it"), from.name))
		return conn, nil
	case outcome == moveDone:
		c.audit(ctx, a, "database.move", &es.project, &es.env, from.ss.String(), fmt.Sprintf("moved into the shared database %s as %s, in part: %v", ss.svc.Name, row.Data, err))
	case outcome == moveBack, outcome == moveUntried:
		err = errors.Join(err, c.undoMoveIn(ctx, ss, row, outcome))
		c.settleLater(ctx, conn.ID)
	}
	return none, conflict("%v", err)
}

// undoMoveIn ends the connection a move in made. What the new database
// holds goes too, now or once its server can be reached, unless a service
// was started with it, which may have written there.
func (c *Core) undoMoveIn(ctx context.Context, ss svcScope, row store.ListEnvironmentConnectionsRow, outcome moveOutcome) error {
	var err error
	if outcome == moveUntried {
		// The move ends with the connection: before a switch, no release
		// starts with the copy until then (notStillCopied).
		err = c.shared.Discard(ctx, ss.public(), row.DatabaseConnection, row.Data)
	} else {
		err = c.shared.Disconnect(ctx, ss.public(), row.DatabaseConnection)
	}
	if err != nil {
		c.log.Error("remove what a failed move left in a shared database", "database", ss.String(), "data", row.Data, "err", err)
	}
	if outcome == moveBack {
		return fmt.Errorf("the copy stays in %s as %s, which no project uses (`dock db delete-data %s %s` deletes it)", ss.svc.Name, row.Data, ss.svc.Name, row.Data)
	}
	return nil
}

// moveOut puts what a project has in a shared database into its own
// Postgres named into, has its services use that one and disconnects it.
func (c *Core) moveOut(ctx context.Context, a Actor, es envScope, ss svcScope, row store.ListEnvironmentConnectionsRow, into string) (apitypes.DatabaseDisconnected, error) {
	out := apitypes.DatabaseDisconnected{Unset: []string{}}
	if err := sharedPostgres(ss, "move a project's data out"); err != nil {
		return out, err
	}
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
	from, err := c.sharedPlace(ctx, ss, row)
	if err != nil {
		return out, err
	}
	own, err := c.loadService(ctx, a.OrgID, ServiceRef{es.project.Name, es.env.Name, into})
	if err != nil {
		return out, err
	}
	to, _, err := c.ownPlace(ctx, own)
	if err != nil {
		return out, err
	}
	if err := c.canUseInstead(ctx, es, from, to); err != nil {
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
	if err != nil {
		return out, err
	}
	var outcome moveOutcome
	out.Moved, outcome, err = c.moveData(ctx, a, es, store.DatabaseMove{ConnectionID: row.DatabaseConnection.ID, ServiceID: to.ss.svc.ID, MovesOut: true}, from, to, func(ctx context.Context, dump io.Reader) error {
		_, err := c.importDump(ctx, a, to.ss, row.Data+" from "+ss.svc.Name, dump)
		return err
	})
	ctx = context.WithoutCancel(ctx)
	if err != nil {
		if outcome == moveDone {
			c.audit(ctx, a, "database.move", &es.project, &es.env, to.ss.String(), fmt.Sprintf("moved %s out of the shared database %s, in part: %v", row.Data, ss.svc.Name, err))
		}
		return out, conflict("%v", err)
	}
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

// moveOutcome is where a move that failed left the data.
type moveOutcome int

const (
	// moveUntried: no service was started with the new place.
	moveUntried moveOutcome = iota
	// moveBack: every service uses the old place again. One that didn't
	// start may have written to the new one.
	moveBack
	// moveDone: services run on the new place, which has what was written
	// since, so there is no way back.
	moveDone
	// moveOpen: Dock doesn't know yet, and settleMoves finds out.
	moveOpen
)

// moveData copies from's data with load and has es's services use to, and
// waits until they do. Writing to from waits meanwhile, and is refused from
// then on. Any error comes with where that leaves the data.
func (c *Core) moveData(ctx context.Context, a Actor, es envScope, move store.DatabaseMove, from, to dataPlace, load func(ctx context.Context, dump io.Reader) error) (services []string, outcome moveOutcome, err error) {
	if err := c.store.StartDatabaseMove(ctx, store.StartDatabaseMoveParams{ConnectionID: move.ConnectionID, ServiceID: move.ServiceID, MovesOut: move.MovesOut}); err != nil {
		return nil, moveUntried, err
	}
	defer func() {
		// Dock settles what is open when it starts again.
		if c.ctx.Err() != nil {
			outcome = moveOpen
			return
		}
		ctx := context.WithoutCancel(ctx)
		if outcome == moveUntried && !move.MovesOut {
			return // undoMoveIn ends it
		}
		if outcome != moveOpen {
			if derr := c.store.EndDatabaseMove(ctx, move.ConnectionID); derr != nil {
				c.log.Error("end a database move", "environment", es.String(), "err", derr)
			}
			return
		}
		c.settleLater(ctx, move.ConnectionID)
	}()
	stays := func(err error) error { return fmt.Errorf("%s stays on %s: %w", es, from.name, err) }
	// No release can start with it from here on (notStillCopied).
	if on, err := c.runningOn(ctx, es, to); err != nil {
		return nil, moveUntried, stays(err)
	} else if len(on) > 0 {
		return nil, moveUntried, stays(fmt.Errorf("%s uses %s, whose data would be replaced", strings.Join(on, ", "), to.name))
	}
	holder, target, err := c.holder(from)
	if err != nil {
		return nil, moveUntried, err
	}
	hold, err := holder.Hold(ctx, target, from.conn.owner)
	if err != nil {
		return nil, moveUntried, stays(err)
	}
	defer hold.End()
	_, into, err := c.holder(to)
	as := to.login
	if as.User == "" {
		as = to.conn.owner
	} else if err == nil {
		// What its login may not set there is better known before the copy.
		var settings []data.Setting
		if settings, err = hold.Settings(ctx); err == nil {
			err = holder.TrySettings(ctx, into, as, settings)
		}
	}
	if err != nil {
		return nil, moveUntried, stays(err)
	}
	if err := c.streamData(ctx, from, to, load); err != nil {
		return nil, moveUntried, stays(err)
	}
	// Whoever asked may leave now.
	ctx = context.WithoutCancel(ctx)
	since, err := c.store.SwitchDatabaseMove(ctx, move.ConnectionID)
	if err != nil {
		return nil, moveUntried, stays(err)
	}
	rest, err := hold.ReadOnly(ctx)
	if err == nil {
		err = holder.PutRest(ctx, into, as, rest)
	}
	tried := false
	if err == nil {
		if services, tried, err = c.useInstead(ctx, a, es, from, to); err == nil {
			err = c.leftBehind(ctx, es, from)
		}
		if err == nil {
			return services, moveDone, nil
		}
	}
	if c.ctx.Err() != nil {
		return nil, moveOpen, err
	}
	hold.End()
	outcome, berr := c.settle(ctx, es, from, to, derefOr(since), func() (dataPlace, error) { return from, nil })
	switch {
	case outcome == moveOpen:
		return nil, outcome, fmt.Errorf("%w. %s is read only until Dock has sorted that out: %w", err, from.name, berr)
	case outcome == moveDone && berr == nil:
		return nil, outcome, fmt.Errorf("%s uses %s now: %w", es, to.name, err)
	case outcome == moveDone:
		return nil, outcome, fmt.Errorf("%w: %w", berr, err)
	case !tried:
		outcome = moveUntried
	}
	return nil, outcome, stays(errors.Join(err, berr))
}

// settle finds out where a move that didn't go through left es's services,
// once from may be read only, and has the variables say the same. When one
// of them ran on to, with a release after since, all of them should, and it
// answers with nil once none is left on from. Otherwise they go back to
// from, which open reaches.
func (c *Core) settle(ctx context.Context, es envScope, from, to dataPlace, since int64, open func() (dataPlace, error)) (moveOutcome, error) {
	on, err := c.ranOn(ctx, es, to, since)
	if err == nil && len(on) == 0 {
		if err = c.pointAt(ctx, es, to, from); err == nil {
			// What was deployed before the variables were back is known now.
			on, err = c.ranOn(ctx, es, to, since)
		}
	}
	if err != nil {
		return moveOpen, err
	}
	if len(on) > 0 {
		if err := c.pointAt(ctx, es, from, to); err != nil {
			return moveOpen, err
		}
		left, err := c.runningOn(ctx, es, from)
		if err != nil {
			return moveOpen, err
		}
		if len(left) == 0 {
			return moveDone, nil
		}
		return moveDone, fmt.Errorf("%s started with %s, which has what was written since, and %s stays read only. Deploy %s again once this is put right", strings.Join(on, ", "), to.name, from.name, strings.Join(left, ", "))
	}
	if from, err = open(); err != nil {
		return moveOpen, err
	}
	holder, target, err := c.holder(from)
	if err == nil {
		err = holder.Writable(ctx, target, from.conn.owner)
	}
	if err != nil {
		return moveOpen, fmt.Errorf("make %s writable again: %w", from.name, err)
	}
	return moveBack, nil
}

// settleLater has settleMoves end the move of a connection, if it is open.
func (c *Core) settleLater(ctx context.Context, connectionID int64) {
	moves, err := c.store.ListDatabaseMoves(ctx)
	if err != nil {
		c.log.Error("settle a database move", "connection", connectionID, "err", err)
		return
	}
	moves = slices.DeleteFunc(moves, func(m store.ListDatabaseMovesRow) bool { return m.DatabaseMove.ConnectionID != connectionID })
	if len(moves) > 0 {
		c.goCounted("settling a database that was moving", func() { c.settleMoves(moves) })
	}
}

// settleMoves ends the moves that nothing knows the outcome of, because
// Dock stopped or a database didn't answer.
func (c *Core) settleMoves(moves []store.ListDatabaseMovesRow) {
	for wait := time.Second; ; wait = min(2*wait, time.Minute) {
		moves = slices.DeleteFunc(moves, func(m store.ListDatabaseMovesRow) bool {
			err := c.settleMove(c.ctx, m)
			if err != nil && c.ctx.Err() == nil {
				c.log.Warn("settle a database move that didn't end", "connection", m.DatabaseConnection.Name, "err", err)
			}
			return err == nil
		})
		if len(moves) == 0 {
			return
		}
		select {
		case <-c.ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (c *Core) settleMove(ctx context.Context, m store.ListDatabaseMovesRow) error {
	move, err := c.store.GetDatabaseMove(ctx, m.DatabaseMove.ConnectionID)
	if store.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	row, err := c.connectionRow(ctx, m.DatabaseConnection)
	if err != nil {
		return err
	}
	ss, err := c.scopeOf(ctx, row.Service.ID)
	if err != nil {
		return err
	}
	own, err := c.scopeOf(ctx, move.ServiceID)
	if err != nil {
		return err
	}
	es, outcome := own.envScope, moveUntried
	if since := move.SwitchedAfter; since != nil {
		// Only the place it goes back to has to run.
		from := dataPlace{name: own.svc.Name, host: own.svc.Name, ss: own}
		to := dataPlace{name: row.DatabaseConnection.Name, host: row.DatabaseConnection.Host, login: data.Credentials{User: row.DatabaseConnection.Login}, ss: ss}
		open := func() (dataPlace, error) { p, _, err := c.ownPlace(ctx, own); return p, err }
		if move.MovesOut {
			from, to = to, from
			open = func() (dataPlace, error) { return c.sharedPlace(ctx, ss, row) }
		}
		outcome, err = c.settle(ctx, es, from, to, *since, open)
		var what string
		switch {
		case outcome == moveOpen && !move.MovesOut && own.svc.ArchivedAt != nil:
			outcome, what = moveDone, fmt.Sprintf("%s was archived while its data moved to %s; both are kept, and %s is read only", from.name, to.name, from.name)
		case outcome == moveOpen:
			return err
		case outcome == moveBack:
			what = "a move that didn't end was undone"
		case err != nil:
			what = fmt.Sprintf("a move from %s to %s ended in part: %v", from.name, to.name, err)
		default:
			what = fmt.Sprintf("moved from %s to %s", from.name, to.name)
			if move.MovesOut {
				if err := c.shared.Disconnect(ctx, ss.public(), row.DatabaseConnection); err != nil {
					c.log.Warn("disconnect a database that moved out", "database", ss.String(), "err", err)
				}
			}
		}
		c.audit(ctx, System, "database.move", &es.project, &es.env, own.String(), what)
	}
	if !move.MovesOut && outcome == moveUntried {
		_ = c.undoMoveIn(ctx, ss, row, outcome)
		if _, err := c.store.GetDatabaseMove(ctx, move.ConnectionID); !store.IsNotFound(err) {
			return cmp.Or(err, conflict("%s is still connected", row.DatabaseConnection.Name))
		}
		return nil
	}
	if err := c.store.EndDatabaseMove(ctx, move.ConnectionID); err != nil {
		return err
	}
	if !move.MovesOut && outcome == moveBack {
		_ = c.undoMoveIn(ctx, ss, row, outcome)
	}
	return nil
}

// notMovingData refuses what a move of es's data is in the way of.
func notMovingData(ctx context.Context, q *store.Queries, es envScope) error {
	moves, err := q.ListDatabaseMoves(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(moves, func(m store.ListDatabaseMovesRow) bool { return m.DatabaseConnection.EnvironmentID == es.env.ID }) {
		return conflict("data of %s is moving to another database; try again when that is done", es)
	}
	return nil
}

// notStillCopied refuses a release of ss with variables env that reach the
// database a move is copying to: what it writes there would be replaced, or
// go when the copy fails.
func notStillCopied(ctx context.Context, q *store.Queries, ss svcScope, env map[string]string) error {
	moves, err := q.ListDatabaseMoves(ctx)
	if err != nil {
		return err
	}
	for _, m := range moves {
		conn := m.DatabaseConnection
		if conn.EnvironmentID != ss.env.ID || m.DatabaseMove.SwitchedAfter != nil {
			continue
		}
		to := dataPlace{name: conn.Name, login: data.Credentials{User: conn.Login}}
		if m.DatabaseMove.MovesOut {
			own, err := q.GetService(ctx, m.DatabaseMove.ServiceID)
			if err != nil {
				return err
			}
			if own.ID == ss.svc.ID {
				continue
			}
			to = dataPlace{name: own.Name, host: own.Name}
		}
		if to.reachedBy(env) {
			return conflict("%s would use %s, which data is still being copied to; deploy it again when that is done", ss, to.name)
		}
	}
	return nil
}

// runningOn are es's services whose active release reaches p. It fails
// while one deploys.
func (c *Core) runningOn(ctx context.Context, es envScope, p dataPlace) ([]string, error) {
	svcs, err := c.store.ListServices(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	var on []string
	for _, s := range svcs {
		if s.ArchivedAt != nil || s.ID == p.ss.svc.ID {
			continue
		}
		if r, err := c.store.GetInFlightRelease(ctx, s.ID); err == nil {
			return nil, deployInProgress(svcScope{es, s}, r)
		} else if !store.IsNotFound(err) {
			return nil, err
		}
		rel, err := c.store.GetActiveRelease(ctx, s.ID)
		if store.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		reaches, err := c.reaches(rel, p)
		if err != nil {
			return nil, err
		}
		if reaches {
			on = append(on, s.Name)
		}
	}
	return on, nil
}

// reaches reports whether a release runs with p.
func (c *Core) reaches(rel store.Release, p dataPlace) (bool, error) {
	cfg, err := c.openConfig(rel)
	if err != nil {
		return false, err
	}
	return p.reachedBy(cfg.Env), nil
}

func (p dataPlace) reachedBy(env map[string]string) bool {
	vars := make([]links.Variable, 0, len(env))
	for k, v := range env {
		if p.login.User != "" && strings.Contains(v, p.login.User) {
			return true
		}
		vars = append(vars, links.Variable{Key: k, Value: v})
	}
	return p.login.User == "" && len(links.Find(map[string]string{p.host: p.name}, vars)) > 0
}

// ranOn are es's services that went live on p with a release after since,
// whether or not that one still serves. It fails while one deploys.
func (c *Core) ranOn(ctx context.Context, es envScope, p dataPlace, since int64) ([]string, error) {
	on, err := c.runningOn(ctx, es, p)
	if err != nil {
		return nil, err
	}
	rels, err := c.store.ListEnvironmentReleasesLiveSince(ctx, store.ListEnvironmentReleasesLiveSinceParams{EnvironmentID: es.env.ID, ID: since})
	if err != nil {
		return nil, err
	}
	for _, rel := range rels {
		if rel.ServiceID == p.ss.svc.ID {
			continue
		}
		reaches, err := c.reaches(rel, p)
		if err != nil {
			return nil, err
		}
		if !reaches {
			continue
		}
		s, err := c.store.GetService(ctx, rel.ServiceID)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(on, s.Name) {
			on = append(on, s.Name)
		}
	}
	return on, nil
}

// leftBehind waits for the deploys of es that others started, and fails
// when a service still runs on from after that.
func (c *Core) leftBehind(ctx context.Context, es envScope, from dataPlace) error {
	svcs, err := c.store.ListServices(ctx, es.env.ID)
	if err != nil {
		return err
	}
	for _, s := range svcs {
		if r, err := c.store.GetInFlightRelease(ctx, s.ID); err == nil {
			if run := c.deploys.get(r.ID); run != nil {
				<-run.done
			}
		}
	}
	left, err := c.runningOn(ctx, es, from)
	if err == nil && len(left) > 0 {
		err = fmt.Errorf("%s was deployed meanwhile and still runs on %s", strings.Join(left, ", "), from.name)
	}
	return err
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
			Name:  from.ss.public().DockerName(node.JobName("move")),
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
func (c *Core) canUseInstead(ctx context.Context, es envScope, from, to dataPlace) error {
	if err := notMovingData(ctx, c.store.Queries, es); err != nil {
		return err
	}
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
	users, err := c.databaseUsers(ctx, []int64{es.env.ID}, map[int64][]store.Service{es.env.ID: svcs}, map[int64][]string{es.env.ID: {from.name}})
	if err != nil {
		return err
	}
	have := users[es.env.ID][to.name]
	if len(have) == 0 && to.ss.svc.ID != 0 {
		if have, err = c.runningOn(ctx, es, to); err != nil {
			return err
		}
	}
	if len(have) > 0 {
		return conflict("%s uses %s, whose data would be replaced", strings.Join(have, ", "), to.name)
	}
	on, err := c.runningOn(ctx, es, from)
	if err != nil {
		return err
	}
	byAddress, err := c.byAddress(ctx, es, svcs, from, to)
	if err != nil {
		return err
	}
	if len(byAddress) > 0 {
		return conflict("%s has the address of %s written out, which Dock can't change: use ${{%s.DATABASE_URL}} there first", strings.Join(byAddress, ", "), from.name, from.name)
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		_, missing, err := c.rewriteReferences(ctx, q, es, from.name, to.name, to.keys)
		if err == nil && len(missing) > 0 {
			err = invalid("%s uses %s's %s, which %s doesn't have; use its DATABASE_URL instead", es, from.name, strings.Join(missing, ", "), to.name)
		}
		if err != nil {
			return err
		}
		staged, err := c.pendingChanges(ctx, q, es, false)
		if err != nil {
			return err
		}
		if on = slices.DeleteFunc(on, func(s string) bool { return slices.Contains(staged.Affected, s) }); len(on) > 0 {
			return conflict("%s runs with %s, though its variables don't say so: deploy it again first", strings.Join(on, ", "), from.name)
		}
		return errDryRun
	})
	if errors.Is(err, errDryRun) {
		return nil
	}
	return err
}

// byAddress are the variables, as service.KEY, that name p's address
// themselves, whatever they refer to besides. Those of p's own service and
// of but's are left out.
func (c *Core) byAddress(ctx context.Context, es envScope, svcs []store.Service, p, but dataPlace) ([]string, error) {
	names := map[int64]string{}
	for _, s := range svcs {
		if s.ArchivedAt == nil && s.ID != p.ss.svc.ID && s.ID != but.ss.svc.ID {
			names[s.ID] = s.Name
		}
	}
	rows, err := c.store.ListVariables(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	var vars []links.Variable
	for _, v := range rows {
		name := ""
		if v.ServiceID != nil {
			if name = names[*v.ServiceID]; name == "" {
				continue
			}
		}
		val, err := c.openValue(v.Value, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
		if err != nil {
			return nil, err
		}
		if val != nil {
			without := refRe.ReplaceAllStringFunc(*val, func(m string) string {
				if refRe.FindStringSubmatch(m)[1] == links.Shared {
					return m
				}
				return ""
			})
			vars = append(vars, links.Variable{Service: name, Key: v.Key, Value: without})
		}
	}
	var out []string
	for _, l := range links.Find(map[string]string{p.host: p.name}, vars) {
		for _, key := range l.Variables {
			out = append(out, cmp.Or(l.From, links.Shared)+"."+key)
		}
	}
	return out, nil
}

// useInstead has es's services use to in place of from, and waits until
// they do. It names them, and says whether any was started with it.
func (c *Core) useInstead(ctx context.Context, a Actor, es envScope, from, to dataPlace) (services []string, tried bool, err error) {
	if err := c.store.Tx(ctx, func(q *store.Queries) error {
		staged, err := c.pendingChanges(ctx, q, es, false)
		if err != nil {
			return err
		}
		if staged.Count > 0 {
			return conflict("changes were staged while it was copied, which would go live with it; apply or discard them, then move it again")
		}
		_, _, err = c.rewriteReferences(ctx, q, es, from.name, to.name, to.keys)
		return err
	}); err != nil {
		return nil, false, err
	}
	services, err = c.applyAndWait(ctx, a, es)
	return services, true, err
}

// pointAt has every live and staged reference to the database from name to
// instead, but not in the variables of from and to themselves, without a
// deploy: for services that run on to already, or will with their next one.
func (c *Core) pointAt(ctx context.Context, es envScope, from, to dataPlace) error {
	return c.store.Tx(ctx, func(q *store.Queries) error {
		return c.rewriteVariables(ctx, q, es, func(v store.Variable, val string) string {
			if id := v.ServiceID; id != nil && (*id == from.ss.svc.ID || *id == to.ss.svc.ID) {
				return val
			}
			return links.Repoint(val, from.name, to.name)
		})
	})
}

// rewriteVariables stores what rewrite makes of every live and staged value
// of the environment's variables, without a deploy. A staged value that
// becomes the live one is staged no more.
func (c *Core) rewriteVariables(ctx context.Context, q *store.Queries, es envScope, rewrite func(v store.Variable, val string) string) error {
	vars, err := q.ListVariables(ctx, es.env.ID)
	if err != nil {
		return err
	}
	for _, v := range vars {
		aad := variableAAD(v.EnvironmentID, v.ServiceID, v.Key)
		changed := false
		apply := func(sealed []byte) (string, []byte, error) {
			val, err := c.openValue(sealed, aad, v.Key)
			if err != nil || val == nil {
				return "", sealed, err
			}
			next := rewrite(v, *val)
			if next == *val {
				return next, sealed, nil
			}
			changed = true
			sealed, err = c.box.Seal([]byte(next), aad)
			return next, sealed, err
		}
		live, sealed, err := apply(v.Value)
		if err != nil {
			return err
		}
		staged, pending, err := apply(v.PendingValue)
		if err != nil {
			return err
		}
		if !changed {
			continue
		}
		state := v.Pending
		if state == "set" && sealed != nil && staged == live {
			state, pending = "", nil
		}
		if err := q.RestoreVariable(ctx, store.RestoreVariableParams{Value: sealed, Pending: state, PendingValue: pending, UpdatedAt: now(), ID: v.ID}); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) applyAndWait(ctx context.Context, a Actor, es envScope) (services []string, err error) {
	applied, err := c.applyEnv(ctx, a, es, nil)
	if err != nil {
		return nil, err
	}
	services = []string{}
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
