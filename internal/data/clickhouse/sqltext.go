package clickhouse

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/NordTempo/tempoDock/internal/data"
)

func quoteIdent(name string) string {
	return "`" + strings.NewReplacer(`\`, `\\`, "`", "\\`").Replace(name) + "`"
}

func quoteTable(db, name string) string { return quoteIdent(db) + "." + quoteIdent(name) }

func quoteString(s string) (string, error) {
	if strings.IndexByte(s, 0) >= 0 {
		return "", fmt.Errorf("%w: text can't hold NUL bytes", data.ErrInvalid)
	}
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'", nil
}

// appendCell appends one JSONCompactEachRow cell as a page or query cell:
// numbers (up to 32 bits and floats; wider integers and decimals come
// quoted) and booleans as they are, strings as text, arrays, maps and
// tuples as their JSON text.
func appendCell(dst []byte, c json.RawMessage, full bool) []byte {
	switch {
	case len(c) == 0 || string(c) == "null":
		return append(dst, "null"...)
	case c[0] == '"':
		var s string
		if json.Unmarshal(c, &s) != nil {
			return data.AppendCell(dst, c, data.CellString, full)
		}
		return data.AppendCell(dst, []byte(s), data.CellString, full)
	case string(c) == "true" || string(c) == "false":
		return append(dst, c...)
	case c[0] == '[' || c[0] == '{':
		return data.AppendCell(dst, c, data.CellString, full)
	}
	return data.AppendCell(dst, c, data.CellNumber, full)
}

type tokenKind uint8

const (
	tokWord tokenKind = iota
	tokString
	tokNumber
	tokComment
	tokSpace
	tokOther
)

// scanSQL splits sql into tokens as far as redaction and the read check
// need: strings (” or \' escapes), quoted names (“ and "") as words,
// numbers, comments (--, # and /* */), whitespace and words. fn sees each
// token in order with its offset. An unterminated string, name or comment
// ends the scan with an error.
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
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-', c == '#':
			if end := strings.IndexByte(sql[i:], '\n'); end < 0 {
				i = len(sql)
			} else {
				i += end
			}
			kind = tokComment
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				return fmt.Errorf("%w: unterminated comment", data.ErrInvalid)
			}
			i += end + 4
			kind = tokComment
		case c == '\'' || c == '"' || c == '`':
			end, ok := closeQuote(sql, i)
			if !ok {
				return fmt.Errorf("%w: unterminated string or name", data.ErrInvalid)
			}
			i = end
			kind = tokWord
			if c == '\'' {
				kind = tokString
			}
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

// closeQuote finds the end of the string or name opening at s[i]: a
// backslash escapes the next byte and a doubled quote is one quote.
func closeQuote(s string, i int) (int, bool) {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case q:
			if j+1 < len(s) && s[j+1] == q {
				j++
				continue
			}
			return j + 1, true
		}
	}
	return 0, false
}

func isWord(w string) bool { return w != "" && (isIdentChar(w[0]) || w[0] >= 0x80) }

func isIdentChar(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// Redact replaces sql's literal values (strings, numbers) with ? and drops
// its comments.
func (e *Engine) Redact(sql string) string {
	var b strings.Builder
	b.Grow(len(sql))
	err := scanSQL(sql, func(kind tokenKind, text string, _ int) {
		switch kind {
		case tokString, tokNumber:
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

// readStatement checks sql is one read and returns it without trailing
// semicolons and comments. The reader's readonly setting is the real
// limit (the server refuses writes from it); this keeps the console to
// statements whose rows the panel can show: no FORMAT or INTO OUTFILE,
// which change where and how rows go.
func readStatement(sql string) (string, error) {
	var words []string
	first, end := "", 0
	err := scanSQL(sql, func(kind tokenKind, text string, at int) {
		switch kind {
		case tokSpace, tokComment:
			return
		case tokWord:
			w := strings.ToLower(text)
			if first == "" {
				first = w
			}
			words = append(words, w)
		case tokOther:
			if first == "" && text == "(" {
				first = "("
			}
			if text == ";" {
				return
			}
			words = append(words, text)
		case tokString, tokNumber:
			words = append(words, "?")
		}
		end = at + len(text)
	})
	if err != nil {
		return "", err
	}
	switch first {
	case "":
		return "", fmt.Errorf("%w: the statement is empty", data.ErrInvalid)
	case "select", "with", "(", "show", "describe", "desc", "explain", "exists":
	default:
		return "", fmt.Errorf("%w: only reads run here (SELECT, WITH, SHOW, DESCRIBE, EXPLAIN, EXISTS); ClickHouse tables are read-only in the panel", data.ErrInvalid)
	}
	for i := 0; i+1 < len(words); i++ {
		switch {
		case words[i] == "format" && isWord(words[i+1]) && (i+2 == len(words) || words[i+2] == "settings"):
			return "", fmt.Errorf("%w: FORMAT isn't available here: the panel reads rows in its own format", data.ErrInvalid)
		case words[i] == "into" && words[i+1] == "outfile":
			return "", fmt.Errorf("%w: INTO OUTFILE isn't available here", data.ErrInvalid)
		}
	}
	return sql[:end], nil
}
