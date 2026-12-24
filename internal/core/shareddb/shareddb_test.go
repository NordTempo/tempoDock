package shareddb

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/store"
)

// While old logins work beside new ones, all of them together have at most
// what the server takes.
func TestOldAndNewLoginsFitTheServer(t *testing.T) {
	var svc store.Service
	room := MaxConnections(svc) - kept
	conns := func(old string, limits ...int) (out []store.ListDatabaseConnectionsRow) {
		for i, limit := range limits {
			out = append(out, store.ListDatabaseConnectionsRow{DatabaseConnection: store.DatabaseConnection{
				ID: int64(i), ConnectionLimit: int64(limit), OldLogin: old,
			}})
		}
		return out
	}
	for name, limits := range map[string][]int{"room for both": {10, 10}, "full": {room - 10, 10}, "nearly full": {room - 15, 10}} {
		total := 0
		for _, l := range limitsOf(svc, conns("old", limits...)) {
			if l.now < 1 || l.old < 1 {
				t.Errorf("%s: a login without connections: %+v", name, l)
			}
			total += l.now + l.old
		}
		if total > room {
			t.Errorf("%s: %d connections of %d", name, total, room)
		}
	}
	if l := limitsOf(svc, conns("", 10))[0]; l != (loginLimits{now: 10}) {
		t.Errorf("without an old login: %+v", l)
	}
}
