package errparse

import "strings"

// The errors Dock knows are no failure of the app. The list is short and
// built in (ADR 2026-12-25-known-noise-is-not-an-error); the lines
// themselves stay in the logs. Next to these, routineMessages leaves out
// what Postgres says as it starts and stops.
//
// Next.js runs a Server Action by an ID its build made, and a browser
// sends the ID back:
//
//   - An ID that no build can have made ("x", "0", "action") comes from a
//     bot probing the site. Next.js refuses the request: no error.
//   - An ID of another build comes from a tab that was open before a
//     deploy, or a bot. A few are expected and many at once are not: the
//     error is Expected.
const (
	nextNoAction = "Failed to find Server Action"
	nextBadID    = `The Server Reference ID did not match the expected format. Received "`

	nextOldIDLength = 40
)

type fate uint8

const (
	fateError fate = iota
	fateExpected
	fateNone
)

func knownFate(title string) fate {
	msg, ok := strings.CutPrefix(strings.TrimPrefix(title, "⨯ "), "Error: ")
	if !ok {
		return fateError
	}
	if rest, ok := strings.CutPrefix(msg, nextNoAction); ok && (strings.HasPrefix(rest, ". ") || strings.HasPrefix(rest, ` "`)) {
		return fateExpected
	}
	rest, ok := strings.CutPrefix(msg, nextBadID)
	if !ok {
		return fateError
	}
	if id, _, _ := strings.Cut(rest, `"`); len(id) == nextOldIDLength && allHex(id) {
		return fateExpected
	}
	return fateNone
}
