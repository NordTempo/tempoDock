package cli

import (
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// A value an enum flag doesn't list fails as the line is parsed, before
// the command connects, and says which values it takes.
func TestEnumFlagRefusesOtherValues(t *testing.T) {
	setup(t)
	code, _, stderr := exec(t, "analytics", "stats", "shop.example.com", "--range", "14d")
	if code != int(output.ExitUsage) || !strings.Contains(stderr, `"14d" isn't one of 24h, 7d, 30d, 90d, 12m`) {
		t.Fatalf("--range 14d: %d %s", code, stderr)
	}
	code, _, stderr = exec(t, "service", "previews", "-s", "db", "--data", "masked")
	if code != int(output.ExitUsage) || !strings.Contains(stderr, "--data=masked") {
		t.Fatalf("--data masked: %d %s", code, stderr)
	}
}
