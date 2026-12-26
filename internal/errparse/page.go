package errparse

import "strings"

const maxPageLines = 1000

// page is an HTML page an app wrote to its log, like the error page of a
// site it called. However many of its lines say "error", it is one error,
// named by the text before the page and the page's title.
type page struct {
	title  string
	failed bool
	closed bool
}

func pageStart(s string) int {
	if strings.IndexByte(s, '<') < 0 || strings.HasPrefix(strings.TrimLeft(s, " \t"), "{") ||
		!strings.Contains(s, "<!") && !strings.Contains(s, "<h") && !strings.Contains(s, "<H") {
		return -1
	}
	low := strings.ToLower(s)
	if len(low) != len(s) || strings.Contains(low, "</html") {
		return -1
	}
	if i := strings.Index(low, "<!doctype html"); i >= 0 {
		return i
	}
	if i := strings.Index(low, "<html"); i >= 0 && (i+5 == len(low) || low[i+5] == '>' || isSpace(low[i+5])) {
		return i
	}
	return -1
}

func (p *page) line(s string) {
	p.failed = p.failed || LineLevel(s) == LevelError
	if strings.IndexByte(s, '<') < 0 {
		return
	}
	low := strings.ToLower(s)
	p.closed = strings.Contains(low, "</html")
	if i := strings.Index(low, "<title"); p.title == "" && i >= 0 && len(low) == len(s) {
		_, rest, _ := strings.Cut(s[i:], ">")
		rest, _, _ = strings.Cut(rest, "<")
		p.title = strings.TrimSpace(rest)
	}
}

func (p *page) continues(s string, lines int) bool {
	switch {
	case p.closed || lines >= maxPageLines || namesException(s):
		return false
	case s == "" || s[0] == '<' || isSpace(s[0]):
		return true
	case s[0] != '{' && strings.Contains(s, "</") && strings.HasSuffix(s, ">") && !looksLikeException(s):
		return true
	}
	return !startsError(s)
}

func namesException(s string) bool {
	s = strings.TrimLeft(s, " \t")
	if strings.HasPrefix(s, "⨯ ") {
		return true
	}
	if !looksLikeException(s) {
		return false
	}
	typ, _ := splitException(s)
	return typ != ""
}

func isTag(s string) bool {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i < len(s) && s[i] == '<'
}

func startsError(s string) bool {
	return strings.HasPrefix(s, pyTraceback) || isNpm(s) || looksLikeException(s) || LineLevel(s) == LevelError
}
