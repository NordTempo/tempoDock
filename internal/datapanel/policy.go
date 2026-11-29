package datapanel

import (
	"fmt"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A caller's data permission comes from its host (Database.Perm): in Dock
// the Data panel permissions of their groups and grants in the database's
// environment (ADR 0115), with the steps that decided it in Why. The panel
// checks the level each operation needs against it.

// RequireLevel checks a permission allows level, saying why not and what
// would allow it: a grant, unless it needs write and a rule no grant
// lifts holds a token at propose (production, a locked environment),
// where a person approves instead.
func RequireLevel(perm apitypes.DataPermission, need apitypes.DataLevel, action string) error {
	if perm.Level.Includes(need) {
		return nil
	}
	next := fmt.Sprintf("Someone who manages members gives it in Settings › Data access, or with `dock group grant <group> data:%s`", need)
	for _, s := range perm.Why {
		if need.Includes(apitypes.LevelWrite) && (s.Source == apitypes.PermissionProduction || s.Source == apitypes.PermissionLocked) {
			next = "No grant lifts that for a token: propose the change, and someone who approves there commits it"
		}
	}
	return Errorf(apitypes.CodeForbidden, "%s needs Data panel %s; you have %s (%s). %s", action, need, perm.Level, Why(perm), next)
}

// Why joins a permission's explanation into one line.
func Why(perm apitypes.DataPermission) string {
	parts := make([]string, len(perm.Why))
	for i, s := range perm.Why {
		parts[i] = s.Detail
	}
	return strings.Join(parts, "; ")
}
