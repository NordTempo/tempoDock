package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/links"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

// carried is the JSON in releases.carried.
type carried struct {
	Variables []carriedVar     `json:"variables,omitempty"`
	Settings  *carriedSettings `json:"settings,omitempty"`
	// Volumes are the IDs of volumes the release mounted for the first time.
	Volumes []int64 `json:"volumes,omitempty"`
}

// carriedVar is one applied variable change. Values are sealed exactly as
// stored, so "still live" is a byte comparison.
type carriedVar struct {
	ServiceID *int64 `json:"service_id,omitempty"` // nil: shared
	Key       string `json:"key"`
	Old       []byte `json:"old,omitempty"` // live value before; nil: added
	New       []byte `json:"new,omitempty"` // value applied; nil: unset
}

// carriedSettings are the live settings before (Old) and after (New) the
// release. A failure puts Old back and stages Staged again, or New when
// Staged is nil.
type carriedSettings struct {
	Old apitypes.ServiceSettings `json:"old"`
	New apitypes.ServiceSettings `json:"new"`
	// Staged is set when the deploy itself changed the image setting: the
	// image it asked for isn't staged again, only what was staged.
	Staged *apitypes.ServiceSettings `json:"staged,omitempty"`
}

// withImage records that a deploy changed the live settings from before
// (staged settings already applied) to after by setting the image. The
// release then carries the image change, so a failure restores the image
// along with the staged settings, which are staged again without it.
func (c carried) withImage(before, after apitypes.ServiceSettings) carried {
	if before == after {
		return c
	}
	old := before
	if c.Settings != nil {
		old = c.Settings.Old
	}
	c.Settings = &carriedSettings{Old: old, New: after, Staged: &before}
	return c
}

func (c carried) empty() bool {
	return len(c.Variables) == 0 && c.Settings == nil && len(c.Volumes) == 0
}

// encode renders c for releases.carried ("" when empty).
func (c carried) encode() (string, error) {
	if c.empty() {
		return "", nil
	}
	b, err := json.Marshal(c)
	return string(b), err
}

func decodeCarried(s string) (carried, error) {
	var c carried
	if s == "" {
		return c, nil
	}
	return c, json.Unmarshal([]byte(s), &c)
}

// restage stages the changes a failed or canceled release carried again,
// each one only if it is still the live value (nothing changed it since),
// puts back an image setting its deploy changed, and notes the outcome
// ("failed (why)", "was canceled by ...") on the environment. A change
// staged since stays staged.
func (c *Core) restage(ctx context.Context, ss svcScope, rel store.Release, outcome string) {
	ch, err := decodeCarried(rel.Carried)
	if err != nil {
		c.log.Error("read carried changes", "release", rel.ID, "err", err)
		return
	}
	if ch.empty() {
		return
	}
	note := fmt.Sprintf("release %d of %s %s; the changes it carried are staged again", rel.Number, ss.svc.Name, outcome)
	n := 0
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if n, err = restageIn(ctx, q, ss.env.ID, ss.svc.ID, ch); err != nil || n == 0 {
			return err
		}
		return q.SetEnvironmentApplyError(ctx, store.SetEnvironmentApplyErrorParams{ApplyError: note, ID: ss.env.ID})
	})
	if err != nil {
		c.log.Error("restage changes of failed release", "release", rel.ID, "err", err)
		return
	}
	if n > 0 {
		what := "The change it carried is"
		if n > 1 {
			what = fmt.Sprintf("The %d changes it carried are", n)
		}
		c.releaseEvent(ctx, ss, rel, what+" staged again; see `dock changes`")
		c.audit(ctx, System, "changes.restage", &ss.project, &ss.env, ss.String(), note)
	}
}

// restageIn stages ch, applied to a service of an environment, again in
// q's transaction (see restage), and returns how many changes it staged.
func restageIn(ctx context.Context, q *store.Queries, envID, serviceID int64, ch carried) (int, error) {
	n := 0
	for _, v := range ch.Variables {
		ok, err := restageVariable(ctx, q, envID, v)
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	if s := ch.Settings; s != nil {
		svc, err := q.GetService(ctx, serviceID)
		if err != nil {
			return n, err
		}
		if settingsOf(svc) == s.New {
			if err := setSettings(ctx, q, svc.ID, s.Old); err != nil {
				return n, err
			}
			staged := s.New
			if s.Staged != nil {
				staged = *s.Staged
			}
			if staged != s.Old {
				if svc.PendingSettings == nil {
					b, _ := json.Marshal(staged)
					next := string(b)
					if err := q.SetPendingSettings(ctx, store.SetPendingSettingsParams{PendingSettings: &next, ID: svc.ID}); err != nil {
						return n, err
					}
				}
				n += len(settingChanges(svc.Name, s.Old, staged))
			}
		}
	}
	for _, id := range ch.Volumes {
		if err := q.UnapplyVolume(ctx, id); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// restageVariable puts one applied variable change back to staged, if the
// applied value is still live. It reports whether it did.
func restageVariable(ctx context.Context, q *store.Queries, envID int64, v carriedVar) (bool, error) {
	cur, err := q.GetVariable(ctx, store.GetVariableParams{EnvironmentID: envID, ServiceID: v.ServiceID, Key: v.Key})
	if v.New == nil {
		if !store.IsNotFound(err) {
			return false, err
		}
		return true, q.InsertRestoredVariable(ctx, store.InsertRestoredVariableParams{
			EnvironmentID: envID, ServiceID: v.ServiceID, Key: v.Key, Value: v.Old, UpdatedAt: now(),
		})
	}
	if store.IsNotFound(err) || err == nil && !bytes.Equal(cur.Value, v.New) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	pending, pendingValue := cur.Pending, cur.PendingValue
	switch {
	case pending == "":
		pending, pendingValue = "set", v.New
	case pending == "unset" && v.Old == nil:

		return true, q.DeleteVariable(ctx, cur.ID)
	}
	return true, q.RestoreVariable(ctx, store.RestoreVariableParams{
		Value: v.Old, Pending: pending, PendingValue: pendingValue, UpdatedAt: now(), ID: cur.ID,
	})
}

// setSettings replaces a service's live settings.
func setSettings(ctx context.Context, q *store.Queries, id int64, s apitypes.ServiceSettings) error {
	_, err := q.UpdateService(ctx, store.UpdateServiceParams{
		Image: s.Image, Port: int64(s.Port), HealthCheckPath: s.HealthCheckPath,
		HealthCheckTimeoutSeconds: int64(s.HealthCheckTimeoutSeconds), StartCommand: s.StartCommand,
		DockerfilePath: s.DockerfilePath, BuildCommand: s.BuildCommand,
		MemoryMb: int64(s.MemoryMB), Cpus: s.CPUs,
		HealthCheckIntervalSeconds:     int64(s.HealthCheckIntervalSeconds),
		HealthCheckProbeTimeoutSeconds: int64(s.HealthCheckProbeTimeoutSeconds),
		HealthCheckRetries:             int64(s.HealthCheckRetries),
		HealthCheckStartPeriodSeconds:  int64(s.HealthCheckStartPeriodSeconds),
		PreDeployCommand:               s.PreDeployCommand,
		PreDeployTimeoutSeconds:        int64(s.PreDeployTimeoutSeconds),
		PreDeploySnapshot:              s.PreDeploySnapshot,
		SecurityHeaders:                s.SecurityHeaders,
		ID:                             id,
	})
	return err
}

// carriedBy is what a release of one service carries from an apply: the
// shared variable changes plus the service's own changes.
func (a applied) carriedBy(serviceID int64) carried {
	out := carried{Variables: slices.Clone(a.shared)}
	if own := a.own[serviceID]; own != nil {
		out.Variables = append(out.Variables, own.Variables...)
		out.Settings, out.Volumes = own.Settings, own.Volumes
	}
	return out
}

// deploysAwayFrom is a service that stays in es while a release of it
// deploys that replaced a reference to one of going: a failure puts that
// back. It is "" when there is none.
func (c *Core) deploysAwayFrom(ctx context.Context, q *store.Queries, es envScope, going []goingService) (string, error) {
	svcs, err := q.ListServices(ctx, es.env.ID)
	if err != nil {
		return "", err
	}
	for _, s := range svcs {
		if slices.Contains(serviceIDsOf(going), s.ID) {
			continue
		}
		r, err := q.GetInFlightRelease(ctx, s.ID)
		if store.IsNotFound(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		ch, err := decodeCarried(r.Carried)
		if err != nil {
			return "", err
		}
		for _, v := range ch.Variables {
			if refers, err := c.refersTo(v.Old, variableAAD(es.env.ID, v.ServiceID, v.Key), v.Key, going); err != nil {
				return "", err
			} else if refers != "" {
				return s.Name, nil
			}
		}
	}
	return "", nil
}

// stillUnused fails when a variable of what stays got a reference to a
// service that moves since the move started: nobody said that may break.
func (c *Core) stillUnused(ctx context.Context, q *store.Queries, sm *serviceMove, going []goingService) error {
	vars, err := q.ListVariables(ctx, sm.es.env.ID)
	if err != nil {
		return err
	}
	for _, v := range vars {
		if v.UpdatedAt.Before(sm.m.StartedAt) || v.ServiceID != nil && slices.Contains(serviceIDsOf(going), *v.ServiceID) {
			continue
		}
		for _, sealed := range [][]byte{v.Value, v.PendingValue} {
			if refers, err := c.refersTo(sealed, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key, going); err != nil {
				return err
			} else if refers != "" {
				return busy("%s got a reference to %s while it was moving; move them again", v.Key, refers)
			}
		}
	}
	return nil
}

// refersTo is the name of the one of going that a sealed variable has a
// reference to or the address of, or "".
func (c *Core) refersTo(sealed []byte, aad secrets.AAD, key string, going []goingService) (string, error) {
	val, err := c.openValue(sealed, aad, key)
	if err != nil || val == nil {
		return "", err
	}
	for _, g := range going {
		if links.Repoint(*val, g.svc.Name, "") != *val || links.NewHost(g.svc.Name).InVariable(key, *val) {
			return g.svc.Name, nil
		}
	}
	return "", nil
}

// dropCarried has a release of a service that moves, which waits for the
// move and then fails, leave the variables it brought as they are: the
// earlier ones are sealed for the environment it leaves.
func dropCarried(ctx context.Context, q *store.Queries, service int64) error {
	r, err := q.GetInFlightRelease(ctx, service)
	if err != nil {
		if store.IsNotFound(err) {
			return nil
		}
		return err
	}
	ch, err := decodeCarried(r.Carried)
	if err != nil || len(ch.Variables) == 0 {
		return err
	}
	ch.Variables = nil
	next, err := ch.encode()
	if err != nil {
		return err
	}
	return q.SetReleaseCarried(ctx, store.SetReleaseCarriedParams{Carried: next, ID: r.ID, OldCarried: r.Carried})
}

// oldAddresses finds which of the services, once they were carried over, have
// the address of another one typed in that it doesn't answer to in to: a name
// it had in from, just now or before a rename. before are the uses of their
// new names from before that (byName).
func (c *Core) oldAddresses(ctx context.Context, q *store.Queries, from, to envScope, going []goingService, before map[string][]string) ([]apitypes.ServiceMoveBlock, error) {
	last, err := lastCalled(ctx, q, from.env.ID)
	if err != nil {
		return nil, err
	}
	stays, err := c.namesThere(ctx, q, from.env.ID)
	if err != nil {
		return nil, err
	}
	var out []apitypes.ServiceMoveBlock
	for _, g := range going {
		var names []string
		for name, had := range last {
			if had == g.svc.ID && name != g.name && !stays[name] {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		typed, err := c.byName(ctx, q, to.env.ID, names...)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			for _, user := range going {
				var at []string
				for _, where := range typed[name] {
					service, key, _ := strings.Cut(where, ".")
					if service != user.name || slices.Contains(at, key) {
						continue
					}
					// The name it gets may be in its own address now.
					if user.name == name && !slices.Contains(before[name], user.svc.Name+"."+key) && !slices.Contains(before[name], links.Shared+"."+key) {
						continue
					}
					at = append(at, key)
				}
				if len(at) == 0 {
					continue
				}
				slices.Sort(at)
				out = append(out, apitypes.ServiceMoveBlock{Service: user.svc.Name, Message: fmt.Sprintf(
					"%s has the address %s typed in (%s), which %s doesn't answer to in %s; use a reference first, like ${{%s.DOCK_PRIVATE_DOMAIN}}",
					user.svc.Name, name, strings.Join(at, ", "), g.svc.Name, to, g.svc.Name)})
			}
		}
	}
	return out, nil
}
