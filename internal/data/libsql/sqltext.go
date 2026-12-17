package libsql

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/NordTempo/tempoDock/internal/data"
)

// value is one value as the server sends it: {"type": "integer",
// "value": "1"} (64-bit integers as strings), "float" (a number), "text",
// "blob" (base64) or "null".
type value struct {
	Type   string `json:"type"`
	Value  any    `json:"value"`
	Base64 string `json:"base64"`
}

// text is the value as the panel shows it, nil for NULL: integers and
// floats as written, blobs as \x hex.
func (v value) text() *string {
	var s string
	switch v.Type {
	case "null", "":
		return nil
	case "blob":
		b, _ := base64.RawStdEncoding.DecodeString(strings.TrimRight(v.Base64, "="))
		s = `\x` + hex.EncodeToString(b)
	default:
		switch x := v.Value.(type) {
		case string:
			s = x
		case json.Number:
			s = x.String()
		default:
			s = fmt.Sprint(x)
		}
	}
	return &s
}

// appendCell appends v as a page or query cell: floats are JSON numbers,
// everything else a string (integers too: they are 64-bit).
func appendCell(dst []byte, v value, full bool) []byte {
	s := v.text()
	if s == nil {
		return append(dst, "null"...)
	}
	kind := data.CellString
	if v.Type == "float" {
		kind = data.CellNumber
	}
	return data.AppendCell(dst, []byte(*s), kind, full)
}

// typed is a value with its storage class, as cursors keep them: SQLite
// compares by class first, so a key must go back with the class it had.
type typed struct {
	T string `json:"t"`
	V string `json:"v"`
}

func typedOf(v value) *typed {
	s := v.text()
	if s == nil {
		return nil
	}
	return &typed{T: v.Type, V: *s}
}

// literal renders a typed value as SQL.
func (tv typed) literal() (string, error) {
	switch tv.T {
	case "integer", "float":
		if !isNumber(tv.V) {
			return "", fmt.Errorf("%w: %q isn't a number", data.ErrInvalid, tv.V)
		}
		return tv.V, nil
	case "blob":
		return blobLiteral(tv.V)
	case "text":
		if strings.IndexByte(tv.V, 0) >= 0 {
			return "CAST(X'" + hex.EncodeToString([]byte(tv.V)) + "' AS TEXT)", nil
		}
		return quoteString(tv.V)
	}
	return "", fmt.Errorf("%w: unknown value type %q", data.ErrInvalid, tv.T)
}

func quoteIdent(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func quoteTable(name string) string { return quoteIdent(schemaName) + "." + quoteIdent(name) }

func quoteString(s string) (string, error) {
	if strings.IndexByte(s, 0) >= 0 {
		return "", fmt.Errorf("%w: text can't hold NUL bytes; write binary values as \\x hex", data.ErrInvalid)
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'", nil
}

func blobLiteral(v string) (string, error) {
	h, ok := strings.CutPrefix(v, `\x`)
	if _, err := hex.DecodeString(h); !ok || err != nil {
		return "", fmt.Errorf("%w: %q isn't \\x hex", data.ErrInvalid, v)
	}
	return "X'" + h + "'", nil
}

// affinity is a declared type's affinity, by SQLite's rules (in order: INT,
// then CHAR, CLOB or TEXT, then BLOB or no type, then REAL, FLOAT or DOUBLE,
// else NUMERIC).
type affinity uint8

const (
	affNumeric affinity = iota
	affInteger
	affText
	affBlob
	affReal
)

func affinityOf(declared string) affinity {
	t := strings.ToUpper(declared)
	switch {
	case strings.Contains(t, "INT"):
		return affInteger
	case strings.Contains(t, "CHAR"), strings.Contains(t, "CLOB"), strings.Contains(t, "TEXT"):
		return affText
	case t == "", strings.Contains(t, "BLOB"), t == "ANY":
		return affBlob
	case strings.Contains(t, "REAL"), strings.Contains(t, "FLOA"), strings.Contains(t, "DOUBLE"):
		return affReal
	}
	return affNumeric
}

// literal renders a value sent as text (filters, keys, changes) for a
// column of the declared type: \x hex is a blob except in text columns, a
// number is a number except in text columns (SQLite would convert it
// back anyway in numeric ones, and a column without a type keeps what it
// is given), and anything else is text.
func literal(declared, v string) (string, error) {
	aff := affinityOf(declared)
	if aff != affText {
		if strings.HasPrefix(v, `\x`) {
			return blobLiteral(v)
		}
		if isNumber(v) {
			return v, nil
		}
	}
	return quoteString(v)
}

func isNumber(v string) bool {
	i := 0
	if i < len(v) && (v[i] == '+' || v[i] == '-') {
		i++
	}
	digits := 0
	for i < len(v) && v[i] >= '0' && v[i] <= '9' {
		i, digits = i+1, digits+1
	}
	if i < len(v) && v[i] == '.' {
		i++
		for i < len(v) && v[i] >= '0' && v[i] <= '9' {
			i, digits = i+1, digits+1
		}
	}
	if digits == 0 {
		return false
	}
	if i < len(v) && (v[i] == 'e' || v[i] == 'E') {
		i++
		if i < len(v) && (v[i] == '+' || v[i] == '-') {
			i++
		}
		start := i
		for i < len(v) && v[i] >= '0' && v[i] <= '9' {
			i++
		}
		if i == start {
			return false
		}
	}
	return i == len(v)
}

type tokenKind uint8

const (
	tokWord tokenKind = iota
	tokString
	tokNumber
	tokBlob
	tokComment
	tokSpace
	tokOther
)

// scanSQL splits sql into tokens the way SQLite's tokenizer does, as far
// as redaction and the read check need: strings (” doubles a quote),
// quoted names ("", “, []) as words, blob literals (X'..'), numbers
// (with hex), comments (-- and /* */), whitespace and words. fn sees each
// token in order with its offset; the texts joined give sql back. An
// unterminated string, name or comment ends the scan with an error.
func scanSQL(sql string, fn func(kind tokenKind, text string, at int)) error {
	i := 0
	for i < len(sql) {
		c := sql[i]
		start := i
		kind := tokOther
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			for i < len(sql) && strings.IndexByte(" \t\n\r\f", sql[i]) >= 0 {
				i++
			}
			kind = tokSpace
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-':
			i = strings.IndexByte(sql[i:], '\n')
			if i < 0 {
				i = len(sql)
			} else {
				i += start
			}
			kind = tokComment
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				return fmt.Errorf("%w: unterminated comment", data.ErrInvalid)
			}
			i += end + 4
			kind = tokComment
		case (c == 'x' || c == 'X') && i+1 < len(sql) && sql[i+1] == '\'':
			end, ok := closeQuote(sql, i+1, '\'')
			if !ok {
				return fmt.Errorf("%w: unterminated blob literal", data.ErrInvalid)
			}
			i = end
			kind = tokBlob
		case c == '\'':
			end, ok := closeQuote(sql, i, '\'')
			if !ok {
				return fmt.Errorf("%w: unterminated string", data.ErrInvalid)
			}
			i = end
			kind = tokString
		case c == '"' || c == '`':
			end, ok := closeQuote(sql, i, c)
			if !ok {
				return fmt.Errorf("%w: unterminated name", data.ErrInvalid)
			}
			i = end
			kind = tokWord
		case c == '[':
			end := strings.IndexByte(sql[i:], ']')
			if end < 0 {
				return fmt.Errorf("%w: unterminated name", data.ErrInvalid)
			}
			i += end + 1
			kind = tokWord
		case c >= '0' && c <= '9' || c == '.' && i+1 < len(sql) && sql[i+1] >= '0' && sql[i+1] <= '9':
			isHex := c == '0' && start+1 < len(sql) && (sql[start+1] == 'x' || sql[start+1] == 'X')
			for i < len(sql) && (isIdentChar(sql[i]) || sql[i] == '.' ||
				(sql[i] == '+' || sql[i] == '-') && (sql[i-1] == 'e' || sql[i-1] == 'E') && !isHex) {
				i++
			}
			kind = tokNumber
		case isIdentChar(c) || c >= 0x80:
			for i < len(sql) && (isIdentChar(sql[i]) || sql[i] >= 0x80 || sql[i] == '$') {
				i++
			}
			kind = tokWord
		default:
			i++
		}
		fn(kind, sql[start:i], start)
	}
	return nil
}

func closeQuote(s string, i int, q byte) (int, bool) {
	for j := i + 1; j < len(s); j++ {
		if s[j] == q {
			if j+1 < len(s) && s[j+1] == q {
				j++
				continue
			}
			return j + 1, true
		}
	}
	return 0, false
}

func isIdentChar(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// Redact replaces sql's literal values (strings, numbers, blobs) with ?
// and drops its comments.
func (e *Engine) Redact(sql string) string {
	var b strings.Builder
	b.Grow(len(sql))
	err := scanSQL(sql, func(kind tokenKind, text string, _ int) {
		switch kind {
		case tokString, tokNumber, tokBlob:
			b.WriteByte('?')
		case tokComment:
			b.WriteByte(' ')
		default:
			b.WriteString(text)
		}
	})
	if err != nil {
		b.WriteString("?")
	}
	return b.String()
}

// readStatement checks sql is one read and says how to run it: wrap is
// true for a query (SELECT, WITH, VALUES), whose rows Query caps on the
// server, and body is sql without its trailing semicolons and comments.
// EXPLAIN and PRAGMA run as written. The read-only token is the real
// limit: the server refuses writes with it.
func readStatement(sql string) (body string, wrap bool, err error) {
	first, end := "", 0
	err = scanSQL(sql, func(kind tokenKind, text string, at int) {
		switch kind {
		case tokSpace, tokComment:
			return
		case tokWord:
			if first == "" {
				first = strings.ToLower(text)
			}
		case tokOther:
			if first == "" && text == "(" {
				first = "("
			}
			if text == ";" {
				return
			}
		case tokString, tokNumber, tokBlob:
		}
		end = at + len(text)
	})
	if err != nil {
		return "", false, err
	}
	switch first {
	case "":
		return "", false, fmt.Errorf("%w: the statement is empty", data.ErrInvalid)
	case "select", "with", "values", "(":
		return sql[:end], true, nil
	case "explain", "pragma":
		return sql[:end], false, nil
	}
	return "", false, fmt.Errorf("%w: only reads run here (SELECT, WITH, VALUES, EXPLAIN, PRAGMA); changes go through a changeset", data.ErrInvalid)
}

func joinIdents(cols []string) string {
	q := make([]string, len(cols))
	for i, c := range cols {
		q[i] = quoteIdent(c)
	}
	return strings.Join(q, ", ")
}
