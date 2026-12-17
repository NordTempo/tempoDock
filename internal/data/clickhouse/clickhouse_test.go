package clickhouse

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/NordTempo/tempoDock/internal/data"
)

func TestCachedClientDialsTheRequestsTarget(t *testing.T) {
	e := New()
	defer e.Close()
	target := func(dials *atomic.Int32) data.Target {
		return data.Target{ServiceID: 1, Dial: func(context.Context) (net.Conn, error) {
			dials.Add(1)
			return nil, errors.New("refused")
		}}
	}
	cred := data.Credentials{User: "dock_reader", Password: "pw"}
	var old, replaced atomic.Int32
	if err := e.exec(t.Context(), target(&old), cred, "SELECT 1"); err == nil || old.Load() == 0 {
		t.Fatalf("first call: %v, %d dials", err, old.Load())
	}
	before := old.Load()
	if err := e.exec(t.Context(), target(&replaced), cred, "SELECT 1"); err == nil || replaced.Load() == 0 || old.Load() != before {
		t.Errorf("after a replacement: %v, %d dials to the new target, %d more to the old", err, replaced.Load(), old.Load()-before)
	}
}
