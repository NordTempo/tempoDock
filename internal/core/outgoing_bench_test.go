package core

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

// BenchmarkOutgoingTick50 is the minute tick's outgoing step for a server
// whose 50 services each called 5 hosts, 5 paths each, with 2 statuses.
// Core isn't started, so nothing else runs.
func BenchmarkOutgoingTick50(b *testing.B) {
	ctx := context.Background()
	dir := b.TempDir()
	st := openTestStore(b, filepath.Join(dir, "dock.db"))
	defer func() { _ = st.Close() }()
	box, _ := secrets.New(bytes.Repeat([]byte{7}, secrets.KeySize))
	cfg := config.Default()
	cfg.DataDir = dir
	c, err := New(ctx, Options{Config: cfg, Store: st, Secrets: box, Runtime: fake.New(), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := c.CreateProject(ctx, testSystem, apitypes.CreateProjectRequest{Name: "shop"}); err != nil {
		b.Fatal(err)
	}
	sent := make([]node.ReleaseOutgoing, 50)
	for i := range sent {
		svc, err := c.CreateService(ctx, testSystem, EnvRef{"shop", "production"}, apitypes.CreateServiceRequest{Name: fmt.Sprintf("s%d", i), Image: "app:1"})
		if err != nil {
			b.Fatal(err)
		}
		sealed, err := c.sealConfig(relconfig.Config{}, svc.ID, 1)
		if err != nil {
			b.Fatal(err)
		}
		rel, err := st.CreateRelease(ctx, store.CreateReleaseParams{ServiceID: svc.ID, Number: 1, Source: "image", Config: sealed})
		if err != nil {
			b.Fatal(err)
		}
		sent[i] = node.ReleaseOutgoing{Service: svc.ID, Release: rel.ID}
		for j := range 5 {
			h := called(fmt.Sprintf("api%d.example", j), 100, 1)
			h.Paths = nil
			for k := range 5 {
				h.Paths = append(h.Paths, node.OutgoingPath{Method: "GET", Path: fmt.Sprintf("/v1/things/:id/part%d", k), Requests: 20})
			}
			sent[i].Hosts = append(sent[i].Hosts, h)
		}
	}
	srv, err := st.GetServer(ctx, c.localID)
	if err != nil {
		b.Fatal(err)
	}
	col := newCollector()
	at := time.Now().Truncate(time.Hour)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		col.samples = []serverSample{{srv: srv, outgoing: sent}}
		c.outgoingTick(ctx, col, at.Add(time.Duration(i)*time.Minute), at.Unix()+int64(i)*60)
	}
	var n int
	if err := st.DB.QueryRow("SELECT count(*) FROM outgoing_paths").Scan(&n); err != nil || n < 1250 {
		b.Fatalf("%d paths stored, %v", n, err)
	}
}
