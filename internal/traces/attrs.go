package traces

import (
	"encoding/json/jsontext"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/errparse"
)

const (
	maxName      = 256
	maxAttrs     = 64
	maxValue     = 1 << 10
	maxLongValue = 2 << 10
	maxStack     = 8 << 10
	maxAttrsJSON = 4 << 10
	maxEvents    = 16
	maxEventJSON = 12 << 10
	maxList      = 32
)

const mask = "*****"

var longValues = map[string]bool{
	"url.full": true, "http.url": true, "url.original": true, "db.query.text": true, "db.statement": true,
}

var urlValues = map[string]bool{
	"url.full": true, "http.url": true, "url.original": true, "url.path": true, "url.query": true, "http.target": true,
}

var queryParts = map[string]bool{"url.query": true, "url.fragment": true}

var errorTexts = map[string]bool{
	"exception.message": true, "exception.stacktrace": true, "otel.status_description": true,
	"error.message": true, "error.cause_chain": true, "http.error_message": true,
}

var sensitiveWords = map[string]bool{
	"password": true, "passwd": true, "pwd": true, "secret": true, "token": true, "authorization": true,
	"cookie": true, "credential": true, "credentials": true, "apikey": true, "signature": true, "sig": true,
}

var sensitivePairs = map[[2]string]bool{
	{"api", "key"}: true, {"private", "key"}: true, {"access", "key"}: true, {"secret", "key"}: true, {"set", "cookie"}: true,
}

var headerAllow = map[string]bool{
	"content-type": true, "content-length": true, "content-encoding": true, "user-agent": true, "accept": true,
	"accept-encoding": true, "accept-language": true, "host": true, "x-request-id": true, "cache-control": true,
}

func sensitive(k string) bool {
	lower := strings.ToLower(k)
	for _, prefix := range []string{"http.request.header.", "http.response.header."} {
		if h, ok := strings.CutPrefix(lower, prefix); ok {
			return !headerAllow[strings.ReplaceAll(h, "_", "-")]
		}
	}
	words := nameWords(k)
	for i, w := range words {
		if sensitiveWords[w] || i > 0 && sensitivePairs[[2]string{words[i-1], w}] {
			return true
		}
	}
	return false
}

func nameWords(k string) []string {
	var words []string
	start := 0
	flush := func(end int) {
		if end > start {
			words = append(words, strings.ToLower(k[start:end]))
		}
		start = end
	}
	for i := range len(k) {
		c := k[i]
		switch {
		case c == '.' || c == '_' || c == '-' || c == ' ':
			flush(i)
			start = i + 1
		case isUpper(c) && i > start && (!isUpper(k[i-1]) || i+1 < len(k) && isLower(k[i+1])):
			flush(i)
		}
	}
	flush(len(k))
	return words
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }
func isLower(c byte) bool { return c >= 'a' && c <= 'z' }

var paramWords = map[string]bool{"key": true, "code": true}

func maskQuery(s string) string {
	out := s
	if i := strings.Index(out, "://"); i >= 0 {
		rest := out[i+3:]
		end := strings.IndexAny(rest, "/?#")
		if end < 0 {
			end = len(rest)
		}
		if at := strings.LastIndex(rest[:end], "@"); at >= 0 {
			if user, _, ok := strings.Cut(rest[:at], ":"); ok {
				out = out[:i+3] + user + ":" + mask + rest[at:]
			}
		}
	}
	rest, frag, hasFrag := strings.Cut(out, "#")
	base, q, hasQ := strings.Cut(rest, "?")
	switch {
	case hasQ:
		out = base + "?" + maskParams(q)
	case strings.Contains(rest, "=") && !strings.Contains(rest, "/"):
		out = maskParams(rest)
	default:
		out = rest
	}
	if hasFrag {
		if strings.Contains(frag, "=") {
			frag = maskParams(frag)
		}
		out += "#" + frag
	}
	return out
}

// bareURL is a URL or path without its user info, query and fragment:
// all that is kept of where an outgoing request went.
func bareURL(s string) string {
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	scheme, rest, ok := strings.Cut(s, "//")
	if !ok || scheme != "" && !strings.HasSuffix(scheme, ":") {
		return s
	}
	host, path := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		host, path = rest[:i], rest[i:]
	}
	if at := strings.LastIndexByte(host, '@'); at >= 0 {
		return scheme + "//" + host[at+1:] + path
	}
	return s
}

// bareText is text without the query strings, fragments and user info of
// the URLs in it, and without the query strings of paths: HTTP clients
// write what they asked for into names and errors ("Max retries exceeded
// with url: /v1/search?q=shoes"). A source file's URL, as a stack's
// file:///app/main.js?v=1:10:5, stays whole.
func bareText(s string) string {
	if !strings.Contains(s, "?") && !strings.Contains(s, urlStart) && !strings.Contains(s, urlStartEscaped) {
		return s
	}
	var b strings.Builder
	for s != "" {
		end := strings.IndexAny(s, " \t\r\n\"`<>")
		if end < 0 {
			end = len(s)
		}
		bareWord(&b, s[:end])
		if end < len(s) {
			b.WriteByte(s[end])
			end++
		}
		s = s[end:]
	}
	return b.String()
}

const (
	urlStart = "//"
	// urlStartEscaped is urlStart in JSON that escapes slashes.
	urlStartEscaped = `\/\/`
)

func bareWord(b *strings.Builder, w string) {
	url := indexURL(w)
	if url > 0 && strings.HasPrefix(w[url:], "///") && w[url-1] == ':' && !strings.HasSuffix(w[:url], "http:") && !strings.HasSuffix(w[:url], "https:") {
		b.WriteString(w)
		return
	}
	end := len(w)
	if i := strings.IndexByte(w, '?'); i >= 0 && (strings.Contains(w[:i], "/") || strings.Contains(w[i:], "=")) {
		end = i
	}
	if url >= 0 && url < end {
		if i := strings.IndexByte(w[url:end], '#'); i >= 0 {
			end = url + i
		}
	}
	query := w[end:]
	w = w[:end]
	for {
		i := strings.IndexByte(w, '/')
		if i < 0 {
			break
		}
		n := i + 1
		switch {
		case strings.HasPrefix(w[i:], urlStart):
			n = i + len(w[i:]) - len(strings.TrimLeft(w[i:], "/"))
		case i > 0 && strings.HasPrefix(w[i-1:], urlStartEscaped):
			n = i - 1 + len(urlStartEscaped)
		default:
			b.WriteString(w[:n])
			w = w[n:]
			continue
		}
		b.WriteString(w[:n])
		w = w[n:]
		host := w
		if end := strings.IndexAny(w, `/\`); end >= 0 {
			host = w[:end]
		}
		w = w[strings.LastIndexByte(host, '@')+1:]
	}
	b.WriteString(w)
	b.WriteString(query[len(strings.TrimRight(query, "'),.;:]}")):])
}

func indexURL(s string) int {
	i, j := strings.Index(s, urlStart), strings.Index(s, urlStartEscaped)
	if i < 0 || j >= 0 && j < i {
		return j
	}
	return i
}

// bareRequest cuts every URL of an outgoing HTTP request, wherever its
// client put it, to its scheme, host and path. Other client spans, a
// database's, stay as they are.
func bareRequest(sp *rawSpan) {
	if !slices.ContainsFunc(sp.attrs, func(a attr) bool {
		return a.key == "http.request.method" || a.key == "http.method" || urlValues[a.key]
	}) {
		return
	}
	sp.name = bareText(sp.name)
	sp.statusMessage = bareText(sp.statusMessage)
	sp.attrs = bareAttrs(sp.attrs)
	for i := range sp.events {
		sp.events[i].name = bareText(sp.events[i].name)
		sp.events[i].attrs = bareAttrs(sp.events[i].attrs)
	}
}

func bareAttrs(attrs []attr) []attr {
	attrs = slices.DeleteFunc(attrs, func(a attr) bool { return queryParts[a.key] })
	for i := range attrs {
		a := &attrs[i]
		if a.val.kind == valueString && urlValues[a.key] {
			a.val.s = bareURL(a.val.s)
			continue
		}
		bareValue(&a.val)
	}
	return attrs
}

func bareValue(v *value) {
	if v.kind == valueString {
		v.s = bareText(v.s)
	}
	for i := range v.list {
		bareValue(&v.list[i])
	}
	for i := range v.kv {
		bareValue(&v.kv[i].val)
	}
}

func maskParams(q string) string {
	params := strings.Split(q, "&")
	changed := false
	for i, p := range params {
		k, _, ok := strings.Cut(p, "=")
		if !ok {
			continue
		}
		name := k
		if d, err := url.QueryUnescape(k); err == nil {
			name = d
		}
		if sensitive(name) || paramWords[strings.ToLower(name)] {
			params[i], changed = k+"="+mask, true
		}
	}
	if !changed {
		return q
	}
	return strings.Join(params, "&")
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func convert(sp *rawSpan, c Claims) (analytics.Span, bool) {
	if sp.traceID == ([16]byte{}) || sp.spanID == 0 || sp.start == 0 {
		return analytics.Span{}, false
	}
	fingerprint := exceptionFingerprint(sp)
	if sp.kind == int(analytics.SpanClient) {
		bareRequest(sp)
	}
	out := analytics.Span{
		Org: c.Org, Project: c.Project, Env: c.Env, Service: c.Service, Release: c.Release,
		Trace: analytics.TraceID(sp.traceID), ID: analytics.SpanID(sp.spanID), Parent: analytics.SpanID(sp.parentID),
		Start: int64(sp.start / 1000), Name: cut(sp.name, maxName),
		Kind:   analytics.SpanKind(min(max(sp.kind, 0), int(analytics.SpanConsumer))),
		Status: analytics.SpanStatus(min(max(sp.statusCode, 0), int(analytics.StatusError))),
	}
	if sp.end > sp.start {
		out.Duration = int64((sp.end - sp.start) / 1000)
	}
	out.Entry = out.Kind == analytics.SpanServer || out.Kind == analytics.SpanConsumer || sp.parentID == 0
	for _, a := range sp.attrs {
		switch a.key {
		case "http.request.method", "http.method":
			if a.val.kind == valueString {
				out.Method = cut(a.val.s, 16)
			}
		case "http.route":
			if a.val.kind == valueString {
				out.Route = cut(a.val.s, maxName)
			}
		case "http.response.status_code", "http.status_code":
			if a.val.kind == valueInt && a.val.i > 0 && a.val.i < 1000 {
				out.HTTPStatus = int(a.val.i)
			}
		}
	}
	if sp.statusMessage != "" {
		sp.attrs = append(sp.attrs, attr{key: "otel.status_description", val: value{kind: valueString, s: sp.statusMessage}})
	}
	out.Attrs = appendAttrs(nil, sp.attrs, maxAttrs, maxAttrsJSON)
	out.Events = appendEvents(nil, sp)
	out.ErrorFP = fingerprint
	return out, true
}

// exceptionFingerprint is the Errors fingerprint of a span's first
// exception, "" without one: its stack trace read as a log would be
// (errparse), so an exception the app also logs has the same fingerprint
// as the issue its log line opened, and the issue finds its traces
// (ADR 0075). A span's exception never opens an issue of its own.
func exceptionFingerprint(sp *rawSpan) string {
	for _, e := range sp.events {
		if e.name != "exception" {
			continue
		}
		var typ, msg, stack string
		for _, a := range e.attrs {
			if a.val.kind != valueString {
				continue
			}
			switch a.key {
			case "exception.type":
				typ = a.val.s
			case "exception.message":
				msg = a.val.s
			case "exception.stacktrace":
				stack = cut(a.val.s, maxStack)
			}
		}
		if typ == "" && msg == "" && stack == "" {
			return ""
		}
		var as errparse.Assembler
		var ev errparse.Event
		ok := false
		for line := range strings.Lines(stack) {
			if e, done := as.Line(strings.TrimRight(line, "\r\n")); done && !ok {
				ev, ok = e, true
			}
		}
		if e, done := as.Flush(); done && !ok {
			ev, ok = e, true
		}
		if ok {
			return ev.Fingerprint
		}
		return errparse.Fingerprint(typ, msg, nil)
	}
	return ""
}

func appendAttrs(b []byte, attrs []attr, n, budget int) jsontext.Value {
	if len(attrs) == 0 {
		return nil
	}
	start := len(b)
	b = append(b, '{')
	kept := 0
	for _, a := range attrs {
		if kept == n || len(b)-start >= budget || a.key == "" {
			continue
		}
		mark := len(b)
		if kept > 0 {
			b = append(b, ',')
		}
		b, _ = jsontext.AppendQuote(b, cut(a.key, maxName))
		b = append(b, ':')
		b = appendAttrValue(b, a)
		if len(b)-start > budget {
			b = b[:mark]
			continue
		}
		kept++
	}
	b = append(b, '}')
	if kept == 0 {
		return nil
	}
	return b
}

func appendAttrValue(b []byte, a attr) []byte {
	if sensitive(a.key) {
		b, _ = jsontext.AppendQuote(b, mask)
		return b
	}
	limit := maxValue
	switch {
	case a.key == "exception.stacktrace":
		limit = maxStack
	case longValues[a.key]:
		limit = maxLongValue
	}
	v := a.val
	if v.kind == valueString && urlValues[a.key] {
		v.s = maskQuery(v.s)
	}
	if v.kind == valueString && errorTexts[a.key] {
		v.s = bareText(v.s)
	}
	return appendValue(b, v, limit, 0)
}

func appendValue(b []byte, v value, limit, depth int) []byte {
	switch v.kind {
	case valueString:
		b, _ = jsontext.AppendQuote(b, cut(v.s, limit))
	case valueBool:
		b = strconv.AppendBool(b, v.b)
	case valueInt:
		b = strconv.AppendInt(b, v.i, 10)
	case valueDouble:
		if math.IsNaN(v.f) || math.IsInf(v.f, 0) {
			return append(b, "null"...)
		}
		b = strconv.AppendFloat(b, v.f, 'g', -1, 64)
	case valueBytes:
		b, _ = jsontext.AppendQuote(b, "("+strconv.Itoa(len(v.s))+" bytes)")
	case valueList:
		b = append(b, '[')
		for i, x := range v.list {
			if i == maxList || depth >= maxDepth {
				break
			}
			if i > 0 {
				b = append(b, ',')
			}
			b = appendValue(b, x, limit, depth+1)
		}
		b = append(b, ']')
	case valueMap:
		b = append(b, '{')
		for i, a := range v.kv {
			if i == maxList || depth >= maxDepth {
				break
			}
			if i > 0 {
				b = append(b, ',')
			}
			b, _ = jsontext.AppendQuote(b, cut(a.key, maxName))
			b = append(b, ':')
			if sensitive(a.key) {
				b, _ = jsontext.AppendQuote(b, mask)
			} else {
				b = appendValue(b, a.val, limit, depth+1)
			}
		}
		b = append(b, '}')
	default:
		b = append(b, "null"...)
	}
	return b
}

func appendEvents(b []byte, sp *rawSpan) jsontext.Value {
	if len(sp.events) == 0 {
		return nil
	}
	start := len(b)
	b = append(b, '[')
	kept := 0
	for _, exceptions := range []bool{true, false} {
		for _, e := range sp.events {
			if (e.name == "exception") != exceptions || kept == maxEvents || len(b)-start >= maxEventJSON {
				continue
			}
			mark := len(b)
			if kept > 0 {
				b = append(b, ',')
			}
			b = append(b, `{"name":`...)
			b, _ = jsontext.AppendQuote(b, cut(e.name, maxName))
			if e.time > sp.start {
				b = append(b, `,"at":`...)
				b = strconv.AppendUint(b, (e.time-sp.start)/1000, 10)
			}
			if attrs := appendAttrs(nil, e.attrs, maxAttrs, maxEventJSON-(len(b)-start)-2); attrs != nil {
				b = append(b, `,"attrs":`...)
				b = append(b, attrs...)
			}
			b = append(b, '}')
			if len(b)-start > maxEventJSON {
				b = b[:mark]
				continue
			}
			kept++
		}
	}
	b = append(b, ']')
	if kept == 0 {
		return nil
	}
	return b
}
