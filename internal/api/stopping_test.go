package api

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// heldWriter holds the first write after a stream's `ready` until release
// closes, as a slow client does; one that never reads fails it then.
type heldWriter struct {
	http.ResponseWriter
	writes     int
	held       chan<- struct{}
	release    <-chan struct{}
	neverReads bool
	deadline   func(time.Time)
}

func (w *heldWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *heldWriter) SetWriteDeadline(t time.Time) error {
	w.deadline(t)
	return nil
}

func (w *heldWriter) Write(b []byte) (int, error) {
	if w.writes++; w.writes == 2 {
		w.held <- struct{}{}
		<-w.release
		if w.neverReads {
			return 0, os.ErrDeadlineExceeded
		}
	}
	return w.ResponseWriter.Write(b)
}

// A stopping daemon drops its live streams at once, one whose client
// stopped reading too, and without `end`, on which clients close for good.
// What ends by itself still gets to: a log read without follow, an upload.
func TestStoppingDropsLiveStreams(t *testing.T) {
	f := newFixture(t)
	stopping, stop := context.WithCancel(context.Background())
	defer stop()
	busy := make(chan struct{}, 3)
	cut := make(chan struct{})
	cutOnce := sync.OnceFunc(func() { close(cut) })
	h := New(f.core, Options{MaxUploadBytes: 1 << 20, Stopping: stopping})
	f.srv.Close()
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Test-Client") {
		case "uploads":
			busy <- struct{}{}
		case "reads slowly":
			w = &heldWriter{ResponseWriter: w, held: busy, release: stopping.Done(), deadline: func(time.Time) {}}
		case "never reads":
			w = &heldWriter{ResponseWriter: w, held: busy, release: cut, neverReads: true, deadline: func(at time.Time) {
				if stopping.Err() != nil && time.Until(at) <= sseCutTimeout {
					cutOnce()
				}
			}}
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(f.srv.Close)

	if resp, body := f.do("deploy", "POST", shopProd+"/services/web/releases", apitypes.DeployImageRequest{}); resp.StatusCode != 202 {
		t.Fatalf("deploy: %d %s", resp.StatusCode, body)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var rel apitypes.Release
		_, body := f.do("read", "GET", shopProd+"/services/web/releases/1", nil)
		if _ = json.Unmarshal(body, &rel); rel.Status == apitypes.ReleaseActive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never became active")
		}
	}
	ctrs, _ := f.rt.List(t.Context())
	f.rt.AddLogs(ctrs[0].Name, "one", "two")

	send := func(client, method, path string, body io.Reader) (*http.Response, error) {
		req, _ := http.NewRequestWithContext(t.Context(), method, f.srv.URL+path, body)
		req.Header.Set("Authorization", "Bearer "+f.tokens["deploy"])
		req.Header.Set("Test-Client", client)
		if body != nil {
			req.Header.Set("Content-Type", "application/x-tar")
		}
		return http.DefaultClient.Do(req)
	}
	open := func(client, path string) io.Reader {
		t.Helper()
		resp, err := send(client, "GET", path, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		br := bufio.NewReader(resp.Body)
		if line, err := br.ReadString('\n'); err != nil || line != "event: ready\n" {
			t.Fatalf("%s: first line %q, %v", path, line, err)
		}
		return br
	}
	live := map[string]io.Reader{
		"events":                       open("", "/api/v1/events"),
		"followed logs":                open("", shopProd+"/services/web/logs?follow=true"),
		"logs its client doesn't read": open("never reads", shopProd+"/services/web/logs?follow=true"),
	}
	backlog := open("reads slowly", shopProd+"/services/web/logs")
	pr, pw := io.Pipe()
	uploaded := make(chan error, 1)
	go func() {
		resp, err := send("uploads", "POST", shopProd+"/services/web/releases/source", pr)
		if err == nil {
			_ = resp.Body.Close()
		}
		uploaded <- err
	}()
	for range 3 {
		<-busy
	}

	stop()
	down := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		down <- f.srv.Config.Shutdown(ctx)
	}()
	for name, r := range live {
		if rest, err := io.ReadAll(r); err == nil || strings.Contains(string(rest), "event: end") {
			t.Errorf("%s ended (%v) with %q, want it cut off", name, err, rest)
		}
	}
	if rest, err := io.ReadAll(backlog); err != nil || !strings.HasSuffix(string(rest), "event: end\ndata: {}\n\n") {
		t.Errorf("a log read without follow was cut off (%v): %q", err, rest)
	}
	_ = pw.Close()
	if err := <-uploaded; err != nil {
		t.Errorf("an upload under way got no answer: %v", err)
	}
	if err := <-down; err != nil {
		t.Errorf("shutdown: %v", err)
	}
}

// deadlines records the last write deadline set on a response.
type deadlines struct {
	http.ResponseWriter
	last time.Time
}

func (d *deadlines) SetWriteDeadline(t time.Time) error { d.last = t; return nil }

// A write that starts after the stop gets the short deadline too: the usual
// one outlasts the daemon's grace for open requests.
func TestStoppingBoundsLaterWrites(t *testing.T) {
	stopping, stop := context.WithCancel(t.Context())
	d := &deadlines{ResponseWriter: httptest.NewRecorder()}
	w := &sseWriter{stopping: stopping, w: d, rc: http.NewResponseController(d)}
	left := func() time.Duration {
		if err := w.write(sseEvent{name: "log", data: []byte("{}")}); err != nil {
			t.Fatal(err)
		}
		return time.Until(d.last)
	}
	if got := left(); got <= sseCutTimeout {
		t.Fatalf("a live stream's write has %v", got)
	}
	stop()
	if got := left(); got > sseCutTimeout {
		t.Fatalf("a write after the stop has %v, want at most %v", got, sseCutTimeout)
	}
}
