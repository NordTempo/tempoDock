package pitr

import (
	"slices"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

func TestForget(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	base := func(id int64, daysAgo int) store.Backup {
		at := now.Add(-time.Duration(daysAgo) * 24 * time.Hour)
		return store.Backup{ID: id, SnapshotID: "s", ConsistentAt: &at}
	}
	bases := []store.Backup{base(1, 10), base(2, 9), base(3, 8), base(4, 3), base(5, 0)}
	ids := func(bs []store.Backup) []int64 {
		var out []int64
		for _, b := range bs {
			out = append(out, b.ID)
		}
		return out
	}
	// On: the newest before the window stays, the window's start replays from it.
	if got := ids(Forget(bases, now, 7, true)); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("on: forget %v", got)
	}
	// Off: the window ages out.
	if got := ids(Forget(bases, now, 7, false)); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Fatalf("off: forget %v", got)
	}
}

func TestDroppable(t *testing.T) {
	p := "dock-backups/dock-wal/s7/"
	from := map[string]string{"g2": "000000010000000000000010"}
	for key, drop := range map[string]bool{
		p + "g2/00000001000000000000000F@1": true,  // before the oldest kept base
		p + "g2/000000010000000000000010@1": false, // its start
		p + "g2/00000002.history@1":         false, // history stays
		p + "g1/000000010000000000000099@1": true,  // no base of g1 left
		p + "g3/000000010000000000000001@1": false, // the current one, before its first base
		"elsewhere/x":                       false,
	} {
		if got := Droppable(p, key, from, true, "g3"); got != drop {
			t.Errorf("%s: drop %v", key, got)
		}
	}
	if !Droppable(p, p+"g3/000000010000000000000001@1", from, false, "g3") {
		t.Error("off: the old current generation was kept")
	}
}

func TestFirstBaseLooksAgain(t *testing.T) {
	var s State
	if !s.HoldFirstBase(1) {
		t.Fatal("the first caller didn't get the claim")
	}
	if s.HoldFirstBase(1) {
		t.Fatal("a second caller got a held claim")
	}
	if !s.ReleaseFirstBase(1) {
		t.Fatal("the holder wasn't asked to look again")
	}
	if s.ReleaseFirstBase(1) {
		t.Fatal("the holder looked again twice for one ask")
	}
	if !s.HoldFirstBase(1) {
		t.Fatal("the released claim stayed held")
	}
}

func TestArchives(t *testing.T) {
	quoted := "docker-entrypoint.sh postgres"
	for _, f := range ArchiveFlags(1) {
		quoted += " '" + f + "'"
	}
	for _, tc := range []struct {
		spec node.ContainerSpec
		want bool
	}{
		{node.ContainerSpec{Cmd: quoted}, true},
		{node.ContainerSpec{Args: append([]string{"postgres"}, ArchiveFlags(1)...)}, true},
		{node.ContainerSpec{Args: append([]string{"postgres"}, ArchiveFlags(2)...)}, false},
		{node.ContainerSpec{Cmd: "docker-entrypoint.sh postgres -c archive_mode=on -c 'archive_command=cp %p /mnt/%f'"}, false},
		{node.ContainerSpec{Args: []string{"postgres"}}, false},
	} {
		if got := Archives(tc.spec, 1); got != tc.want {
			t.Errorf("Archives(%+v) = %v", tc.spec, got)
		}
	}
}
