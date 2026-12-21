package volumelocks

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

type host struct{ moving error }

func (h host) NotMoving(context.Context, scope.Env, string) error { return h.moving }

func (host) DeployInProgress(scope.Service, store.Release) error { return errors.New("deploying") }

var web = scope.Service{Svc: store.Service{ID: 1, Name: "web"}}

func TestRestoreShutsOutOtherWriters(t *testing.T) {
	st := storetest.Open(t, filepath.Join(t.TempDir(), "dock.db"))
	t.Cleanup(func() { _ = st.Close() })
	l := New(st, host{})
	restore := Restore{What: "the restore of snapshot 4", Watch: "`dock volume snapshot list`"}

	if err := l.LockForRestore(t.Context(), web, restore); err != nil {
		t.Fatal(err)
	}
	_, runErr := l.HoldRun(web)
	for what, err := range map[string]error{
		"a second restore": l.LockForRestore(t.Context(), web, restore),
		"a deploy":         l.RestoreWriting(web, "deploy"),
		"a run":            runErr,
	} {
		if err == nil || !strings.Contains(err.Error(), restore.What) {
			t.Errorf("%s during a restore = %v, want it refused, naming the restore", what, err)
		}
	}

	l.Unlock(web.Svc.ID)
	if err := l.RestoreWriting(web, "deploy"); err != nil {
		t.Fatalf("a deploy after the restore = %v", err)
	}
	done, err := l.HoldRun(web)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.LockForRestore(t.Context(), web, restore); err == nil {
		t.Error("a restore started while a run writes the volumes")
	}
	done()
	if restores, runs := l.Held(); restores+runs != 0 {
		t.Errorf("held after all ended: %d restores, %d runs", restores, runs)
	}

	moving := errors.New("moving")
	if err := New(st, host{moving}).LockForRestore(t.Context(), web, restore); !errors.Is(err, moving) {
		t.Errorf("a restore during a move = %v, want %v", err, moving)
	}
}

func TestStartWaitsForTheHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New(nil, host{})
		release, ok := l.HoldStart(t.Context(), 1)
		if !ok {
			t.Fatal("a free hold wasn't given")
		}
		if _, ok := l.TryHoldStart(1); ok {
			t.Fatal("two starts of one service at once")
		}
		began := time.Now()
		if _, ok := l.HoldStartSoon(t.Context(), 1); ok || time.Since(began) != startHoldWait {
			t.Fatalf("HoldStartSoon gave up after %v (held %v), want %v", time.Since(began), ok, startHoldWait)
		}

		got := make(chan bool)
		go func() {
			next, ok := l.HoldStart(t.Context(), 1)
			if ok {
				next()
			}
			got <- ok
		}()
		synctest.Wait()
		select {
		case <-got:
			t.Fatal("the next start didn't wait")
		default:
		}
		release()
		if !<-got {
			t.Fatal("the next start never got the hold")
		}
	})
}
