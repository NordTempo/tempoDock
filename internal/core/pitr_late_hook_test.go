//go:build !integration

package core

import (
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// TestPITRNoBaseFromAContainerThatDoesntArchive: after a quick off and
// on, the turn-off's release, live without archiving, takes no base
// backup even when its hook runs after the turn-on (here its template
// setup hangs until then): the new archive's first base backup comes
// from the release that archives.
func TestPITRNoBaseFromAContainerThatDoesntArchive(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	setupGaveUp := make(chan struct{}, 2) // releases 1 and 2 find no database to set up
	h.opts.Logger = slog.New(slog.NewTextHandler(signalWriter{"set up data access or query stats", setupGaveUp}, nil))
	h.restart()
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.offBoxBackups()
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	bases := h.watchBases(ss)
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	if rel := h.wait(db, 2); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 2: %s (%s)", rel.Status, rel.Error)
	}
	h.until("the first base backup", func() bool { return bases.taken() == 1 })

	for range 2 {
		select {
		case <-setupGaveUp:
		case <-time.After(5 * time.Second):
			t.Fatal("the template setup never gave up")
		}
	}
	// The database answers no one until hung is closed; its archiver's
	// status is answered at once.
	hung := make(chan struct{})
	var unhang sync.Once
	t.Cleanup(func() { unhang.Do(func() { close(hung) }) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				first := make([]byte, 1)
				if _, err := conn.Read(first); err == nil && first[0] == 'G' {
					_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}")
					return
				}
				<-hung
			}()
		}
	}()
	h.rt.DialTo(ln.Addr().String())

	bases.watch()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(false, 7)); err != nil {
		t.Fatal(err)
	}
	off := h.wait(db, 3)
	if off.Status != apitypes.ReleaseActive {
		t.Fatalf("release 3: %s (%s)", off.Status, off.Error)
	}
	stops := h.rt.HoldStops() // release 3 keeps running until the end
	defer stops()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	unhang.Do(func() { close(hung) })
	h.until("release 3's deploy is done", func() bool { return h.c.deploys.get(off.ID) == nil })
	h.untilNoFirstBase(ss)
	stops()
	if rel := h.wait(db, 4); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 4: %s (%s)", rel.Status, rel.Error)
	}
	h.until("the new archive's base backup", func() bool { return bases.taken() == 2 })
	if seen := bases.nonArchiving(); len(seen) > 0 {
		t.Fatalf("base backups ran while %v didn't archive", seen)
	}
}
