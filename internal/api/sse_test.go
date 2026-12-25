package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// A stream announces `ready` once it is subscribed, so an action taken
// after it is never missed; release events carry their sequence as `id:`.
func TestEventStreamReadyAndIDs(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", f.srv.URL+"/api/v1/events?project=shop", nil)
	req.Header.Set("Authorization", "Bearer "+f.tokens["deploy"])
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Body.Close() }()
	sc := bufio.NewScanner(stream.Body)
	if !sc.Scan() || sc.Text() != "event: ready" {
		t.Fatalf("first line %q, want the ready event", sc.Text())
	}

	if resp, body := f.do("deploy", "POST", shopProd+"/services/web/releases", apitypes.DeployImageRequest{}); resp.StatusCode != 202 {
		t.Fatalf("deploy: %d %s", resp.StatusCode, body)
	}
	var id string
	for sc.Scan() {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "id: "); ok {
			id = v
			continue
		}
		if v, ok := strings.CutPrefix(line, "data: "); ok && id != "" {
			var ev apitypes.Event
			if err := json.Unmarshal([]byte(v), &ev); err != nil {
				t.Fatal(err)
			}
			if ev.ReleaseEvent == nil || strconv.FormatInt(ev.ReleaseEvent.Seq, 10) != id {
				t.Fatalf("id %s for event %+v", id, ev)
			}
			// History has the same sequence numbers.
			_, body := f.do("read", "GET", shopProd+"/services/web/releases/1", nil)
			var rel apitypes.Release
			_ = json.Unmarshal(body, &rel)
			if len(rel.Events) == 0 || rel.Events[0].Seq != ev.ReleaseEvent.Seq {
				t.Fatalf("history %+v, live seq %d", rel.Events, ev.ReleaseEvent.Seq)
			}
			return
		}
	}
	t.Fatal("no release event with an id")
}

// A stream that fails before it is live answers with a plain problem.
func TestStreamErrorBeforeReadyIsProblem(t *testing.T) {
	f := newFixture(t)
	if resp, _ := f.do("deploy", "POST", shopProd+"/services/web/releases", apitypes.DeployImageRequest{}); resp.StatusCode != 202 {
		t.Fatal("deploy failed")
	}
	// Active, not just started: before that there is no active release.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var rel apitypes.Release
		_, body := f.do("read", "GET", shopProd+"/services/web/releases/1", nil)
		_ = json.Unmarshal(body, &rel)
		if rel.Status == apitypes.ReleaseActive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never became active: %s", body)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Removed outside the platform.
	ctrs, _ := f.rt.List(context.Background())
	_ = f.rt.Stop(context.Background(), ctrs[0].ID, 0)
	if err := f.rt.Remove(context.Background(), ctrs[0].ID, node.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	resp, body := f.do("read", "GET", shopProd+"/services/web/logs", nil)
	if resp.StatusCode != 404 || !strings.Contains(string(body), "is gone") {
		t.Fatalf("logs of a removed container: %d %s", resp.StatusCode, body)
	}
}

// /events carries build log lines unless told not to, so older clients
// keep them, and ignores a parameter it doesn't know, so a newer client
// can follow an older daemon.
func TestEventStreamBuildLog(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	want := map[string]bool{"": true, "?build_log=true": true, "?from_a_newer_client=1": true, "?build_log=false": false}
	streams := map[string]*bufio.Scanner{}
	for query := range want {
		req, _ := http.NewRequestWithContext(ctx, "GET", f.srv.URL+"/api/v1/events"+query, nil)
		req.Header.Set("Authorization", "Bearer "+f.tokens["deploy"])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		if !sc.Scan() || sc.Text() != "event: ready" {
			t.Fatalf("%q: status %d, first line %q", query, resp.StatusCode, sc.Text())
		}
		streams[query] = sc
	}
	if resp, body := f.do("deploy", "POST", shopProd+"/services/web/releases", apitypes.DeployImageRequest{}); resp.StatusCode != 202 {
		t.Fatalf("deploy: %d %s", resp.StatusCode, body)
	}
	for query, sc := range streams {
		lines, live := 0, false
		for !live && sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}
			var ev apitypes.Event
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				t.Fatal(err)
			}
			if ev.Type == apitypes.EventBuildLog {
				lines++
			}
			live = ev.Release != nil && ev.Release.Status == apitypes.ReleaseActive
		}
		if !live || (lines > 0) != want[query] {
			t.Errorf("%q: %d build log lines, live %v; want lines %v", query, lines, live, want[query])
		}
	}
}

// With ping=true heartbeats are events, the first right after ready; other
// clients (an older CLI prints events it doesn't know) get none. A stream
// opened for someone else than the caller is refused.
func TestEventStreamPingAndUser(t *testing.T) {
	f := newFixture(t)
	open := func(query string) (int, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", f.srv.URL+"/api/v1/events"+query, nil)
		req.Header.Set("Authorization", "Bearer "+f.tokens["deploy"])
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b := make([]byte, 256)
		n, _ := res.Body.Read(b)
		return res.StatusCode, string(b[:n])
	}
	const ready = "event: ready\ndata: {}\n\n"
	if code, got := open("?ping=true"); code != http.StatusOK || got != ready+"event: ping\ndata: {}\n\n" {
		t.Errorf("ping=true: %d %q", code, got)
	}
	if code, got := open(""); code != http.StatusOK || got != ready {
		t.Errorf("without ping: %d %q", code, got)
	}
	if code, got := open("?user=ada@example.com"); code != http.StatusConflict {
		t.Errorf("another user: %d %q", code, got)
	}
}
