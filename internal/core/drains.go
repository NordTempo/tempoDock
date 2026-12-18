package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/logdrains"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Log drains (ADR 0046, internal/core/logdrains). Admins of the project
// add them; the URL, headers and token are sealed like alert channels.
// While an environment has a drain, the control plane follows each of
// its running service containers and hands every line to each drain
// (drains_deliver.go). Nothing runs for an environment without one.

// ListLogDrains lists an environment's drains with how their delivery
// goes, without their secrets. Scope: read.
func (c *Core) ListLogDrains(ctx context.Context, a Actor, ref EnvRef) ([]apitypes.LogDrain, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeRead, "listing log drains")
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListLogDrains(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.LogDrain, len(rows))
	for i, r := range rows {
		out[i] = c.toLogDrain(r)
	}
	return out, nil
}

// AddLogDrain adds a drain to an environment and starts sending its
// services' output there. Scope: admin.
func (c *Core) AddLogDrain(ctx context.Context, a Actor, ref EnvRef, req apitypes.AddLogDrainRequest) (apitypes.LogDrain, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeAdmin, "adding log drains")
	if err != nil {
		return apitypes.LogDrain{}, err
	}
	name := req.Name
	if name == "" {
		name = string(req.Kind)
	}
	if err := validName("log drain", name); err != nil {
		return apitypes.LogDrain{}, err
	}
	cfg, target, err := c.logDrains.svc.Settings(req)
	if err != nil {
		return apitypes.LogDrain{}, err
	}
	plain, err := json.Marshal(cfg)
	if err != nil {
		return apitypes.LogDrain{}, err
	}
	sealed, err := c.box.Seal(plain, logDrainAAD(es.env.ID, name))
	if err != nil {
		return apitypes.LogDrain{}, err
	}
	row, err := c.store.AddLogDrain(ctx, store.AddLogDrainParams{
		EnvironmentID: es.env.ID, Kind: string(req.Kind), Name: name, Target: target, Config: sealed,
		CreatedBy: a.Name, CreatedAt: now(),
	})
	if store.IsUnique(err) {
		return apitypes.LogDrain{}, conflict("%s already has a log drain named %q; pass --name to name this one, or remove that one first", es, name)
	}
	if err != nil {
		return apitypes.LogDrain{}, err
	}
	if c.addLogDrain(row, cfg) {
		c.followEnv(c.ctx, es.env.ID, 0)
	}
	c.audit(ctx, a, "log_drain.add", &es.project, &es.env, "log drain "+name,
		fmt.Sprintf("added %s log drain %s to %s, sending %s's output", req.Kind, name, target, es))
	return c.toLogDrain(row), nil
}

// RemoveLogDrain deletes a drain; what it had queued is dropped. With the
// environment's last drain gone, its containers are no longer followed.
// Scope: admin.
func (c *Core) RemoveLogDrain(ctx context.Context, a Actor, ref EnvRef, id int64) error {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeAdmin, "removing log drains")
	if err != nil {
		return err
	}
	row, err := c.logDrain(ctx, es, id)
	if err != nil {
		return err
	}
	if err := c.store.DeleteLogDrain(ctx, row.ID); err != nil {
		return err
	}
	c.removeLogDrain(row.ID)
	c.audit(ctx, a, "log_drain.remove", &es.project, &es.env, "log drain "+row.Name,
		fmt.Sprintf("removed %s log drain %s (%s) from %s", row.Kind, row.Name, row.Target, es))
	return nil
}

// TestLogDrain sends one test line to a drain, once and without retries,
// and says how it went; the outcome shows in the drain's status like any
// delivery. Scope: admin.
func (c *Core) TestLogDrain(ctx context.Context, a Actor, ref EnvRef, id int64) (apitypes.LogDrainTest, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeAdmin, "testing log drains")
	if err != nil {
		return apitypes.LogDrainTest{}, err
	}
	row, err := c.logDrain(ctx, es, id)
	if err != nil {
		return apitypes.LogDrainTest{}, err
	}
	d := c.logDrains.get(row.ID)
	if d == nil {
		return apitypes.LogDrainTest{}, notFound("log drain %d isn't running; the daemon may be shutting down", id)
	}
	src := logdrains.NewSource(es.project.Name, es.env.Name, "dock", 0)
	line := logdrains.Record{Time: now(), Stream: "stdout", Text: "Test line from dock: log drain " + row.Name + " works", Src: src}
	out := apitypes.LogDrainTest{OK: true}
	if err := d.Test(ctx, line); err != nil {
		out.OK, out.Error = false, err.Error()
	}
	out.Drain = c.toLogDrain(row)
	return out, nil
}

func (c *Core) logDrain(ctx context.Context, es envScope, id int64) (store.LogDrain, error) {
	row, err := c.store.GetLogDrain(ctx, store.GetLogDrainParams{ID: id, EnvironmentID: es.env.ID})
	if store.IsNotFound(err) {
		return row, notFound("log drain %d not found in %s; `dock logs drain list` lists them", id, es)
	}
	return row, err
}

func (c *Core) toLogDrain(r store.LogDrain) apitypes.LogDrain {
	out := apitypes.LogDrain{
		ID: r.ID, Kind: apitypes.LogDrainKind(r.Kind), Name: r.Name, Target: r.Target,
		CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy,
	}
	if d := c.logDrains.get(r.ID); d != nil {
		out.Status = d.Status()
	}
	return out
}

func (c *Core) openLogDrain(r store.LogDrain) (logdrains.Config, error) {
	var cfg logdrains.Config
	plain, err := c.box.Open(r.Config, logDrainAAD(r.EnvironmentID, r.Name))
	if err != nil {
		return cfg, fmt.Errorf("open log drain settings: %w", err)
	}
	return cfg, json.Unmarshal(plain, &cfg)
}

func logDrainAAD(envID int64, name string) secrets.AAD {
	return sealedLogDrain.AAD(strconv.FormatInt(envID, 10), name)
}

func (c *Core) startLogDrains(ctx context.Context) error {
	rows, err := c.store.ListAllLogDrains(ctx)
	if err != nil {
		return fmt.Errorf("load log drains: %w", err)
	}
	for _, r := range rows {
		cfg, err := c.openLogDrain(r)
		if err != nil {
			c.log.Error("log drain settings", "drain", r.ID, "err", err)
			continue
		}
		c.addLogDrain(r, cfg)
	}
	c.followServer(ctx, c.localID)
	return nil
}
