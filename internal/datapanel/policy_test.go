package datapanel

import (
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A refusal says what would allow it: a grant, unless a rule no grant
// lifts holds the caller back, where a person approves instead.
func TestRequireLevelSaysWhatToDo(t *testing.T) {
	lacking := apitypes.DataPermission{Level: apitypes.LevelRead, Why: []apitypes.DataPermissionStep{{Source: apitypes.PermissionGrants, Detail: "your groups and grants give read"}}}
	if err := RequireLevel(lacking, apitypes.LevelWrite, "committing"); err == nil || !strings.Contains(err.Error(), "data:write") {
		t.Errorf("a missing grant: %v", err)
	}
	capped := apitypes.DataPermission{Level: apitypes.LevelPropose, Why: []apitypes.DataPermissionStep{
		{Source: apitypes.PermissionGrants, Detail: "token ci's grants and groups give write"},
		{Source: apitypes.PermissionProduction, Detail: "tokens only propose changes on production"},
	}}
	err := RequireLevel(capped, apitypes.LevelWrite, "committing")
	if err == nil || strings.Contains(err.Error(), "dock group grant") || !strings.Contains(err.Error(), "someone who approves there commits it") {
		t.Errorf("a token on production: %v", err)
	}
	if RequireLevel(capped, apitypes.LevelPropose, "proposing") != nil {
		t.Error("propose refused at propose")
	}
	// Below the cap a grant still helps: schema in a locked environment.
	locked := apitypes.DataPermission{Level: apitypes.LevelSchema, Why: []apitypes.DataPermissionStep{
		{Source: apitypes.PermissionLocked, Detail: "environment shop/production is locked"},
	}}
	if err := RequireLevel(locked, apitypes.LevelRead, "reading"); err == nil || !strings.Contains(err.Error(), "data:read") {
		t.Errorf("read under a lock: %v", err)
	}
}
