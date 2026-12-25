package errparse

import (
	"slices"
	"strings"
)

// Limits on one event: lines past them still belong to it (a long trace
// isn't split into many errors) but aren't kept in its sample.
const (
	// MaxLines and MaxSample cap an event's sample.
	MaxLines  = 50
	MaxSample = 8 << 10

	maxTitle = 200

	maxFrames = 3
)

// Event is one error: one line, or a stack trace's lines.
type Event struct {
	// Fingerprint is 16 hex digits, the same for the same error: its
	// type, its message without numbers, IDs and quoted values, and its
	// top three stack frames without line numbers.
	Fingerprint string
	// Title is the error's type and message, on one line; Culprit its
	// top frame as written, with its line ("main.handler
	// (/app/main.go:42)"), or "" without a stack.
	Title, Culprit string
	// Sample is the event's lines as written, at most MaxLines and
	// MaxSample bytes.
	Sample string
	// Expected says the error is one Dock knows to happen now and then
	// without the app failing: it is worth showing only when it spikes.
	Expected bool
}

type mode uint8

const (
	modeNone mode = iota
	modeLine
	modeStack
	modeGo
	modePython
	modeNpm
	modePage
)

const pyTraceback = "Traceback (most recent call last):"

// Assembler turns one container's lines into events. Feed it every line
// in order with Line; Flush when the stream ends, or when an open event
// has had no line for a while. It keeps at most one event's sample
// (MaxSample) and the last line outside an event, so its memory is
// bounded. Not safe for concurrent use.
type Assembler struct {
	mode mode

	head string

	lines  int
	sample []byte

	frames  []string
	culprit string

	goFunc     string
	goroutines int

	cause bool

	pyDone   bool
	pyFrames []pyFrame

	stopped bool

	quoted bool

	page page

	prev string

	started int
}

type pyFrame struct{ norm, raw string }

// Open reports whether an event is being assembled.
func (a *Assembler) Open() bool { return a.mode != modeNone }

// Started counts the events begun so far: after a Line, it says whether
// that line began one, also when the event before it was no error.
func (a *Assembler) Started() int { return a.started }

// Line feeds the next line. It returns the event this line ended, if
// any: an event ends at the first line that doesn't continue it.
func (a *Assembler) Line(s string) (Event, bool) {
	if a.mode == modeNone {
		a.start(s)
		return Event{}, false
	}
	if a.quoted && a.lines == 1 && isCaret(s) {

		a.reset()
		return Event{}, false
	}
	if a.continues(s) {
		a.add(s)
		return Event{}, false
	}
	ev, ok := a.finish()
	a.start(s)
	return ev, ok
}

// Flush ends the open event, if any, and returns it.
func (a *Assembler) Flush() (Event, bool) {
	if a.mode == modeNone {
		return Event{}, false
	}
	return a.finish()
}

func (a *Assembler) start(s string) {
	switch {
	case pageStart(s) >= 0 && !raises(s):
		a.startPage(s)
	case isTag(s) && a.startPage(a.prev):
		a.add(a.prev)
		a.page.line(s)
	case strings.HasPrefix(s, pyTraceback):
		a.mode = modePython
	case strings.HasPrefix(s, "panic: ") || strings.HasPrefix(s, "fatal error: "):
		a.mode, a.head = modeGo, s
	case isNpm(s):
		a.mode, a.head = modeNpm, s
		a.npmLine(s)
	case a.prev != "" && isAtFrame(s) && looksLikeException(a.prev):
		a.mode, a.head = modeStack, a.prev
		a.add(a.prev)
		a.continues(s)
	case LineLevel(s) == LevelError && !nodeLocation(s) && !routine(s):
		a.mode, a.head, a.quoted = modeLine, s, nodeLocation(a.prev)
	default:
		a.prev = s
		return
	}
	a.prev = ""
	a.started++
	a.add(s)
}

func raises(s string) bool {
	return looksLikeException(s) || strings.HasPrefix(s, "panic: ") || strings.HasPrefix(s, "fatal error: ") || isNpm(s)
}

// startPage starts an HTML page if s, the text before it included, does.
func (a *Assembler) startPage(s string) bool {
	at := pageStart(s)
	if at < 0 {
		return false
	}
	a.mode, a.head = modePage, strings.TrimRight(s[:at], " \t:")
	a.page.line(s)
	return true
}

func (a *Assembler) add(s string) {
	a.lines++
	if a.lines > MaxLines || len(a.sample) >= MaxSample {
		return
	}
	if len(a.sample) > 0 {
		a.sample = append(a.sample, '\n')
	}
	room := MaxSample - len(a.sample)
	if len(s) > room {
		s = cutUTF8(s, room)
	}
	a.sample = append(a.sample, s...)
}

func (a *Assembler) continues(s string) bool {
	if a.lines == 1 && a.mode != modePage && isTag(s) && a.startPage(a.head) {
		a.page.line(s)
		return true
	}
	switch a.mode {
	case modePython:
		return a.pythonLine(s)
	case modeGo:
		return a.goLine(s)
	case modeNpm:
		if !isNpm(s) {
			return false
		}
		a.npmLine(s)
		return true
	case modePage:
		if a.lines == 1 && a.page.failed && isAtFrame(s) {
			a.mode, a.head = modeStack, string(a.sample)
			break
		}
		if !a.page.continues(s, a.lines) {
			return false
		}
		a.page.line(s)
		return true
	default:
	}
	switch {
	case strings.HasPrefix(s, "goroutine ") && strings.Contains(s, " ["):

		a.mode = modeGo
		return a.goLine(s)
	case isAtFrame(s):
		a.mode = modeStack
		if !a.cause {
			a.frame(strings.TrimPrefix(strings.TrimSpace(s), "at "))
		}
		return true
	case strings.HasPrefix(s, "Caused by: "):
		a.cause = true
		return true
	case a.mode == modeStack && strings.HasPrefix(s, "Emitted '"):

		a.cause = true
		return true
	case s != "" && isSpace(s[0]):
		return true
	case a.mode == modeLine && a.lines == 1 && looksLikeException(s) && knownFate(s) == fateError:

		a.head = s
		return true
	}
	return false
}

func (a *Assembler) pythonLine(s string) bool {
	switch {
	case strings.HasPrefix(s, pyTraceback):
		a.pyDone, a.pyFrames = false, a.pyFrames[:0]
		return true
	case strings.HasPrefix(s, "During handling of the above exception") || strings.HasPrefix(s, "The above exception was the direct cause"):
		return true
	case s == "":
		return true
	case a.pyDone:
		return false
	case isSpace(s[0]):
		if f, ok := pythonFrame(s); ok {
			a.pyFrames = append(a.pyFrames, f)
			if len(a.pyFrames) > maxFrames {
				a.pyFrames = append(a.pyFrames[:0], a.pyFrames[len(a.pyFrames)-maxFrames:]...)
			}
		}
		return true
	}

	a.head, a.pyDone = s, true
	return true
}

func pythonFrame(s string) (pyFrame, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(s), `File "`)
	if !ok {
		return pyFrame{}, false
	}
	file, rest, ok := strings.Cut(rest, `"`)
	if !ok {
		return pyFrame{}, false
	}
	line := ""
	if r, ok := strings.CutPrefix(rest, ", line "); ok {
		line = r[:digits(r)]
	}
	fn := ""
	if _, f, ok := strings.Cut(rest, ", in "); ok {
		fn = f
	}
	raw := fn + " (" + file + ":" + line + ")"
	return pyFrame{norm: Normalize(fn + " (" + file + ")"), raw: raw}, true
}

func npmRest(s string) (rest string, ok bool) {
	if len(s) < 8 || s[0] != 'n' {
		return "", false
	}
	for _, p := range [...]string{"npm error", "npm ERR!"} {
		if r, ok := strings.CutPrefix(s, p); ok && (r == "" || r[0] == ' ') {
			return strings.TrimPrefix(r, " "), true
		}
	}
	return "", false
}

func isNpm(s string) bool {
	_, ok := npmRest(s)
	return ok
}

func (a *Assembler) npmLine(s string) {
	rest, _ := npmRest(s)
	if npmStopped(rest) {
		a.stopped = true
	}
	head, _ := npmRest(a.head)
	if npmBoilerplate(head) && !npmBoilerplate(rest) {
		a.head = s
	}
}

func npmStopped(rest string) bool {
	switch rest {
	case "signal SIGTERM", "signal SIGINT", "code 143", "code 130":
		return true
	}
	return false
}

func npmBoilerplate(rest string) bool {
	if rest == "" {
		return true
	}
	for _, p := range [...]string{"path ", "command", "errno ", "syscall ", "A complete log of this run"} {
		if strings.HasPrefix(rest, p) {
			return true
		}
	}
	return false
}

func (a *Assembler) goLine(s string) bool {
	switch {
	case s == "":
		return true
	case strings.HasPrefix(s, "goroutine ") && strings.Contains(s, " ["):
		a.goroutines++
		a.goFunc = ""
		return true
	case s[0] == '\t':
		if a.goFunc != "" && a.goroutines == 1 {
			loc, _, _ := strings.Cut(strings.TrimSpace(s), " ")
			a.goFrame(a.goFunc, loc)
		}
		a.goFunc = ""
		return true
	case strings.HasPrefix(s, "[signal ") || strings.HasPrefix(s, "exit status ") ||
		strings.HasPrefix(s, "created by ") || strings.HasPrefix(s, "...additional frames elided..."):
		a.goFunc = ""
		return true
	case strings.HasSuffix(s, ")") && strings.IndexByte(s, '(') > 0 && !strings.ContainsAny(s[:1], " \t"):
		a.goFunc = s
		return true
	}
	return false
}

func (a *Assembler) goFrame(fn, loc string) {
	if i := strings.LastIndexByte(fn, '('); i > 0 {
		fn = fn[:i]
	}
	if fn == "panic" || strings.HasPrefix(fn, "runtime.") {
		return
	}
	file := loc
	if i := strings.LastIndexByte(loc, ':'); i > 0 {
		file = loc[:i]
	}
	if len(a.frames) == 0 {
		a.culprit = fn + " (" + loc + ")"
	}
	if len(a.frames) < maxFrames {
		a.frames = append(a.frames, Normalize(fn+" ("+file+")"))
	}
}

func (a *Assembler) frame(f string) {
	if len(a.frames) == 0 {
		a.culprit = f
	}
	if len(a.frames) < maxFrames {
		a.frames = append(a.frames, Normalize(f))
	}
}

func (a *Assembler) finish() (ev Event, ok bool) {
	if a.stopped || a.mode == modePage && !a.page.failed {
		a.reset()
		return Event{}, false
	}
	typ, msg, stack := "", "", ""
	switch a.mode {
	case modeGo:
		if rest, ok := strings.CutPrefix(a.head, "panic: "); ok {
			typ, msg = "panic", strings.TrimSuffix(rest, " [recovered]")
		} else if rest, ok := strings.CutPrefix(a.head, "fatal error: "); ok {
			typ, msg = "fatal error", rest
		} else {
			msg, stack = lineMessage(a.head)
		}
	case modePython:
		typ, msg = splitException(a.head)
		if typ == "" && msg == "" {
			typ = "Traceback"
		}
		for _, v := range slices.Backward(a.pyFrames) {
			if len(a.frames) == 0 {
				a.culprit = v.raw
			}
			a.frames = append(a.frames, v.norm)
		}
	case modePage:
		typ, msg, _ = headMessage(a.head)
		switch {
		case msg == "" && a.page.title == "":
			msg = "HTML page"
		case msg == "":
			msg = a.page.title
		case a.page.title != "":
			msg += ": " + a.page.title
		}
	default:
		typ, msg, stack = headMessage(a.head)
	}
	if len(a.frames) == 0 && stack != "" {
		a.stackFrames(stack)
	}
	title := typ
	switch {
	case typ == "":
		title = msg
	case msg != "":
		title = typ + ": " + msg
	}
	known := knownFate(title)
	if known == fateNone {
		a.reset()
		return Event{}, false
	}
	ev = Event{
		Fingerprint: Fingerprint(typ, msg, a.frames),
		Title:       oneLine(title, maxTitle),
		Culprit:     oneLine(a.culprit, maxTitle),
		Sample:      string(a.sample),
		Expected:    known == fateExpected,
	}
	if stack != "" && len(ev.Sample)+len(stack)+1 <= MaxSample {
		ev.Sample += "\n" + stack
	}
	a.reset()
	return ev, true
}

func headMessage(head string) (typ, msg, stack string) {
	if looksLikeException(head) {
		typ, msg = splitException(head)
		return typ, msg, ""
	}
	msg, stack = lineMessage(head)
	if t, m := splitException(msg); t != "" && looksLikeException(msg) {
		typ, msg = t, m
	}
	return typ, msg, stack
}

func (a *Assembler) reset() {
	a.mode, a.head, a.lines = modeNone, "", 0
	a.frames, a.culprit, a.goFunc, a.goroutines, a.cause = a.frames[:0], "", "", 0, false
	a.pyDone, a.pyFrames, a.stopped, a.quoted = false, a.pyFrames[:0], false, false
	a.page = page{}

	a.sample = nil
}

func (a *Assembler) stackFrames(stack string) {
	var py []pyFrame
	fn := ""
	for line := range strings.Lines(stack) {
		line = strings.TrimRight(line, "\r\n")
		switch {
		case isAtFrame(line):
			a.frame(strings.TrimPrefix(strings.TrimSpace(line), "at "))
		case strings.HasPrefix(strings.TrimSpace(line), `File "`):
			if f, ok := pythonFrame(line); ok {
				py = append(py, f)
			}
		case line != "" && line[0] == '\t' && fn != "":
			loc, _, _ := strings.Cut(strings.TrimSpace(line), " ")
			a.goFrame(fn, loc)
			fn = ""
		case line != "" && !isSpace(line[0]):
			fn = line
		}
	}
	for i := len(py) - 1; i >= 0 && len(a.frames) < maxFrames; i-- {
		if len(a.frames) == 0 {
			a.culprit = py[i].raw
		}
		a.frames = append(a.frames, py[i].norm)
	}
}

func nodeLocation(s string) bool {
	i := strings.LastIndexByte(s, ':')
	if i <= 0 || i == len(s)-1 || digits(s[i+1:]) != len(s)-i-1 || strings.ContainsAny(s[:i], " \t") {
		return false
	}
	return strings.ContainsAny(s[:i], `/\`) || strings.HasPrefix(s, "node:")
}

func isCaret(s string) bool {
	t := strings.TrimSpace(s)
	return t != "" && strings.Trim(t, "^") == ""
}

var routineMessages = [...]string{
	"the database system is starting up",
	"the database system is not yet accepting connections",
	"the database system is shutting down",
	"terminating connection due to administrator command",
}

func routine(s string) bool {
	_, rest, ok := strings.Cut(s, "FATAL:")
	if !ok {
		return false
	}
	rest = strings.TrimSpace(rest)
	for _, m := range routineMessages {
		if strings.HasPrefix(rest, m) {
			return true
		}
	}
	return false
}

func isAtFrame(s string) bool {
	if s == "" || !isSpace(s[0]) {
		return false
	}
	return strings.HasPrefix(strings.TrimLeft(s, " \t"), "at ")
}

func looksLikeException(s string) bool {
	s = strings.TrimPrefix(s, "Uncaught ")
	n := 0
	for n < len(s) && (isWord(s[n]) || s[n] == '.' || s[n] == '$') {
		n++
	}
	if n == len(s) || s[n] == ':' || s[n] == ' ' {
		name := s[:n]
		return strings.HasSuffix(name, "Error") || strings.HasSuffix(name, "Exception")
	}
	return false
}

func splitException(s string) (typ, msg string) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "Uncaught ")
	if t, m, ok := strings.Cut(s, ": "); ok && !strings.ContainsAny(t, " \t") {
		return t, strings.TrimSpace(m)
	}
	if !strings.ContainsAny(s, " \t") {
		return s, ""
	}
	return "", s
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func cutUTF8(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
