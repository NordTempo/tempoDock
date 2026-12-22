package docker

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

const logBuffer = 256

// Logs streams a managed container's stdout and stderr as lines.
func (r *Runtime) Logs(ctx context.Context, id string, opts node.LogOptions) (<-chan node.LogLine, error) {
	if _, err := r.inspect(ctx, id); err != nil {
		return nil, err
	}
	return r.streamLogs(ctx, id, opts, false)
}

// streamLogs streams a container's output. A container with a TTY has
// one raw stream, without stdcopy's frame headers.
func (r *Runtime) streamLogs(ctx context.Context, id string, opts node.LogOptions, tty bool) (<-chan node.LogLine, error) {
	o := client.ContainerLogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Timestamps: true,
		Follow:     opts.Follow,
	}
	if opts.Tail > 0 {
		o.Tail = strconv.Itoa(opts.Tail)
	}
	if !opts.Since.IsZero() {
		o.Since = fmt.Sprintf("%d.%09d", opts.Since.Unix(), opts.Since.Nanosecond())
	}
	rc, err := r.cli.ContainerLogs(ctx, id, o)
	if err != nil {
		return nil, fmt.Errorf("logs for container %s: %w", id, err)
	}

	ch := make(chan node.LogLine, logBuffer)
	go func() {
		defer close(ch)
		defer func() { _ = rc.Close() }()
		emit := func(l node.LogLine) error {
			select {
			case ch <- l:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		stdout := &lineWriter{stream: "stdout", emit: emit}
		stderr := &lineWriter{stream: "stderr", emit: emit}
		var err error
		if tty {
			_, err = io.Copy(stdout, rc)
		} else {
			_, err = stdcopy.StdCopy(stdout, stderr, rc)
		}
		if stdout.flush() == nil {
			_ = stderr.flush()
		}
		if err != nil && ctx.Err() == nil {
			_ = emit(node.LogLine{Err: fmt.Errorf("logs for container %s: %w", id, err)})
		}
	}()
	return ch, nil
}

// maxLogLine bounds one line, its timestamp included: past it the rest of
// the line, up to its newline, is dropped, as the node link truncates
// lines (remote's maxLogText). Without it a container that never writes
// a newline grows the buffer without bound, and log drains follow every
// container all the time (ADR 0046).
const maxLogLine = 64 << 10

type lineWriter struct {
	stream string
	emit   func(node.LogLine) error
	buf    []byte

	skip bool
}

func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if w.skip {
			if i < 0 {
				return n, nil
			}
			w.skip, p = false, p[i+1:]
			continue
		}
		if i < 0 {
			if len(w.buf)+len(p) <= maxLogLine {
				w.buf = append(w.buf, p...)
				return n, nil
			}
			w.buf = append(w.buf, p[:maxLogLine-len(w.buf)]...)
			w.skip, p = true, nil
		} else {
			w.buf = append(w.buf, p[:min(i, max(0, maxLogLine-len(w.buf)))]...)
			p = p[i+1:]
		}
		line := string(truncateRunes(w.buf))
		w.buf = w.buf[:0]
		if err := w.emit(w.parse(line)); err != nil {
			return 0, err
		}
	}
	return n, nil
}

func truncateRunes(b []byte) []byte {
	if len(b) < maxLogLine {
		return b
	}
	for i := len(b) - 1; i >= max(0, len(b)-utf8.UTFMax); i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return b[:i]
			}
			return b
		}
	}
	return b
}

func (w *lineWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	line := string(w.buf)
	w.buf = nil
	return w.emit(w.parse(line))
}

func (w *lineWriter) parse(line string) node.LogLine {
	line = strings.TrimSuffix(line, "\r")
	l := node.LogLine{Stream: w.stream, Text: line}
	if ts, text, ok := strings.Cut(line, " "); ok {
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			l.Time, l.Text = t, text
		}
	}
	return l
}
