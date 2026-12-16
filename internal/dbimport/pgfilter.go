package dbimport

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// maxHeld is how much of one statement the filter holds to decide
// whether it keeps it. A longer statement (a long INSERT) is kept and
// streamed on: every statement the filter leaves out is short.
const maxHeld = 64 << 10

type lexState uint8

const (
	lexNormal lexState = iota
	lexSingle
	lexEscape // E'...' with backslash escapes
	lexDouble
	lexDollar
	lexBlock
	lexLine
)

// pgFilter copies a plain-format Postgres dump statement by statement,
// leaving out what names roles or other databases (owners, grants,
// CREATE DATABASE, \connect) and transaction control, since the import
// runs as the database's owner in one transaction of its own. COPY data
// passes through untouched. It refuses psql commands other than the few
// pg_dump writes, and a dump that ends inside a statement (cut short).
type pgFilter struct {
	w       io.Writer
	stmt    []byte
	blank   bool // stmt holds only whitespace and comments so far
	stream  bool // stmt was too long to hold: kept, written as it comes
	state   lexState
	depth   int // block comment nesting
	tag     []byte
	copying bool // the statement just ended was COPY ... FROM stdin
	atomic  bool // stmt is a routine inside its BEGIN ATOMIC body
	seg     int  // where in stmt the body's current statement starts
	line    int
}

func filterPostgres(w io.Writer, r *bufio.Reader) error {
	f := &pgFilter{w: w, blank: true}
	inCopy, lineStart := false, true
	var carry []byte
	for {
		chunk, err := r.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		if len(carry) > 0 {
			carry = append(carry, chunk...)
			chunk = carry
		}
		if len(chunk) > 0 {
			if lineStart {
				f.line++
			}
			if inCopy {
				if lineStart && isCopyEnd(chunk, err) {
					inCopy = false
				}
				if _, werr := w.Write(chunk); werr != nil {
					return werr
				}
				lineStart = chunk[len(chunk)-1] == '\n'
			} else {
				stop := len(chunk)
				if full {
					// A token that starts near the end may go on in the
					// next piece: lex it with that piece instead.
					stop = max(0, len(chunk)-lookahead)
					if stop > 0 && (chunk[stop] == '\'' || chunk[stop] == '$') {
						// A quote's meaning hangs on the byte before it (E'', a$b).
						stop--
					}
				}
				n, ferr := f.feed(chunk, stop)
				if ferr != nil {
					return ferr
				}
				carry = append(carry[:0:0], chunk[n:]...)
				lineStart = n > 0 && chunk[n-1] == '\n'
				if f.copying && lineStart {
					// The rest of COPY's line (its newline) goes before the data.
					if _, werr := w.Write(f.stmt); werr != nil {
						return werr
					}
					f.stmt, f.copying, inCopy = f.stmt[:0], false, true
				}
			}
		}
		switch {
		case full:
			continue
		case errors.Is(err, io.EOF):
			if inCopy {
				return Problem("the dump ends inside the data of a table (COPY without its closing \\.): it was cut short")
			}
			if !f.blank || f.stream || f.state == lexBlock {
				return Problem(fmt.Sprintf("the dump ends inside a statement (line %d): it was cut short", f.line))
			}
			return nil
		case err != nil:
			return err
		}
	}
}

// lookahead is the most a token can need past its first byte: a dollar
// quote's tag (63 bytes at most) between its two $.
const lookahead = 128

func isCopyEnd(chunk []byte, err error) bool {
	s := bytes.TrimRight(chunk, "\r\n")
	return bytes.Equal(s, []byte(`\.`)) && (chunk[len(chunk)-1] == '\n' || errors.Is(err, io.EOF))
}

// feed lexes b, a line or a piece of one, starting no token at or past
// stop, and says how much of b it took; the rest comes again with the
// next piece.
func (f *pgFilter) feed(b []byte, stop int) (int, error) {
	start, i := 0, 0
	for ; i < stop; i++ {
		c := b[i]
		switch f.state {
		case lexLine:
			if c == '\n' {
				f.state = lexNormal
			}
		case lexBlock:
			if c == '*' && i+1 < len(b) && b[i+1] == '/' {
				i++
				if f.depth--; f.depth == 0 {
					f.state = lexNormal
				}
			} else if c == '/' && i+1 < len(b) && b[i+1] == '*' {
				i++
				f.depth++
			}
		case lexSingle:
			if c == '\'' {
				f.state = lexNormal
			}
		case lexEscape:
			switch c {
			case '\\':
				i++
			case '\'':
				f.state = lexNormal
			}
		case lexDouble:
			if c == '"' {
				f.state = lexNormal
			}
		case lexDollar:
			if c == '$' && bytes.HasPrefix(b[i+1:], f.tag) && i+1+len(f.tag) < len(b) && b[i+1+len(f.tag)] == '$' {
				i += len(f.tag) + 1
				f.state = lexNormal
			}
		case lexNormal:
			switch {
			case c == '-' && i+1 < len(b) && b[i+1] == '-':
				f.state = lexLine
				i++
			case c == '/' && i+1 < len(b) && b[i+1] == '*':
				f.state, f.depth = lexBlock, 1
				i++
			case c == '\'':
				f.state = lexSingle
				if i > 0 && (b[i-1] == 'E' || b[i-1] == 'e') && (i < 2 || !identChar(b[i-2])) {
					f.state = lexEscape
				}
				f.blank = false
			case c == '"':
				f.state = lexDouble
				f.blank = false
			case c == '$' && (i == 0 || !identChar(b[i-1])):
				if tag, ok := dollarTag(b[i+1:]); ok {
					f.tag = append(f.tag[:0], tag...)
					f.state = lexDollar
					i += len(tag) + 1
				}
				f.blank = false
			case c == '\\':
				if !f.blank || f.stream || !onlySpace(b[start:i]) {
					return 0, Problem(fmt.Sprintf("line %d: a psql command (\\) inside a statement; a dump can't run psql commands", f.line))
				}
				if err := metaCommand(b[i:], f.line); err != nil {
					return 0, err
				}
				f.stmt = f.stmt[:0]
				return len(b), nil
			case c == ';':
				if err := f.end(b[start : i+1]); err != nil {
					return 0, err
				}
				start = i + 1
			case c != ' ' && c != '\t' && c != '\n' && c != '\r':
				f.blank = false
			}
		}
	}
	i = min(i, len(b))
	return i, f.hold(b[start:i])
}

// hold adds p to the statement being read, or writes it when the
// statement is too long to hold.
func (f *pgFilter) hold(p []byte) error {
	if f.stream {
		_, err := f.w.Write(p)
		return err
	}
	f.stmt = append(f.stmt, p...)
	if len(f.stmt) <= maxHeld {
		return nil
	}
	h := head(f.stmt)
	if f.blank {
		// Blanks and comments before a statement: whole ones go on ahead
		// of it; one this long that is still open hides what follows.
		if f.state != lexNormal {
			return Problem(fmt.Sprintf("line %d: a comment longer than %d KB", f.line, maxHeld>>10))
		}
		_, err := f.w.Write(f.stmt)
		f.stmt = f.stmt[:0]
		return err
	}
	if f.atomic || isRoutine(h) && beginAtomic.Match(unquoted(f.stmt)) {
		return Problem(fmt.Sprintf("line %d: a routine body (BEGIN ATOMIC) longer than %d KB", f.line, maxHeld>>10))
	}
	if bytes.HasPrefix(h, []byte("COPY")) || bytes.HasPrefix(h, []byte("ALTER ")) || leftOutHead(h) || endsTransaction(f.stmt, h) {
		return Problem(fmt.Sprintf("line %d: a %s statement longer than %d KB", f.line, bytes.Fields(h)[0], maxHeld>>10))
	}
	f.stream = true
	_, err := f.w.Write(f.stmt)
	f.stmt = f.stmt[:0]
	return err
}

// end finishes the statement whose last piece (up to its ;) is p.
func (f *pgFilter) end(p []byte) error {
	if f.stream {
		f.stmt, f.blank, f.stream = f.stmt[:0], true, false
		_, err := f.w.Write(p)
		return err
	}
	f.stmt = append(f.stmt, p...)
	h := head(f.stmt)
	// A SQL-standard routine body (BEGIN ATOMIC ... END) holds
	// statements of its own: the routine ends at the ; after its END.
	switch {
	case f.atomic && !atomicEnd.Match(unquoted(f.stmt[f.seg:])):
		f.seg = len(f.stmt)
		return nil
	case f.atomic:
		f.atomic = false
	case isRoutine(h):
		if u := unquoted(f.stmt); beginAtomic.Match(u) && !emptyAtomic.Match(u) {
			f.atomic, f.seg = true, len(f.stmt)
			return nil
		}
	}
	defer func() { f.stmt, f.blank = f.stmt[:0], true }()
	if leftOut(h, f.stmt) {
		return nil
	}
	if endsTransaction(f.stmt, h) {
		return Problem(fmt.Sprintf("line %d: the dump ends its transaction itself (%s); an import runs in one transaction of its own, so take that line out", f.line, bytes.TrimRight(h, " ;")))
	}
	if bytes.HasPrefix(h, []byte("COPY ")) && copyFromStdin.Match(unquoted(f.stmt)) {
		f.copying = true
	}
	_, err := f.w.Write(f.stmt)
	return err
}

var (
	// copyFromStdin is COPY's one form that reads data from the dump:
	// a table, its columns, FROM STDIN (quoted text taken out first).
	copyFromStdin = regexp.MustCompile(`(?is)^\s*COPY\s+[^()]*?(\([^()]*\))?\s*FROM\s+STDIN\b`)
	beginAtomic   = regexp.MustCompile(`(?i)\bBEGIN\s+ATOMIC\b`)
	emptyAtomic   = regexp.MustCompile(`(?i)\bBEGIN\s+ATOMIC\s+END\s*;\s*$`)
	atomicEnd     = regexp.MustCompile(`(?i)^\s*END\s*;\s*$`)
	ownerTo       = regexp.MustCompile(`(?is)\sOWNER\s+TO\s+("(?:[^"]|"")+"|[a-z_][a-z0-9_$]*)\s*;\s*$`)
	// leftOutHeads are the statements the import leaves out, by their
	// first words (upper case, single spaces).
	leftOutHeads = [][]byte{
		[]byte("GRANT "), []byte("REVOKE "), []byte("ALTER DEFAULT PRIVILEGES "),
		[]byte("CREATE DATABASE "), []byte("ALTER DATABASE "), []byte("DROP DATABASE "), []byte("COMMENT ON DATABASE "),
		[]byte("CREATE ROLE "), []byte("ALTER ROLE "), []byte("DROP ROLE "),
		[]byte("CREATE USER "), []byte("ALTER USER "), []byte("DROP USER "),
		[]byte("SET SESSION AUTHORIZATION "), []byte("RESET SESSION AUTHORIZATION"), []byte("SET ROLE "), []byte("RESET ROLE"),
		[]byte("BEGIN;"), []byte("BEGIN TRANSACTION"), []byte("BEGIN WORK"), []byte("START TRANSACTION"), []byte("COMMIT"),
	}
)

// endsTransaction says whether stmt, starting with h, ends the
// transaction (ROLLBACK TO a savepoint doesn't).
func endsTransaction(stmt, h []byte) bool {
	if !bytes.HasPrefix(h, []byte("END")) && !bytes.HasPrefix(h, []byte("ABORT")) && !bytes.HasPrefix(h, []byte("ROLLBACK")) && !bytes.HasPrefix(h, []byte("PREPARE")) {
		return false
	}
	// Comments between its words read as spaces; a space at the end
	// stands for whatever (more comment, or nothing) comes next.
	h = append(head(unquoted(stmt)), ' ')
	for _, p := range []string{"END;", "END ", "ABORT", "PREPARE TRANSACTION", "ROLLBACK;", "ROLLBACK AND", "ROLLBACK PREPARED"} {
		if bytes.HasPrefix(h, []byte(p)) {
			return true
		}
	}
	for _, p := range []string{"ROLLBACK ", "ROLLBACK WORK ", "ROLLBACK TRANSACTION "} {
		if rest, ok := bytes.CutPrefix(h, []byte(p)); ok && !bytes.HasPrefix(rest, []byte("TO ")) && !bytes.HasPrefix(rest, []byte("WORK ")) && !bytes.HasPrefix(rest, []byte("TRANSACTION ")) {
			return true
		}
	}
	return false
}

// unquoted is stmt with every quoted string, identifier and
// dollar-quoted body replaced by x and every comment by a space, for
// matching its keywords.
func unquoted(stmt []byte) []byte {
	out := make([]byte, 0, len(stmt))
	for i := 0; i < len(stmt); i++ {
		c := stmt[i]
		end := -1
		switch {
		case c == '-' && i+1 < len(stmt) && stmt[i+1] == '-':
			end = bytes.IndexByte(stmt[i:], '\n')
		case c == '/' && i+1 < len(stmt) && stmt[i+1] == '*':
			if j := blockEnd(stmt[i:]); j >= 0 {
				end = j - 1
			}
		case c == '\'' || c == '"':
			escape := c == '\'' && i > 0 && (stmt[i-1] == 'E' || stmt[i-1] == 'e')
			for j := i + 1; j < len(stmt); j++ {
				if escape && stmt[j] == '\\' {
					j++
				} else if stmt[j] == c {
					end = j - i
					break
				}
			}
		case c == '$' && (i == 0 || !identChar(stmt[i-1])):
			if tag, ok := dollarTag(stmt[i+1:]); ok {
				closing := append(append([]byte{'$'}, tag...), '$')
				if j := bytes.Index(stmt[i+len(closing):], closing); j >= 0 {
					end = j + 2*len(closing) - 1
				}
			}
		default:
			out = append(out, c)
			continue
		}
		mask := byte('x')
		if c == '-' || c == '/' {
			mask = ' '
		}
		if end < 0 {
			return append(out, mask)
		}
		out = append(out, mask)
		i += end
	}
	return out
}

func isRoutine(h []byte) bool {
	h = bytes.TrimPrefix(h, []byte("CREATE OR REPLACE "))
	return bytes.HasPrefix(h, []byte("CREATE FUNCTION ")) || bytes.HasPrefix(h, []byte("CREATE PROCEDURE ")) ||
		bytes.HasPrefix(h, []byte("FUNCTION ")) || bytes.HasPrefix(h, []byte("PROCEDURE "))
}

func leftOut(h, stmt []byte) bool {
	return leftOutHead(h) || bytes.HasPrefix(h, []byte("ALTER ")) && ownerTo.Match(stmt)
}

func leftOutHead(h []byte) bool {
	for _, p := range leftOutHeads {
		if bytes.HasPrefix(h, p) {
			return true
		}
	}
	return false
}

// blockEnd is the length of the block comment s starts with, nested
// ones inside it included, or -1 when it doesn't end in s.
func blockEnd(s []byte) int {
	depth := 0
	for i := 0; i+1 < len(s); i++ {
		switch {
		case s[i] == '/' && s[i+1] == '*':
			depth++
			i++
		case s[i] == '*' && s[i+1] == '/':
			i++
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// head is the start of a statement without leading whitespace and
// comments, its words upper-cased and separated by single spaces.
func head(stmt []byte) []byte {
	s := stmt
	for {
		s = bytes.TrimLeft(s, " \t\r\n")
		switch {
		case bytes.HasPrefix(s, []byte("--")):
			i := bytes.IndexByte(s, '\n')
			if i < 0 {
				return nil
			}
			s = s[i+1:]
			continue
		case bytes.HasPrefix(s, []byte("/*")):
			i := blockEnd(s)
			if i < 0 {
				return nil
			}
			s = s[i:]
			continue
		}
		break
	}
	out := make([]byte, 0, 40)
	space := false
	for _, c := range s[:min(len(s), 40)] {
		switch c {
		case ' ', '\t', '\r', '\n':
			space = true
			continue
		}
		if space && len(out) > 0 {
			out = append(out, ' ')
		}
		space = false
		if 'a' <= c && c <= 'z' {
			c -= 'a' - 'A'
		}
		out = append(out, c)
	}
	return out
}

// metaCommand checks a psql command line: \connect (pg_dump -C) and
// \restrict / \unrestrict (pg_dump 17.6 and later) are left out, any
// other is refused.
func metaCommand(line []byte, n int) error {
	name := line[1:]
	if i := bytes.IndexAny(name, " \t\r\n"); i >= 0 {
		name = name[:i]
	}
	switch string(name) {
	case "connect", "c", "restrict", "unrestrict":
		return nil
	}
	return Problem(fmt.Sprintf("line %d: the psql command \\%s; a dump can't run psql commands", n, name))
}

func dollarTag(b []byte) ([]byte, bool) {
	for i, c := range b {
		switch {
		case c == '$':
			return b[:i], true
		case identChar(c) && (i > 0 || c < '0' || c > '9'):
		default:
			return nil, false
		}
	}
	return nil, false
}

func identChar(c byte) bool {
	return c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c >= 0x80
}

func onlySpace(b []byte) bool {
	return len(bytes.TrimLeft(b, " \t\r\n")) == 0
}
