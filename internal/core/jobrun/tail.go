package jobrun

import (
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Tail is what is kept of a job's output: its last
// apitypes.MaxRunOutputBytes, as valid UTF-8.
func Tail(out string) string {
	if len(out) > apitypes.MaxRunOutputBytes {
		out = out[len(out)-apitypes.MaxRunOutputBytes:]
	}
	return strings.ToValidUTF8(out, "")
}
