package redact

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// A secret split across reads of the underlying file is still masked, as
// is one at the very end; text between secrets comes through unchanged.
func TestReaderAcrossReads(t *testing.T) {
	red := New([]string{"s3cr3t-value", "s3cr3t-value-longer", "tiny"})
	in := "start s3cr3t-value mid s3cr3t-value-longer x\ntiny s3cr3t-value"
	want := "start ***** mid ***** x\ntiny *****"
	for name, src := range map[string]io.Reader{
		"one byte": iotest.OneByteReader(strings.NewReader(in)),
		"halves":   iotest.HalfReader(strings.NewReader(in)),
		"whole":    strings.NewReader(in),
	} {
		got, err := io.ReadAll(red.Reader(io.NopCloser(src)))
		if err != nil || string(got) != want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	if err := iotest.TestReader(red.Reader(io.NopCloser(strings.NewReader(in))), []byte(want)); err != nil {
		t.Error(err)
	}
}

// A live writer masks a secret written a byte at a time or split across
// writes, and holds back only a tail that could start one: a prompt
// shows as soon as it is written.
func TestWriter(t *testing.T) {
	red := New([]string{"s3cr3t-value", "s3cr3t-value-longer", "tiny"})
	in := "start s3cr3t-value mid s3cr3t-value-longer x\ntiny s3cr3t-value"
	want := "start ***** mid ***** x\ntiny *****"
	for name, chunk := range map[string]int{"one byte": 1, "sevens": 7, "whole": len(in)} {
		var out strings.Builder
		w, flush := red.Writer(&out)
		for i := 0; i < len(in); i += chunk {
			if _, err := w.Write([]byte(in[i:min(len(in), i+chunk)])); err != nil {
				t.Fatal(err)
			}
		}
		if err := flush(); err != nil || out.String() != want {
			t.Errorf("%s: %q, %v", name, out.String(), err)
		}
	}
	var out strings.Builder
	w, _ := red.Writer(&out)
	_, _ = w.Write([]byte("$ "))
	if out.String() != "$ " {
		t.Errorf("prompt held back: %q", out.String())
	}
	_, _ = w.Write([]byte("echo s3cr"))
	if out.String() != "$ echo " {
		t.Errorf("held %q, want only the secret's start back", out.String())
	}
}
