package build

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	gatewaypb "github.com/moby/buildkit/frontend/gateway/pb"
)

// TestExplainKilledStep: a step that was killed is reported as most likely
// out of memory, with what to do about it, also when BuildKit only knows its
// exit code.
func TestExplainKilledStep(t *testing.T) {
	b := &Builder{caps: caps{memoryMB: 512}}
	step := fmt.Errorf("failed to solve: %w", &gatewaypb.ExitError{ExitCode: 137})
	err := b.explain(t.Context(), step, time.Now())
	if !errors.Is(err, step) || !strings.Contains(err.Error(), "most likely out of memory") || !strings.Contains(err.Error(), "capped at 512 MB") {
		t.Errorf("err = %v", err)
	}
}
