package core

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Every check's permission fits today's scopes exactly (ADR 0080): the
// seeded group of the scope a check asks for holds it, and the group
// below doesn't. So Developers and Viewers are today's deploy and read
// for every check in actionPerms, also those no test reaches.
func TestPermissionsFitScopes(t *testing.T) {
	below := map[apitypes.Scope]apitypes.Scope{apitypes.ScopeDeploy: apitypes.ScopeRead, apitypes.ScopeAdmin: apitypes.ScopeDeploy}
	for key, perm := range actionPerms {
		if !seededPerms(key.need).has(perm) {
			t.Errorf("%s %q: %s isn't in the %s group", key.need, key.action, perm, key.need)
		}
		if b, ok := below[key.need]; ok && seededPerms(b).has(perm) {
			t.Errorf("%s %q: %s is in the %s group, which today can't", key.need, key.action, perm, b)
		}
	}
	if seededPerms(apitypes.ScopeAdmin) != allPerms&^dataPerms {
		t.Error("Admins aren't Full access")
	}
}
