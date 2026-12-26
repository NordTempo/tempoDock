package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestExitCodeOf(t *testing.T) {
	nf := &Error{Exit: ExitNotFound, Message: "no such service"}
	for err, want := range map[error]ExitCode{
		nil:                                   ExitOK,
		errors.New("boom"):                    ExitError,
		nf:                                    ExitNotFound,
		fmt.Errorf("deploy web: %w", nf):      ExitNotFound,
		fmt.Errorf("x: %w", MissingFlag("a")): ExitUsage,
	} {
		if got := ExitCodeOf(err); got != want {
			t.Errorf("ExitCodeOf(%v) = %d, want %d", err, got, want)
		}
	}
}

func TestPrintError(t *testing.T) {
	err := fmt.Errorf("deploy web: %w", &Error{Exit: ExitDeployFailed, Code: "health_check_failed", Message: "health check failed", Hint: "See `dock logs`."})

	var human bytes.Buffer
	(&IO{Err: &human}).PrintError(err)
	if got, want := human.String(), "error: deploy web: health check failed\nSee `dock logs`.\n"; got != want {
		t.Errorf("human error = %q, want %q", got, want)
	}

	var js bytes.Buffer
	(&IO{Err: &js, JSON: true}).PrintError(err)
	var out struct {
		Error struct {
			Code     string
			ExitCode int
			Message  string
			Hint     string
		}
	}
	if err := json.Unmarshal(js.Bytes(), &out); err != nil {
		t.Fatalf("not JSON: %q", js.String())
	}
	if out.Error.Code != "health_check_failed" || out.Error.ExitCode != 6 || out.Error.Hint == "" {
		t.Errorf("JSON error = %+v", out.Error)
	}
}

func TestPromptNonInteractiveNamesFlag(t *testing.T) {
	o := &IO{In: strings.NewReader("typed\n")}
	_, err := o.Prompt("Server URL", "server")
	if ExitCodeOf(err) != ExitUsage || !strings.Contains(err.Error(), "--server") {
		t.Errorf("got %v", err)
	}
}
