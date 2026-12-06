package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
)

// lockEnv names the lock file that heavy commands (make check, test,
// test-integration, perf) take on a host several agents share, so only
// one runs at a time. Unset, nothing locks.
const lockEnv = "DOCK_HEAVY_LOCK"

// heavyLock takes the lock file at path, waiting for whoever holds it, and
// returns its release. An empty path takes nothing. The lock is flock(2)
// on the file, so it goes with the process: one that crashes or is killed
// releases it.
func heavyLock(path string, status io.Writer) (release func(), err error) {
	if path == "" {
		return func() {}, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", lockEnv, err)
	}
	fd := int(f.Fd())
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, fmt.Errorf("%s %s: %w", lockEnv, path, err)
		}
		_, _ = fmt.Fprintf(status, "waiting for %s (another heavy command holds it)\n", path)
		if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("%s %s: %w", lockEnv, path, err)
		}
	}
	return func() { _ = f.Close() }, nil
}

// withoutLockEnv is env without DOCK_HEAVY_LOCK, for the commands run
// under the lock: a make or check they start must not wait for the lock
// their parent holds.
func withoutLockEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return strings.HasPrefix(kv, lockEnv+"=")
	})
}

// lockCommand runs args under DOCK_HEAVY_LOCK and returns its exit code:
// `check lock CMD...`. The Makefile makes it the shell of its heavy
// targets (scripts/check/locked.sh) while DOCK_HEAVY_LOCK is set.
func lockCommand(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: check lock COMMAND [ARG...]")
		return 2
	}
	release, err := heavyLock(os.Getenv(lockEnv), os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer release()
	// Ctrl-C reaches the command too (same process group); outlive it so
	// the lock is held until it has stopped.
	signal.Notify(make(chan os.Signal, 1), os.Interrupt, syscall.SIGTERM)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = withoutLockEnv(os.Environ())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return exit.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
