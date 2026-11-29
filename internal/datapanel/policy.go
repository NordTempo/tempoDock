package datapanel

import (
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A caller's data permission comes from its host (Database.Perm): in Dock
// the Data panel permissions of their groups and grants in the database's
// environment (ADR 0115), with the steps that decided it in Why. The panel
// checks the level each operation needs against it.

// RequireLevel checks a permission allows level, saying why not and what
// would allow it.
func RequireLevel(perm apitypes.DataPermission, need apitypes.DataLevel, action string) error {
	if perm.Level.Includes(need) {
		return nil
	}
	return Errorf(apitypes.CodeForbidden, "%s needs Data panel %s; you have %s (%s). Someone who manages members gives it in Settings › Data access, or with `dock group grant <group> data:%s`", action, need, perm.Level, Why(perm), need)
}

// Why joins a permission's explanation into one line.
func Why(perm apitypes.DataPermission) string {
	parts := make([]string, len(perm.Why))
	for i, s := range perm.Why {
		parts[i] = s.Detail
	}
	return strings.Join(parts, "; ")
}
