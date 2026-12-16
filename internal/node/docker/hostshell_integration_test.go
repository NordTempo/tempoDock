//go:build integration

package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
)

// A host shell is root in the host's own namespaces (its hostname, its
// files) with the shell's exit code; cut short, everything it started
// goes with its container, setsid and nohup included.
func TestHostShell(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, 2*time.Minute)
	labels := node.Labels{ControlPlane: e.prefix}
	host, _ := os.Hostname()
	mark := filepath.Join(t.TempDir(), "mark")
	if err := os.WriteFile(mark, []byte(e.prefix+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	in := strings.NewReader("id -u; hostname; cat " + mark + "; exit 3\n")
	code, err := e.HostShell(ctx, node.HostShellRequest{Image: shellImage, Labels: labels, Session: e.prefix + "-a", Stream: &node.JobStream{Stdout: &out, Stdin: in}})
	if err != nil || code != 3 || !strings.Contains(out.String(), "0\n"+host+"\n"+e.prefix+"\n") {
		t.Fatalf("host shell = %d, %v, output %q", code, err, out.String())
	}

	sleep := fmt.Sprintf("sleep %d", 500000+time.Now().Nanosecond()%100000)
	pin, pinW := io.Pipe()
	defer func() { _ = pinW.Close() }()
	cut, cancel := context.WithCancel(ctx)
	ready := &markWriter{mark: "ready", seen: make(chan struct{})}
	go func() {
		select {
		case <-ready.seen:
			cancel()
		case <-ctx.Done():
		}
	}()
	go func() {
		_, _ = fmt.Fprintf(pinW, "(setsid %s &); nohup %s >/dev/null 2>&1 & echo ready; %s\n", sleep, sleep, sleep)
	}()
	if _, err := e.HostShell(cut, node.HostShellRequest{Image: shellImage, Labels: labels, Session: e.prefix + "-b", Stream: &node.JobStream{Stdout: ready, Stdin: pin}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled host shell = %v", err)
	}
	if left := running(t, sleep); len(left) > 0 {
		t.Fatalf("left running after the shell ended: %v", left)
	}
}

func running(t *testing.T, cmdline string) []string {
	t.Helper()
	all, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	var left []string
	for _, f := range all {
		b, err := os.ReadFile(f)
		if err == nil && strings.ReplaceAll(strings.TrimRight(string(b), "\x00"), "\x00", " ") == cmdline {
			left = append(left, filepath.Base(filepath.Dir(f)))
		}
	}
	return left
}
