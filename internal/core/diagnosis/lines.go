package diagnosis

import (
	"bufio"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// ContainerLines is how many lines of a container's output the rules read.
const ContainerLines = 60

const lineBytes = 400

// LogLine is l as a diagnosis quotes it: its time, stream and text.
func LogLine(l node.LogLine) string {
	s := l.Time.UTC().Format(time.RFC3339) + " "
	if l.Stream == "stderr" {
		s += "[stderr] "
	}
	return Cut(s + l.Text)
}

// Cut shortens a line to what a diagnosis keeps of one.
func Cut(s string) string {
	if len(s) <= lineBytes {
		return s
	}
	i := lineBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + "…"
}

// TailFile is the last n lines of a file that aren't blank, cut; none when
// it can't be read.
func TailFile(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	ring := make([]string, 0, n)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(ring) == n {
			copy(ring, ring[1:])
			ring = ring[:n-1]
		}
		ring = append(ring, Cut(line))
	}
	return ring
}

// Tail is the last n lines of s, cut.
func Tail(s string, n int) []string {
	t := LastLines(s, n)
	if t == "" {
		return []string{}
	}
	out := strings.Split(t, "\n")
	for i, l := range out {
		out[i] = Cut(strings.TrimRight(l, "\r"))
	}
	return out
}

// LastLines is the end of s, at most n lines of it.
func LastLines(s string, n int) string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return ""
	}
	i := len(s)
	for range n {
		j := strings.LastIndexByte(s[:i], '\n')
		if j < 0 {
			return s
		}
		i = j
	}
	return s[i+1:]
}

// Lines is texts as a diagnosis's lines, none of them matched.
func Lines(texts []string) []apitypes.DiagnosisLine {
	out := make([]apitypes.DiagnosisLine, len(texts))
	for i, t := range texts {
		out[i].Text = t
	}
	return out
}
