package analytics

import (
	"strconv"
	"strings"
)

// A source names where a batch of events came from, for the store's
// cursors: "server:<id>" for a server's events spool. Other spools
// prefix it with their name ("replay:server:<id>").
const serverSourcePrefix = "server:"

// ServerSource is the source of a server's events spool.
func ServerSource(server int64) string {
	return serverSourcePrefix + strconv.FormatInt(server, 10)
}

// SourceServer is the server an events spool's source names, 0 for any
// other source (a seed, a test, another spool).
func SourceServer(source string) int64 {
	id, ok := strings.CutPrefix(source, serverSourcePrefix)
	if !ok {
		return 0
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
