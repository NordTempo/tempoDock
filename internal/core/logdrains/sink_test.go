package logdrains

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testService is a Service whose goroutines run plainly, for tests.
func testService(t *testing.T) *Service {
	return New(Deps{
		Log: slog.New(slog.DiscardHandler), Ctx: t.Context(),
		Go: func(_ string, fn func()) { go fn() }, Safely: func(_ string, fn func()) { fn() },
	})
}

// Loki gets one stream per service and output stream, labelled, with its
// lines in order and nanosecond timestamps.
func TestLokiPayload(t *testing.T) {
	web := NewSource("shop", "production", "web", 3)
	worker := NewSource("shop", "production", "worker", 7)
	at := time.Unix(1700000000, 123)
	batch := []Record{
		{Time: at, Stream: "stdout", Text: "a", Src: web},
		{Time: at.Add(1), Stream: "stderr", Text: "b \"quoted\"", Src: web},
		{Time: at.Add(2), Stream: "stdout", Text: "c", Src: worker},
		{Time: at.Add(3), Stream: "stdout", Text: "d", Src: web},
	}
	var got struct {
		Streams []struct {
			Stream map[string]string `json:"stream"`
			Values [][2]string       `json:"values"`
		} `json:"streams"`
	}
	body := appendLoki(nil, batch)
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	type stream struct {
		labels string
		values [][2]string
	}
	var streams []stream
	for _, s := range got.Streams {
		streams = append(streams, stream{s.Stream["project"] + "/" + s.Stream["environment"] + "/" + s.Stream["service"] + "/" + s.Stream["stream"], s.Values})
	}
	ns := func(d int64) string { return strconv.FormatInt(at.UnixNano()+d, 10) }
	want := []stream{
		{"shop/production/web/stdout", [][2]string{{ns(0), "a"}, {ns(3), "d"}}},
		{"shop/production/web/stderr", [][2]string{{ns(1), "b \"quoted\""}}},
		{"shop/production/worker/stdout", [][2]string{{ns(2), "c"}}},
	}
	if len(streams) != len(want) {
		t.Fatalf("streams = %+v", streams)
	}
	for i := range want {
		if streams[i].labels != want[i].labels || !slices.Equal(streams[i].values, want[i].values) {
			t.Fatalf("stream %d = %+v, want %+v", i, streams[i], want[i])
		}
	}
}

// JSON lines are valid JSON whatever an app writes: quotes, control
// characters, invalid UTF-8.
func TestNDJSONEscaping(t *testing.T) {
	src := NewSource("shop", "production", "web", 1)
	texts := []string{`say "hi"\n`, "tab\there\x01\x1f", "bad \xff utf-8", "ünïcode ✓", "</script>"}
	var batch []Record
	for _, s := range texts {
		batch = append(batch, Record{Time: time.Now(), Stream: "stdout", Text: s, Src: src})
	}
	lines := strings.Split(strings.TrimSuffix(string(appendNDJSON(nil, batch)), "\n"), "\n")
	if len(lines) != len(texts) {
		t.Fatalf("%d lines for %d texts", len(lines), len(texts))
	}
	for i, l := range lines {
		var got struct {
			Text    string `json:"text"`
			Service string `json:"service"`
			Release int64  `json:"release"`
		}
		if err := json.Unmarshal([]byte(l), &got); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		want, _ := json.Marshal(texts[i]) // encoding/json's view of the text
		var wantText string
		_ = json.Unmarshal(want, &wantText)
		if got.Text != wantText || got.Service != "web" || got.Release != 1 {
			t.Fatalf("line %d = %+v, want text %q", i, got, wantText)
		}
	}
}

// A syslog message carries the source as host and app, the stream as
// message ID, and stderr as severity err.
func TestSyslogStderr(t *testing.T) {
	src := NewSource("shop", "production", "web", 1)
	msg := string(appendSyslog(nil, Record{Time: time.Unix(0, 0), Stream: "stderr", Text: "boom", Src: src}))
	if want := "<11>1 1970-01-01T00:00:00.000000Z shop.production web - stderr - boom"; msg != want {
		t.Fatalf("stderr message = %q, want %q", msg, want)
	}
}

// A syslog write blocked on a server that stopped reading ends as soon
// as the delivery's context does, not at SendTimeout: removing the
// drain or closing the daemon would otherwise wait for it.
func TestSyslogDrainStuckWriteEndsOnCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	srv, err := ln.Accept() // never read
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	_ = client.(*net.TCPConn).SetWriteBuffer(4096)
	_ = srv.(*net.TCPConn).SetReadBuffer(4096)

	d := &Drain{ctx: t.Context(), cfg: Config{URL: "tcp://" + ln.Addr().String()}}
	d.conn.conn, d.conn.used = client, time.Now()
	src := NewSource("shop", "production", "web", 1)
	batch := make([]Record, 64) // 4 MB: far past both buffers
	for i := range batch {
		batch[i] = Record{Time: time.Now(), Stream: "stdout", Text: strings.Repeat("x", 64<<10), Src: src}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan error, 1)
	go func() { done <- testService(t).sendSyslog(ctx, d, batch, new(bytes.Buffer)) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a write to a server that stopped reading succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the write didn't end with its context")
	}
}
