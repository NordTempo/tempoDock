package data

import "context"

// Holder is an engine whose databases can be kept still while they are
// copied to another server.
type Holder interface {
	// Hold makes whoever writes to t's database wait until the hold ends,
	// as owner. Reading goes on.
	Hold(ctx context.Context, t Target, owner Credentials) (Hold, error)
	// TrySettings fails when PutRest would for one of settings. It changes
	// nothing.
	TrySettings(ctx context.Context, t Target, as Credentials, settings []Setting) error
	// PutRest gives t's database what a dump of another one lacks, as who
	// owns it.
	PutRest(ctx context.Context, t Target, as Credentials, rest Rest) error
	// Writable takes back Hold.ReadOnly, and ends every session in the
	// database.
	Writable(ctx context.Context, t Target, owner Credentials) error
}

// Hold keeps a database still until End.
type Hold interface {
	// Settings are those of the database itself, which PutRest puts into
	// another.
	Settings(ctx context.Context) ([]Setting, error)
	// ReadOnly makes the database refuse writes from now on, after End too,
	// and ends every session in it: who waited to write gets an error. It
	// fails when a dump made since the hold began may lack something, other
	// than the Rest it answers with.
	ReadOnly(ctx context.Context) (Rest, error)
	End()
}

// Rest is what a dump made during a Hold lacks: the sequences that went on
// meanwhile, and the settings of the database itself. Pass it to
// Holder.PutRest.
type Rest struct {
	Sequences []Sequence
	Settings  []Setting
}

// Sequence is a sequence, by its quoted name with its schema, and the last
// number it gave out, or the first one when Unused.
type Sequence struct {
	Name   string
	Last   int64
	Unused bool
}

// Setting is what a database has set for every session in it.
type Setting struct{ Name, Value string }
