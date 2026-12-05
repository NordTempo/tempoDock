package main

import (
	"io"
	"path/filepath"
	"testing"
)

// signalWriter closes ch on its first write: heavyLock writes only once it
// found the lock taken and is about to wait.
type signalWriter struct{ ch chan struct{} }

func (w signalWriter) Write(p []byte) (int, error) {
	close(w.ch)
	return len(p), nil
}

func TestHeavyLockWaitsForHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "heavy.lock")
	release, err := heavyLock(path, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{})
	acquired := make(chan func())
	go func() {
		second, err := heavyLock(path, signalWriter{waiting})
		if err != nil {
			t.Error(err)
		}
		acquired <- second
	}()
	select {
	case <-waiting:
	case <-acquired:
		t.Fatal("took a lock someone holds")
	}
	release()
	(<-acquired)()
}

func TestLockCommandHidesTheLockFromItsCommand(t *testing.T) {
	t.Setenv(lockEnv, filepath.Join(t.TempDir(), "heavy.lock"))
	// A make or check the command starts must not wait for this lock.
	if code := lockCommand([]string{"sh", "-c", `test -z "${` + lockEnv + `+set}"`}); code != 0 {
		t.Errorf("the command sees %s (exit %d)", lockEnv, code)
	}
	if code := lockCommand([]string{"sh", "-c", "exit 3"}); code != 3 {
		t.Errorf("exit %d, want the command's 3", code)
	}
}
