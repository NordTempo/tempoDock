package errparse

import (
	"slices"
	"strings"
	"testing"
)

// Lines are judged by the level they state, as the logs pane judges
// them; error words count only without one, and stderr plays no part.
func TestLineLevel(t *testing.T) {
	for _, tc := range []struct {
		line string
		want Level
	}{
		{`{"level":"error","msg":"db down"}`, LevelError},
		{`{"level":"info","ts":1730000000.1,"logger":"http.log.access","msg":"handled request","status":502}`, LevelNone},
		{`{"level":"info","msg":"retrying after error"}`, LevelNone},
		{`{"lvl": "WARN", "msg": "slow"}`, LevelWarn},
		{`{"severity":"CRITICAL","message":"x"}`, LevelError},
		{`{"level":50,"msg":"pino error"}`, LevelError},
		{`{"level":30,"msg":"pino info with error in it"}`, LevelNone},
		{`{"level":40,"msg":"pino warn"}`, LevelWarn},
		{`time=2026-11-07T12:00:00Z level=error msg="query failed"`, LevelError},
		{`level=info msg="no error here"`, LevelNone},
		{`keys=12 level=info msg="no error here"`, LevelNone},
		{"keys=12\tlevel=info\tmsg=\"no error here\"", LevelNone},
		{`loglevel=info msg="an error here"`, LevelError}, // another key: the words decide
		{"2026-11-07T12:00:00.000Z\tERROR\thttp.log.error\tdial tcp: connection refused\t{\"status\":502}", LevelError},
		{"2026-11-07T12:00:00.000Z\tINFO\thttp.log.access\thandled request with error\t{}", LevelNone},
		{`{"level":"verbose","msg":"an exception"}`, LevelError}, // unknown level: the words decide
		{`Error: connect ECONNREFUSED 127.0.0.1:5432`, LevelError},
		{`panic: runtime error: index out of range`, LevelError},
		{`TypeError: x is undefined`, LevelNone}, // a stack trace makes it one (TestAssembler)
		{`GET /api/checkout 502 31ms`, LevelNone},
		{`no errors found, 0 failures`, LevelNone},
		{`listening on :8080`, LevelNone},
		// Redis states its level: "*" notice, "#" warning (its errors too).
		{`1:M 13 Nov 2026 11:25:50.521 * <bf> { bf-error-rate : 0.01 }`, LevelNone},
		{`1:C 13 Nov 2026 11:25:50.519 # WARNING Memory overcommit must be enabled!`, LevelWarn},
		{`1:M 13 Nov 2026 11:25:50.530 # Fatal error loading the DB, check server logs. Exiting.`, LevelError},
	} {
		if got := LineLevel(tc.line); got != tc.want {
			t.Errorf("LineLevel(%q) = %d, want %d", tc.line, got, tc.want)
		}
	}
}

// events feeds lines to an assembler and returns every event, flushed
// at the end.
func events(lines ...string) []Event {
	var a Assembler
	var out []Event
	for _, l := range lines {
		if ev, ok := a.Line(l); ok {
			out = append(out, ev)
		}
	}
	if ev, ok := a.Flush(); ok {
		out = append(out, ev)
	}
	return out
}

// one feeds lines and requires exactly one event.
func one(t *testing.T, lines ...string) Event {
	t.Helper()
	evs := events(lines...)
	if len(evs) != 1 {
		t.Fatalf("events = %+v, want one", evs)
	}
	return evs[0]
}

// A Go panic and its goroutine trace are one error, named by the panic,
// whose culprit is the first frame that isn't the runtime's.
func TestGoPanic(t *testing.T) {
	trace := []string{
		"panic: runtime error: invalid memory address or nil pointer dereference",
		"[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x4a1b2c]",
		"",
		"goroutine 1 [running]:",
		"panic({0x4b8f40?, 0xc000012345?})",
		"\t/usr/local/go/src/runtime/panic.go:770 +0x132",
		"main.(*Cart).Total(0x0)",
		"\t/app/cart.go:42 +0x1d",
		"main.main()",
		"\t/app/main.go:12 +0x25",
		"exit status 2",
	}
	ev := one(t, append(trace, "listening on :8080")...)
	if ev.Title != "panic: runtime error: invalid memory address or nil pointer dereference" || ev.Culprit != "main.(*Cart).Total (/app/cart.go:42)" {
		t.Fatalf("event = %+v", ev)
	}
	if !strings.HasPrefix(ev.Sample, trace[0]) || !strings.HasSuffix(ev.Sample, "exit status 2") {
		t.Fatalf("sample = %q", ev.Sample)
	}

	// The same panic after a deploy that moved the code: same issue.
	moved := strings.NewReplacer("cart.go:42 +0x1d", "cart.go:57 +0x3a", "0xc000012345", "0xc000099999").Replace(strings.Join(trace, "\n"))
	if again := one(t, strings.Split(moved, "\n")...); again.Fingerprint != ev.Fingerprint {
		t.Fatalf("fingerprint moved: %s, then %s", ev.Fingerprint, again.Fingerprint)
	}
	// Another function panicking is another issue.
	other := strings.ReplaceAll(strings.Join(trace, "\n"), "(*Cart).Total", "(*Cart).Add")
	if o := one(t, strings.Split(other, "\n")...); o.Fingerprint == ev.Fingerprint {
		t.Fatal("a panic in another function shares the fingerprint")
	}
}

// A recovered panic logged by net/http starts as a line and goes on as
// a goroutine trace.
func TestGoRecoveredPanic(t *testing.T) {
	ev := one(t,
		"2026/11/07 12:00:00 http: panic serving 10.0.0.1:41234: boom",
		"goroutine 34 [running]:",
		"net/http.(*conn).serve.func1()",
		"\t/usr/local/go/src/net/http/server.go:1898 +0xbe",
		"main.handler({0x7f, 0xc0}, 0xc000)",
		"\t/app/main.go:20 +0x1d",
	)
	if ev.Title != "http: panic serving 10.0.0.1:41234: boom" || ev.Culprit != "net/http.(*conn).serve.func1 (/usr/local/go/src/net/http/server.go:1898)" {
		t.Fatalf("event = %+v", ev)
	}
}

// A Python traceback is one error named by its last line; the culprit is
// the innermost frame.
func TestPythonTraceback(t *testing.T) {
	ev := one(t,
		"Traceback (most recent call last):",
		`  File "/app/app.py", line 30, in handle`,
		"    total = cart_total(items)",
		`  File "/app/cart.py", line 12, in cart_total`,
		"    return int(raw)",
		"ValueError: invalid literal for int() with base 10: 'abc'",
		"INFO: next request",
	)
	if ev.Title != "ValueError: invalid literal for int() with base 10: 'abc'" || ev.Culprit != "cart_total (/app/cart.py:12)" {
		t.Fatalf("event = %+v", ev)
	}
	// Another value in the message, same issue.
	again := one(t,
		"Traceback (most recent call last):",
		`  File "/app/app.py", line 31, in handle`,
		`  File "/app/cart.py", line 14, in cart_total`,
		"ValueError: invalid literal for int() with base 10: 'xyz'",
	)
	if again.Fingerprint != ev.Fingerprint {
		t.Fatalf("fingerprints %s and %s differ", ev.Fingerprint, again.Fingerprint)
	}
}

// A chained Python exception is one error, named by the last one raised.
func TestPythonChained(t *testing.T) {
	ev := one(t,
		"Traceback (most recent call last):",
		`  File "/app/a.py", line 1, in <module>`,
		"KeyError: 'id'",
		"",
		"During handling of the above exception, another exception occurred:",
		"",
		"Traceback (most recent call last):",
		`  File "/app/b.py", line 9, in load`,
		"RuntimeError: no user",
	)
	if ev.Title != "RuntimeError: no user" || ev.Culprit != "load (/app/b.py:9)" {
		t.Fatalf("event = %+v", ev)
	}
}

// A Node.js exception's "at" frames follow its first line, which alone
// isn't an error line; the culprit is the top frame.
func TestJSStack(t *testing.T) {
	ev := one(t,
		"GET /cart 200",
		"TypeError: Cannot read properties of undefined (reading 'price')",
		"    at Cart.total (/app/src/cart.js:42:13)",
		"    at async handler (/app/src/server.js:10:5)",
		"GET /health 200",
	)
	if ev.Title != "TypeError: Cannot read properties of undefined (reading 'price')" || ev.Culprit != "Cart.total (/app/src/cart.js:42:13)" {
		t.Fatalf("event = %+v", ev)
	}
	if !strings.HasPrefix(ev.Sample, "TypeError") || strings.Contains(ev.Sample, "GET") {
		t.Fatalf("sample = %q", ev.Sample)
	}
}

// Node prints an uncaught exception under the place it was thrown, the
// source line and a caret: that header is no error of its own, even
// when the line it quotes says Error, and the exception is one.
func TestNodeUncaught(t *testing.T) {
	for name, tc := range map[string]struct {
		lines []string
		title string
	}{
		"in a module": {[]string{
			"/app/node_modules/pg/lib/client.js:132",
			"      Error.captureStackTrace(err)",
			"            ^",
			"",
			"Error: connect ECONNREFUSED 127.0.0.1:5432",
			"    at TCPConnectWrap.afterConnect [as oncomplete] (node:net:1555:16) {",
			"  errno: -111,",
			"  code: 'ECONNREFUSED'",
			"}",
			"",
			"Node.js v20.11.0",
		}, "Error: connect ECONNREFUSED 127.0.0.1:5432"},
		"at the top level": {[]string{
			"/app/index.js:3",
			`throw new Error("boom");`,
			"^",
			"",
			"Error: boom",
			"    at Object.<anonymous> (/app/index.js:3:7)",
		}, "Error: boom"},
		"an unhandled error event": {[]string{
			"node:events:497",
			"      throw er; // Unhandled 'error' event",
			"      ^",
			"",
			"Error: listen EADDRINUSE: address already in use :::3000",
			"    at Server.setupListenHandle [as _listen2] (node:net:1872:16)",
			"Emitted 'error' event on Server instance at:",
			"    at emitErrorNT (node:net:1899:8) {",
			"  code: 'EADDRINUSE'",
			"}",
		}, "Error: listen EADDRINUSE: address already in use :::3000"},
	} {
		ev := one(t, tc.lines...)
		if ev.Title != tc.title {
			t.Errorf("%s: event = %+v", name, ev)
		}
	}
	// Without the caret it is an error line after a path, as written.
	if ev := one(t, "src/app.ts:12", "error: config missing", "listening on :8080"); ev.Sample != "error: config missing" {
		t.Errorf("an error line after a path: %+v", ev)
	}
}

// A Java logger's error line, the exception it logged and its frames are
// one error named by the exception; causes don't change the culprit.
func TestJavaStack(t *testing.T) {
	ev := one(t,
		"2026-11-07 12:00:00.123 ERROR 1 --- [main] c.e.App : Request failed",
		"java.lang.IllegalStateException: cart 4411 is closed",
		"\tat com.example.Cart.add(Cart.java:42)",
		"\tat com.example.Api.post(Api.java:17)",
		"Caused by: java.io.IOException: gone",
		"\tat com.example.Db.read(Db.java:5)",
		"\t... 12 more",
	)
	if ev.Title != "java.lang.IllegalStateException: cart 4411 is closed" || ev.Culprit != "com.example.Cart.add(Cart.java:42)" {
		t.Fatalf("event = %+v", ev)
	}
}

// Structured error lines are named by their message, and a stack they
// carry gives the culprit.
func TestStructuredLines(t *testing.T) {
	ev := one(t, `{"level":50,"time":1730980800000,"msg":"checkout failed","err":{"type":"Error","message":"card declined","stack":"Error: card declined\n    at charge (/app/pay.js:8:11)"}}`)
	if ev.Title != "checkout failed: Error: card declined" || ev.Culprit != "charge (/app/pay.js:8:11)" {
		t.Fatalf("pino event = %+v", ev)
	}
	ev = one(t, `time=2026-11-07T12:00:00Z level=error msg="query failed" err="dial tcp 10.0.0.5:5432: i/o timeout"`)
	if ev.Title != "query failed: dial tcp 10.0.0.5:5432: i/o timeout" {
		t.Fatalf("logfmt event = %+v", ev)
	}
	ev = one(t, "2026-11-07T12:00:00.000Z\tERROR\tapi/handler.go:31\tupstream refused\t{\"request_id\":\"8f14e45f\"}")
	if ev.Title != "upstream refused" {
		t.Fatalf("console event = %+v", ev)
	}
	ev = one(t, "2026-11-07 12:00:01 ERROR [worker] job 991 failed")
	if ev.Title != "[worker] job 991 failed" {
		t.Fatalf("plain event = %+v", ev)
	}
}

// Info lines, Caddy's access log included, are never errors, and a plain
// line costs nothing to remember.
func TestNotErrors(t *testing.T) {
	if evs := events(
		`{"level":"info","ts":1730980800.5,"logger":"http.log.access.log0","msg":"handled request","request":{"method":"GET","uri":"/"},"status":200}`,
		`{"level":"info","ts":1730980801.5,"logger":"http.log.access.log0","msg":"handled request","status":503}`,
		"listening on :8080",
		"    at the end of the day", // indented "at" without an exception before it
	); len(evs) != 0 {
		t.Fatalf("events = %+v", evs)
	}
	// Postgres as Dock starts, stops or restarts it.
	if evs := events(
		"2026-11-16 12:00:00.123 UTC [30] FATAL:  the database system is starting up",
		"2026-11-16 12:00:00.123 UTC [31] FATAL:  the database system is not yet accepting connections",
		"2026-11-16 12:00:00.123 UTC [32] FATAL:  the database system is shutting down",
		"2026-11-16 12:00:00.123 UTC [33] FATAL:  terminating connection due to administrator command",
	); len(evs) != 0 {
		t.Fatalf("Postgres's routine lines: %+v", evs)
	}
	if ev := one(t, `2026-11-16 12:00:00.123 UTC [34] FATAL:  password authentication failed for user "app"`); !strings.Contains(ev.Title, "password authentication failed") {
		t.Fatalf("a real FATAL: %+v", ev)
	}
}

// What bots send Next.js is no error, a Server Action of another build is
// an expected one, and an app's errors in like words stay errors.
func TestNextServerActions(t *testing.T) {
	const badID = "Error: The Server Reference ID did not match the expected format. Received "
	logged := func(first string) []string {
		return []string{
			first,
			"Read more: https://nextjs.org/docs/messages/failed-to-find-server-action",
			"    at Object.get (.next/server/chunks/ssr/[root-of-the-server]__1a2b3c._.js:11:2753)",
			"    at async m (.next/server/chunks/ssr/node_modules_next_dist_4d5e._.js:1:11832)",
		}
	}
	for _, first := range []string{badID + `"x".`, badID + `"0".`, badID + `"action".`, badID + `"b147f0fc".`, badID + `"".`, "⨯ " + badID + `"\"><script>".`} {
		if evs := events(logged(first)...); len(evs) != 0 {
			t.Errorf("%s: events = %+v, want none", first, evs)
		}
	}
	for _, first := range []string{
		"Error: Failed to find Server Action. This request might be from an older or newer deployment.",
		`Error: Failed to find Server Action "00a1b2c3d4e5f60718293a4b5c6d7e8f9001122334". This request might be from an older or newer deployment.`,
		badID + `"0123456789abcdef0123456789abcdef01234567".`,
	} {
		if ev := one(t, logged(first)...); !ev.Expected {
			t.Errorf("%s: not expected: %+v", first, ev)
		}
	}
	for _, line := range []string{
		"Error: The Server Reference ID is missing from the manifest",
		"Error: Failed to find Server Actions manifest at /app/.next/server",
		`Error: The order ID did not match the expected format. Received "x".`,
		"⨯ Error: An error occurred in the Server Components render.",
	} {
		if ev := one(t, line); ev.Expected {
			t.Errorf("%s: expected, want an error like any other", line)
		}
	}
	// The error after a bot's request is its own.
	if ev := one(t, append(logged(badID+`"x".`), "Error: connect ECONNREFUSED 10.0.0.5:5432")...); ev.Title != "Error: connect ECONNREFUSED 10.0.0.5:5432" {
		t.Errorf("after a bot: %+v", ev)
	}
}

var cloudflarePage = []string{
	`translate failed 525 <!DOCTYPE html>`,
	`<!--[if lt IE 7]> <html class="no-js ie6 oldie" lang="en-US"> <![endif]-->`,
	`<!--[if gt IE 8]><!--> <html class="no-js" lang="en-US"> <!--<![endif]-->`,
	`<head>`,
	`<title>example.com | 525: SSL handshake failed</title>`,
	`</head>`,
	`<body>`,
	`<div id="cf-error-details" class="p-0">`,
	`    <span class="cf-icon-error w-12 h-12"></span>`,
	`    <span class="text-red-error">Error</span>`,
	``,
	`Cloudflare is unable to connect to the origin.`,
	`<p>See <a href="https://developers.cloudflare.com/cloudflare-5xx-errors/error-525/">Error 525</a></p>`,
	`<div class="cf-error-footer cf-wrapper"></div>`,
	`</body>`,
	`</html>`,
}

// An HTML page in the log is one error, named by what was logged before
// it and its title, and ends where the page or the next error says.
func TestHTMLPage(t *testing.T) {
	ev := one(t, append(slices.Clone(cloudflarePage), "GET /health 200")...)
	if ev.Title != "translate failed 525: example.com | 525: SSL handshake failed" {
		t.Fatalf("event = %+v", ev)
	}
	if !strings.HasPrefix(ev.Sample, cloudflarePage[0]) || !strings.HasSuffix(ev.Sample, "</html>") {
		t.Fatalf("sample = %q", ev.Sample)
	}
	if again := one(t, cloudflarePage...); again.Fingerprint != ev.Fingerprint {
		t.Fatal("the same page, another issue")
	}
	if ev := one(t, slices.Concat([]string{"2026-11-07 12:00:01 ERROR upstream answered: <html>"}, cloudflarePage[3:])...); ev.Title != "upstream answered: example.com | 525: SSL handshake failed" {
		t.Fatalf("a page after an error line: %+v", ev)
	}

	// An error right after the page, or after one cut short, is its own.
	for name, page := range map[string][]string{"whole": cloudflarePage, "cut short": cloudflarePage[:12]} {
		for _, next := range [][]string{
			{"TypeError: x is not a function", "    at total (/app/cart.js:4:2)"},
			{`{"level":50,"msg":"checkout failed"}`},
			{pyTraceback, `  File "/app/cart.py", line 12, in total`, "ValueError: no price"},
		} {
			evs := events(slices.Concat(page, next)...)
			if len(evs) != 2 || strings.Contains(evs[0].Sample, next[0]) {
				t.Errorf("%s page, then %q: %d events %+v", name, next[0], len(evs), evs)
			}
		}
	}

	// A page that speaks of no error, and one on a line of JSON, are read
	// as before.
	if evs := events("rendered <html>", "<title>Welcome</title>", "<p>Hello</p>", "</html>"); len(evs) != 0 {
		t.Fatalf("a page without an error: %+v", evs)
	}
	if ev := one(t, `{"level":50,"msg":"upstream sent <!DOCTYPE html>"}`, "listening on :8080"); ev.Sample != `{"level":50,"msg":"upstream sent <!DOCTYPE html>"}` {
		t.Fatalf("JSON: %+v", ev)
	}
}

// An exception that quotes HTML is that exception, with its stack; one
// whose message is a page is one error, named by both.
func TestExceptionWithHTML(t *testing.T) {
	at := []string{"    at load (/app/api.js:10:3)", "    at main (/app/index.js:2:1)"}
	for head, title := range map[string]string{
		`SyntaxError: Unexpected token '<', "<html lang"... is not valid JSON`: `SyntaxError: Unexpected token '<', "<html lang"... is not valid JSON`,
		"HttpException: upstream sent <html><body>502":                         "HttpException: upstream sent <html><body>502",
		"Error: got <html><body>502":                                           "Error: got <html><body>502",
		"⨯ Error: got <html><body>502":                                         "⨯ Error: got <html><body>502",
	} {
		ev := one(t, append([]string{head}, append(at, "GET / 200", "GET /b 200")...)...)
		if ev.Title != title || ev.Culprit != "load (/app/api.js:10:3)" || strings.Contains(ev.Sample, "GET") {
			t.Errorf("%s: %+v", head, ev)
		}
	}
	ev := one(t, "panic: unexpected answer: <html>", "", "goroutine 1 [running]:", "main.load(0x1)", "\t/app/main.go:10 +0x1d")
	if ev.Title != "panic: unexpected answer: <html>" || ev.Culprit != "main.load (/app/main.go:10)" {
		t.Errorf("a panic: %+v", ev)
	}
	for _, head := range []string{"Error: got <!DOCTYPE html>", "HttpException: got <!DOCTYPE html>"} {
		typ, _, _ := strings.Cut(head, ":")
		if ev := one(t, append([]string{head}, cloudflarePage[3:]...)...); ev.Title != typ+": got: example.com | 525: SSL handshake failed" {
			t.Errorf("%s: %+v", head, ev)
		}
	}
	for _, head := range []string{" ⨯ Error: connect ECONNREFUSED 10.0.0.5:5432", "  Error: database unavailable"} {
		evs := events("proxy got <html>", "<title>Welcome</title>", head, "    at connect (/app/db.js:3:1)")
		if len(evs) != 1 || evs[0].Culprit != "connect (/app/db.js:3:1)" || strings.Contains(evs[0].Sample, "Welcome") {
			t.Errorf("%q after a page cut short: %+v", head, evs)
		}
	}
	var a Assembler
	for x, line := range []string{"rendered <html>", "<p>Hello</p>", "</html>", "ERROR a", "ERROR b"} {
		a.Line(line)
		if want := max(1, x-1); a.Started() != want {
			t.Errorf("after %q: %d events begun, want %d", line, a.Started(), want)
		}
	}
	if evs := events("upstream sent <!DOCTYPE HTML>", "<title>500 Internal Server Error</title>", "<p>More information may be available", "in the server error log.</p>", "</body></html>"); len(evs) != 1 {
		t.Errorf("Apache's page: %+v", evs)
	}
	for known, n := range map[string]int{`Error: The Server Reference ID did not match the expected format. Received "x"`: 1, `Error: Failed to find Server Action "x". This request might be from an older or newer deployment.`: 2} {
		if evs := events("Error: connect ECONNREFUSED 10.0.0.5:5432", known); len(evs) != n || !strings.Contains(evs[0].Title, "ECONNREFUSED") || evs[0].Expected {
			t.Errorf("a real error before %s: %+v", known, evs)
		}
	}
}

// The column or table a database misses names the error: another one
// missing is another issue, the same one asked for elsewhere is not.
func TestFingerprintKeepsMissingNames(t *testing.T) {
	fp := func(line string) string { return one(t, line).Fingerprint }
	for _, tc := range []struct{ line, same, other string }{
		{
			`2026-12-25 12:37:25.048 UTC [999] ERROR:  column "createdAt" does not exist at character 21`,
			`2026-12-26 08:00:01.001 UTC [1204] ERROR:  column "createdAt" does not exist at character 48`,
			`2026-12-25 12:37:25.048 UTC [999] ERROR:  column "email" does not exist at character 21`,
		},
		{`ERROR: column "address1" does not exist`, `ERROR: column "address1" does not exist`, `ERROR: column "address2" does not exist`},
		{`ERROR: relation "orders" does not exist`, `ERROR: relation "orders" does not exist`, `ERROR: relation "carts" does not exist`},
		{`Error: Table 'shop.orders' doesn't exist`, `Error: Table 'shop.orders' doesn't exist`, `Error: Table 'shop.carts' doesn't exist`},
		{"Error: Unknown column 'price' in 'field list'", "Error: Unknown column 'price' in 'where clause'", "Error: Unknown column 'total' in 'field list'"},
	} {
		if fp(tc.line) != fp(tc.same) {
			t.Errorf("%s: another issue than %s", tc.same, tc.line)
		}
		if fp(tc.line) == fp(tc.other) {
			t.Errorf("%s: the same issue as %s", tc.other, tc.line)
		}
	}
	// A value the database quotes still doesn't split one.
	if fp(`ERROR: invalid input syntax for type integer: "abc"`) != fp(`ERROR: invalid input syntax for type integer: "xyz"`) {
		t.Error("a quoted value split an issue")
	}
	if fp(`ERROR: null value in column "a" violates not-null constraint`) != fp(`ERROR: null value in column "b" violates not-null constraint`) {
		t.Error("another error about columns changed its issue")
	}
}

// Numbers, IDs, quoted values and addresses don't split an issue.
func TestFingerprintIgnoresValues(t *testing.T) {
	a := one(t, `{"level":"error","msg":"user 41 order 550e8400-e29b-41d4-a716-446655440000 failed from 10.1.2.3:5555 with \"card\" id 0x7f3a9c trace 9f86d081884c7d65"}`)
	b := one(t, `{"level":"error","msg":"user 7 order 123e4567-e89b-12d3-a456-426614174000 failed from 192.168.0.9:80 with \"bank\" id 0xdeadbeef trace 2c26b46b68ffc68f"}`)
	c := one(t, `{"level":"error","msg":"user 7 order 123e4567-e89b-12d3-a456-426614174000 refused from 192.168.0.9:80"}`)
	if a.Fingerprint != b.Fingerprint {
		t.Fatalf("same error, fingerprints %s and %s", a.Fingerprint, b.Fingerprint)
	}
	if a.Fingerprint == c.Fingerprint {
		t.Fatal("another message shares the fingerprint")
	}
	if got := Normalize(`user 41 said 'hi' at 10.0.0.1:80, can't wait`); got != "user 0 said <str> at 0.0.0.0:0, can't wait" {
		t.Fatalf("Normalize = %q", got)
	}
}

// A trace longer than the caps is still one error, its sample cut.
func TestEventCaps(t *testing.T) {
	lines := []string{"Error: deep"}
	for range 500 {
		lines = append(lines, "    at recurse (/app/r.js:1:1) "+strings.Repeat("x", 100))
	}
	ev := one(t, lines...)
	if n := strings.Count(ev.Sample, "\n") + 1; n > MaxLines || len(ev.Sample) > MaxSample {
		t.Fatalf("sample has %d lines, %d bytes", n, len(ev.Sample))
	}
}

// npm's block is one error, named by the line that says what failed; a
// script stopped with SIGTERM (a stop or redeploy) is none.
func TestNpm(t *testing.T) {
	stopped := []string{
		"npm error path /app",
		"npm error command failed",
		"npm error signal SIGTERM",
		"npm error command sh -c node --require ./tracing.js server.js",
		"npm error A complete log of this run can be found in: /root/.npm/_logs/2026-11-13T06_58_19_792Z-debug-0.log",
	}
	if evs := events(append(stopped, "listening on :8080")...); len(evs) != 0 {
		t.Fatalf("a stopped script: %+v", evs)
	}
	// Exiting 1 is the app's failure, one issue whatever the log's name.
	failed := strings.Join(stopped, "\n")
	ev := one(t, strings.Split(strings.Replace(failed, "signal SIGTERM", "code 1", 1), "\n")...)
	if ev.Title != "npm error code 1" || !strings.HasSuffix(ev.Sample, "debug-0.log") {
		t.Fatalf("a failed script: %+v", ev)
	}
	again := strings.ReplaceAll(failed, "2026-11-13T06_58_19_792Z", "2026-11-14T08_01_02_003Z")
	if o := one(t, strings.Split(strings.Replace(again, "signal SIGTERM", "code 1", 1), "\n")...); o.Fingerprint != ev.Fingerprint {
		t.Fatal("the same failure, another issue")
	}
	// npm's own errors stay, in npm 10's words or older npm's.
	for _, lines := range [][]string{
		{"npm error Missing script: \"start\"", "npm error", "npm error To see a list of scripts, run:", "npm error   npm run"},
		{"npm ERR! code ENOENT", "npm ERR! syscall open", "npm ERR! path /app/package.json", "npm ERR! errno -2"},
	} {
		if ev := one(t, lines...); ev.Title != lines[0] {
			t.Errorf("npm's error: %+v", ev)
		}
	}
}

// TestHTMLPageIndented: a page after an exception's message is one error
// named by the page's title, however its first tag is indented.
func TestHTMLPageIndented(t *testing.T) {
	for _, head := range []string{"Error: got <!DOCTYPE html>", "HttpException: got <!DOCTYPE html>"} {
		for _, indent := range []string{"", "  ", "\t", " \t "} {
			if ev := one(t, head, indent+"<title>502 error</title>", "</html>"); ev.Title != head[:len(head)-len(" <!DOCTYPE html>")]+": 502 error" {
				t.Errorf("%q, indented %q: title %q", head, indent, ev.Title)
			}
		}
	}
}
