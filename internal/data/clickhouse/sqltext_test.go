package clickhouse

import (
	"errors"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/data"
)

func TestReadStatement(t *testing.T) {
	for sql, want := range map[string]string{
		"SELECT 1;  -- done":                   "SELECT 1",
		"with x as (select 1) select * from x": "with x as (select 1) select * from x",
		"SHOW TABLES":                          "SHOW TABLES",
		"SELECT format('{}', 1)":               "SELECT format('{}', 1)",
		"SELECT 'FORMAT CSV' AS s":             "SELECT 'FORMAT CSV' AS s",
		"SELECT `format` FROM t # a comment":   "SELECT `format` FROM t",
		"SELECT 'it\\'s' /* note */ ;":         "SELECT 'it\\'s'",
		"SELECT format FROM t":                 "SELECT format FROM t",
		"SELECT 1 AS format FROM t":            "SELECT 1 AS format FROM t",
	} {
		got, err := readStatement(sql)
		if err != nil || got != want {
			t.Errorf("%q: %q, %v", sql, got, err)
		}
	}
	for _, sql := range []string{"", "-- only", "INSERT INTO t VALUES (1)", "ALTER TABLE t DELETE WHERE 1", "SELECT 1 FORMAT CSV", "SELECT 1 FORMAT JSON SETTINGS a = 1", "SELECT 1 INTO OUTFILE 'x'", "SELECT 'open"} {
		if _, err := readStatement(sql); !errors.Is(err, data.ErrInvalid) {
			t.Errorf("%q: %v", sql, err)
		}
	}
}

func TestRedact(t *testing.T) {
	got := New().Redact("SELECT * FROM t WHERE email = 'a\\'b' AND n > 1.5e3 -- why\n")
	if want := "SELECT * FROM t WHERE email = ? AND n > ?  \n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := New().Redact("SELECT " + strings.Repeat("1E+", 1<<18) + "1"); got != "SELECT ?" {
		t.Errorf("a long number: %.40q", got)
	}
}

func TestBaseType(t *testing.T) {
	for in, want := range map[string]string{
		"LowCardinality(Nullable(String))": "String",
		"DateTime64(3, 'UTC')":             "DateTime64",
		"Array(String)":                    "Array",
		"UInt64":                           "UInt64",
	} {
		if got := baseType(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func TestParseError(t *testing.T) {
	e := parseError("", []byte("Code: 60. DB::Exception: Unknown table expression identifier 'x'. (UNKNOWN_TABLE) (version 26.8.6.20 (official build))\n"))
	if e.Code != 60 || e.Message != "Unknown table expression identifier 'x'. (UNKNOWN_TABLE)" {
		t.Errorf("%+v", e)
	}
}
