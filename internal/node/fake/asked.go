package fake

import (
	"fmt"
	"strings"

	"github.com/NordTempo/tempoDock/internal/node"
)

// asked answers the jobs that ask about volumes, as the real scripts do.
func (r *Runtime) asked(spec node.JobSpec) (out string, ok bool) {
	if strings.Contains(spec.Script, "dock-move: kib") {
		// A move measuring the volumes it copies (ADR 0053).
		r.mu.Lock()
		var n int
		for _, m := range spec.Mounts {
			n += len(r.data[m.Volume])
		}
		r.mu.Unlock()
		return fmt.Sprintf("dock-move: kib %d\n", (n+1023)/1024), true
	}
	if strings.Contains(spec.Script, "dock-snapshot: size") {
		// A volume snapshot (ADR 0047) reports its size like the real
		// script, so `make dev` and the agent eval can take snapshots:
		// du -sk counts each volume's directory too (4 KiB on ext4), so
		// a volume the fake holds no data for isn't reported as 0.
		r.mu.Lock()
		kib := 0
		for _, m := range spec.Mounts {
			kib += 4 + (len(r.data[m.Volume])+1023)/1024
		}
		r.mu.Unlock()
		return fmt.Sprintf("dock-snapshot: size %d\n", kib), true
	}
	if strings.Contains(spec.Script, "dock-snapshot: there") {
		// A move asking for snapshots' files (ADR 0053): none are lost here.
		var out strings.Builder
		for id := range strings.FieldsSeq(spec.Env["SNAPSHOTS"]) {
			fmt.Fprintf(&out, "dock-snapshot: there %s\n", id)
		}
		return out.String(), true
	}
	return "", false
}
