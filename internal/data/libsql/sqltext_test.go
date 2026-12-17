package libsql

import (
	"errors"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/data"
)

func TestLiteral(t *testing.T) {
	for _, tc := range []struct{ declared, v, want string }{
		{"INTEGER", "42", "42"},
		{"INTEGER", "4x", "'4x'"},
		{"TEXT", "42", "'42'"},
		{"VARCHAR(20)", `\x00`, `'\x00'`},
		{"", "1.5e3", "1.5e3"},
		{"", `\xcafe`, "X'cafe'"},
		{"BLOB", "it's", "'it''s'"},
		{"DECIMAL(10,2)", "-0.5", "-0.5"},
	} {
		if got, err := literal(tc.declared, tc.v); err != nil || got != tc.want {
			t.Errorf("literal(%q, %q) = %s, %v; want %s", tc.declared, tc.v, got, err, tc.want)
		}
	}
	for _, bad := range []string{"a\x00b", `\xzz`} {
		if _, err := literal("", bad); !errors.Is(err, data.ErrInvalid) {
			t.Errorf("literal(%q): %v", bad, err)
		}
	}
}

func TestReadStatement(t *testing.T) {
	for _, tc := range []struct {
		sql, body string
		wrap      bool
	}{
		{"SELECT 1;  -- done\n", "SELECT 1", true},
		{"  with x as (select ';') select * from x ;;", "  with x as (select ';') select * from x", true},
		{"/* c */ (SELECT 1)", "/* c */ (SELECT 1)", true},
		{"PRAGMA table_info(t)", "PRAGMA table_info(t)", false},
		{"EXPLAIN QUERY PLAN SELECT 1", "EXPLAIN QUERY PLAN SELECT 1", false},
	} {
		body, wrap, err := readStatement(tc.sql)
		if err != nil || body != tc.body || wrap != tc.wrap {
			t.Errorf("readStatement(%q) = %q, %v, %v", tc.sql, body, wrap, err)
		}
	}
	for _, bad := range []string{"", " -- only a comment", "DELETE FROM t", "ATTACH 'x' AS y", "SELECT 'open"} {
		if _, _, err := readStatement(bad); !errors.Is(err, data.ErrInvalid) {
			t.Errorf("readStatement(%q): %v", bad, err)
		}
	}
}

func TestRedact(t *testing.T) {
	got := New().Redact("SELECT * FROM \"t\" WHERE a = 'x''y' AND b > 1.5e3 AND c = X'00' -- why\n")
	if want := "SELECT * FROM \"t\" WHERE a = ? AND b > ? AND c = ?  \n"; got != want {
		t.Errorf("Redact = %q, want %q", got, want)
	}
	if got := New().Redact("SELECT " + strings.Repeat("1E+", 1<<18) + "1"); got != "SELECT ?" {
		t.Errorf("a long number: %.40q", got)
	}
}

func TestTypedLiteral(t *testing.T) {
	if got, err := (typed{T: "text", V: "a\x00b"}).literal(); err != nil || got != "CAST(X'610062' AS TEXT)" {
		t.Errorf("text with NUL: %s, %v", got, err)
	}
}

func TestGlobOf(t *testing.T) {
	if got := globOf(`a%b_c\%[*'`); got != `'a*b?c%[[][*]'''` {
		t.Errorf("globOf = %s", got)
	}
}
