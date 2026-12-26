package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
)

// TestLogStreamFlushes: lines that wait together leave in one flush, a line
// with none behind it leaves at once, and the last lines leave with the end
// or the error after them.
func TestLogStreamFlushes(t *testing.T) {
	for name, last := range map[string]error{"end": nil, "error": errors.New("disk read failed")} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ch := make(chan node.LogLine, 256)
				var want []string
				add := func(n int) {
					for range n {
						want = append(want, fmt.Sprint("line ", len(want)))
						ch <- node.LogLine{Stream: "stdout", Text: want[len(want)-1]}
					}
				}
				add(200)
				w := &flushRecorder{ResponseWriter: httptest.NewRecorder()}
				go serveLogs(func(context.Context, empty) (<-chan node.LogLine, error) { return ch, nil })(w, newStreamRequest())
				start := time.Now()
				synctest.Wait()
				w.expect(t, want, false, nil)
				if w.flushes != 2 {
					t.Fatalf("%d flushes for the stream's start and 200 waiting lines, want 2", w.flushes)
				}
				for range 3 {
					add(1)
					synctest.Wait()
					w.expect(t, want, false, nil)
				}
				if d := time.Since(start); d != 0 {
					t.Fatalf("a line on a quiet stream waited %v", d)
				}
				add(100)
				if last != nil {
					ch <- node.LogLine{Err: last}
				}
				close(ch)
				synctest.Wait()
				w.expect(t, want, true, last)
			})
		})
	}
}

// TestLogReaderLeavesMidBurst: a reader that goes away while lines pour in
// got every line up to there in order, and the node stops.
func TestLogReaderLeavesMidBurst(t *testing.T) {
	h := newHarness(t)
	ct := h.start("web-1")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lines, err := h.client.Logs(ctx, ct.ID, node.LogOptions{Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for i := 0; ; i++ {
			select {
			case h.rt.logs <- node.LogLine{Stream: "stdout", Text: fmt.Sprint("line ", i)}:
			case <-ctx.Done():
				return
			}
		}
	}()
	for i := range 2000 {
		if l := recv(t, lines); l.Text != fmt.Sprint("line ", i) {
			t.Fatalf("line %d = %+v", i, l)
		}
	}
	cancel()
	waitClosed(t, lines)
	recv(t, h.rt.logsEnded)
}

func newStreamRequest() *http.Request {
	return httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}\n"))
}

// flushRecorder keeps what was flushed apart from what still waits.
type flushRecorder struct {
	http.ResponseWriter
	waiting, sent bytes.Buffer
	flushes       int
}

func (w *flushRecorder) Write(p []byte) (int, error) { return w.waiting.Write(p) }

func (w *flushRecorder) Flush() {
	w.flushes++
	_, _ = w.waiting.WriteTo(&w.sent)
}

// expect fails unless exactly these log lines were flushed, in order, and
// the end frame, with the error, only when ended.
func (w *flushRecorder) expect(t *testing.T, lines []string, ended bool, failed error) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(w.sent.Bytes()))
	for i := 0; ; i++ {
		var f frame
		err := dec.Decode(&f)
		if i < len(lines) {
			var l wireLogLine
			if err != nil || json.Unmarshal(f.Item, &l) != nil || l.Text != lines[i] {
				t.Fatalf("flushed frame %d = %+v, %v, want %q", i, f, err, lines[i])
			}
			continue
		}
		if !ended {
			if !errors.Is(err, io.EOF) {
				t.Fatalf("flushed %+v, %v after the last line", f, err)
			}
			return
		}
		if err != nil || !f.End || (f.Error != nil) != (failed != nil) || (failed != nil && !strings.Contains(f.Error.Message, failed.Error())) {
			t.Fatalf("last frame = %+v, %v, want the end with error %v", f, err, failed)
		}
		return
	}
}
