package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Access request previews (ADR 0044): whoever reviews a request that
// sets or unsets variables sees what approving it would change now, each
// key's current value against the requested one, not only the raw call;
// without the values, when they may not reveal them there.

func requestVariables(via, op string, args json.RawMessage) (req apitypes.SetVariablesRequest, ok bool) {
	switch {
	case via == "api" && op == "set-variables":

		var in struct{ Body apitypes.SetVariablesRequest }
		if json.Unmarshal(args, &in) != nil {
			return req, false
		}
		return in.Body, true
	case via == "mcp" && op == "set_variables":

		if json.Unmarshal(args, &req) != nil {
			return req, false
		}
		return req, true
	}
	return req, false
}

func (c *Core) requestPreview(ctx context.Context, r store.AccessRequest, args json.RawMessage, reveal bool) []apitypes.VariableChange {
	req, ok := requestVariables(r.Via, r.Operation, args)
	if !ok || len(req.Set)+len(req.Unset) == 0 {
		return nil
	}
	changes, err := c.variablesPreview(ctx, r.EnvironmentID, req)
	if err != nil {
		c.log.Error("preview access request", "request", r.ID, "err", err)
		return nil
	}
	if !reveal {
		for i := range changes {
			changes[i].Old, changes[i].New = nil, nil
		}
	}
	return changes
}

const hiddenValue = "(hidden: you can't reveal values here)"

func withoutVariableValues(via, op string, args json.RawMessage) json.RawMessage {
	if _, ok := requestVariables(via, op, args); !ok {
		return args
	}
	var whole map[string]json.RawMessage
	if json.Unmarshal(args, &whole) != nil {
		return args
	}

	body, inBody := whole, via == "api"
	if inBody {
		body = map[string]json.RawMessage{}
		if json.Unmarshal(whole["Body"], &body) != nil {
			return args
		}
	}
	var set map[string]string
	if json.Unmarshal(body["set"], &set) != nil || len(set) == 0 {
		return args
	}
	for k := range set {
		set[k] = hiddenValue
	}
	var err error
	if body["set"], err = json.Marshal(set); err != nil {
		return args
	}
	if inBody {
		if whole["Body"], err = json.Marshal(body); err != nil {
			return args
		}
	}
	out, err := json.Marshal(whole)
	if err != nil {
		return args
	}
	return out
}

func (c *Core) variablesPreview(ctx context.Context, envID int64, req apitypes.SetVariablesRequest) ([]apitypes.VariableChange, error) {
	var serviceID *int64
	scope := apitypes.ScopeEnvironment
	if req.Service != "" {
		svcs, err := c.store.ListServices(ctx, envID)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(svcs, func(s store.Service) bool { return s.Name == req.Service })
		if i < 0 {
			return nil, nil
		}
		serviceID, scope = &svcs[i].ID, apitypes.ScopeService
	}
	vars, err := c.store.ListVariables(ctx, envID)
	if err != nil {
		return nil, err
	}
	current := map[string]*string{}
	for _, v := range vars {
		if (v.ServiceID == nil) != (serviceID == nil) || (serviceID != nil && *v.ServiceID != *serviceID) {
			continue
		}
		if current[v.Key], err = c.currentValue(v); err != nil {
			return nil, err
		}
	}
	out := []apitypes.VariableChange{}
	add := func(key string, next *string) {
		old := current[key]
		vc := apitypes.VariableChange{Key: key, Scope: scope, Service: req.Service, Old: old, New: next}
		switch {
		case old == nil && next == nil, old != nil && next != nil && *old == *next:
			return
		case old == nil:
			vc.Action = apitypes.ChangeAdd
		case next == nil:
			vc.Action = apitypes.ChangeRemove
		default:
			vc.Action = apitypes.ChangeUpdate
		}
		out = append(out, vc)
	}
	for k, v := range req.Set {
		add(k, &v)
	}
	for _, k := range req.Unset {
		add(k, nil)
	}
	sorted.By(out, func(a, b apitypes.VariableChange) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

func (c *Core) currentValue(v store.Variable) (*string, error) {
	aad := variableAAD(v.EnvironmentID, v.ServiceID, v.Key)
	switch v.Pending {
	case "unset":
		return nil, nil
	case "set":
		return c.openValue(v.PendingValue, aad, v.Key)
	}
	return c.openValue(v.Value, aad, v.Key)
}
