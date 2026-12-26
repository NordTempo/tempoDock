package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

func init() { recheckLive = sameLive }

// uncheckedLive is in the context of a test that counts reads.
type uncheckedLive struct{}

// sameLive fails when what l kept isn't what the transaction reads now.
func sameLive(ctx context.Context, l *liveVars) error {
	if ctx.Value(uncheckedLive{}) != nil {
		return nil
	}
	now := l.c.liveVars(l.q, l.es)
	if err := now.load(ctx); err != nil {
		return err
	}
	kept, keptBroken := l.r.services(l.svcs)
	stored, storedBroken := now.r.services(now.svcs)
	if !reflect.DeepEqual(kept, stored) || !slices.Equal(slices.Sorted(maps.Keys(keptBroken)), slices.Sorted(maps.Keys(storedBroken))) {
		return errors.New("variables, a port or the services changed in this transaction without liveVars.changed")
	}
	return nil
}

// releaseEnv is what ref's newest release runs with.
func (h *harness) releaseEnv(ref ServiceRef) map[string]string {
	h.t.Helper()
	ss, err := h.c.serviceFor(h.ctx, testSystem, ref, apitypes.ScopeRead, "testing")
	if err != nil {
		h.t.Fatal(err)
	}
	rels, err := h.store.ListReleases(h.ctx, store.ListReleasesParams{ServiceID: ss.svc.ID, Limit: 1})
	if err != nil || len(rels) == 0 {
		h.t.Fatalf("releases of %s: %d, %v", ref, len(rels), err)
	}
	cfg, err := h.c.openConfig(rels[0])
	if err != nil {
		h.t.Fatal(err)
	}
	return cfg.Env
}

// The changes of a service that is skipped stay staged, so what deploys
// after it in the same apply refers to its live values, not to those the
// apply had put live before it met the deploy.
func TestApplyAfterSkippedServiceUsesItsLiveValues(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	busy := h.service("busy", apitypes.CreateServiceRequest{Port: 3000})
	web := h.service("web", apitypes.CreateServiceRequest{})
	env := busy.Env()
	h.set(env, "", map[string]string{"REGION": "one"}, false)
	h.set(env, "busy", map[string]string{"TOKEN": "live"}, false)
	h.set(env, "web", map[string]string{"UP": "${{busy.TOKEN}}:${{busy.PORT}} ${{shared.REGION}}"}, true)
	h.deploy(busy, "app:1")
	h.deploy(web, "app:1")

	release := h.rt.HoldHealthChecks()
	defer release()
	rel, err := h.c.DeployImage(h.ctx, testSystem, busy, apitypes.DeployImageRequest{Image: "app:2"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(busy, rel.Number, apitypes.ReleaseHealthChecking)
	h.set(env, "", map[string]string{"REGION": "two"}, false)
	h.set(env, "busy", map[string]string{"TOKEN": "staged"}, false)
	if _, err := h.c.UpdateService(h.ctx, testSystem, busy, apitypes.UpdateServiceRequest{Port: new(4000)}); err != nil {
		t.Fatal(err)
	}

	applied, err := h.c.ApplyChanges(h.ctx, testSystem, env)
	release()
	if err != nil || len(applied.Skipped) != 1 || len(applied.Releases) != 1 {
		t.Fatalf("applied = %+v, %v", applied, err)
	}
	if got := h.releaseEnv(web)["UP"]; got != "live:3000 two" {
		t.Fatalf("web refers to %q", got)
	}
	h.wait(web, applied.Releases[0].Number)
	h.wait(busy, rel.Number)
}

// A service that refers to one the same apply archives doesn't deploy
// with the archived one's values: nothing is applied.
func TestApplyRefusesReferenceToServiceItArchives(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	old := h.service("old", apitypes.CreateServiceRequest{})
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.set(old.Env(), "web", map[string]string{"UP": "${{old.DOCK_PRIVATE_DOMAIN}} ${{shared.REGION}}"}, false)
	h.set(old.Env(), "", map[string]string{"REGION": "one"}, true)
	h.deploy(web, "app:1")
	ss, err := h.c.serviceFor(h.ctx, testSystem, old, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetServiceStaged(h.ctx, store.SetServiceStagedParams{Staged: "archive", ID: ss.svc.ID}); err != nil {
		t.Fatal(err)
	}
	h.set(old.Env(), "", map[string]string{"REGION": "two"}, false)

	if _, err := h.c.ApplyChanges(h.ctx, testSystem, old.Env()); err == nil || !strings.Contains(err.Error(), `there is no service "old"`) {
		t.Fatalf("apply: %v", err)
	}
	if p, err := h.c.GetChanges(h.ctx, testSystem, old.Env(), false); err != nil || p.Count != 2 {
		t.Fatalf("still staged: %+v, %v", p, err)
	}
}

// A port from dock.toml is only its own service's: the others, before and
// after it in the same apply, see the port setting.
func TestApplyKeepsRepoPortToItsService(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	api := h.service("api", apitypes.CreateServiceRequest{})
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	zed := h.service("zed", apitypes.CreateServiceRequest{})
	h.set(web.Env(), "", map[string]string{"REGION": "one"}, false)
	h.set(web.Env(), "api", map[string]string{"UP": "${{web.PORT}} ${{shared.REGION}}"}, false)
	h.set(web.Env(), "web", map[string]string{"UP": "${{api.UP}}"}, false)
	h.set(web.Env(), "zed", map[string]string{"UP": "${{api.UP}}"}, true)
	h.deploy(api, "app:1")
	h.deploySource(web, map[string]string{"Dockerfile": "FROM scratch\n", "dock.toml": "[deploy]\nport = 4000\n"})
	h.deploy(zed, "app:1")

	es, err := h.c.loadEnv(h.ctx, 1, web.Env())
	if err != nil {
		t.Fatal(err)
	}
	live := h.c.liveVars(h.store.Queries, es)
	for _, s := range []struct {
		store.Service
		want string
	}{{store.Service{Name: "web", Port: 4000}, "4000 one"}, {store.Service{Name: "zed"}, "3000 one"}} {
		if vars, err := live.service(h.ctx, s.Service); err != nil || vars["UP"] != s.want {
			t.Errorf("%s: UP = %q, %v, want %q", s.Name, vars["UP"], err, s.want)
		}
	}

	applied := h.set(web.Env(), "", map[string]string{"REGION": "two"}, true)
	if applied.Applied == nil || len(applied.Applied.Releases) != 3 {
		t.Fatalf("applied = %+v", applied)
	}
	for ref, want := range map[ServiceRef]string{api: "3000 two", web: "4000 two", zed: "3000 two"} {
		if got := h.releaseEnv(ref)["UP"]; got != want {
			t.Errorf("%s: UP = %q, want %q", ref, got, want)
		}
	}
}

// countReads counts how often a transaction lists the variables.
type countReads struct {
	*sql.Tx
	variables int
}

func (d *countReads) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, "name: ListVariables ") {
		d.variables++
	}
	return d.Tx.QueryContext(ctx, query, args...)
}

// However many services a transaction releases, it reads and decrypts the
// environment's variables once.
func TestReleasesOfOneTransactionReadVariablesOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var first ServiceRef
	for i := range 5 {
		first = h.service(fmt.Sprintf("svc-%d", i), apitypes.CreateServiceRequest{})
		h.set(first.Env(), first.Service, map[string]string{"KEY": "value"}, true)
		h.deploy(first, "app:1")
	}
	ss, err := h.c.serviceFor(h.ctx, testSystem, first, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := h.store.DB.BeginTx(h.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	db := &countReads{Tx: tx}
	q := store.New(db)
	// Nothing equals no variables before, so every other service is released.
	ctx := context.WithValue(h.ctx, uncheckedLive{}, true)
	deps, err := h.c.queueDependents(ctx, q, testSystem, ss, nil, h.c.liveVars(q, ss.envScope))
	if err != nil || len(deps) != 4 {
		t.Fatalf("released %d, %v", len(deps), err)
	}
	if db.variables != 1 {
		t.Errorf("read the environment's variables %d times", db.variables)
	}
}
