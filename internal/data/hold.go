package data

import "context"

// Holder is an engine whose databases can be kept still while they are
// copied to another server.
type Holder interface {
	// Hold makes whoever writes to t's database wait until the hold ends,
	// as owner. Reading goes on.
	Hold(ctx context.Context, t Target, owner Credentials) (Hold, error)
	// Writable takes back Hold.ReadOnly, and ends every session in the
	// database.
	Writable(ctx context.Context, t Target, owner Credentials) error
}

// Hold keeps a database still until End.
type Hold interface {
	// ReadOnly makes the database refuse writes from now on, after End too,
	// and ends every session in it: who waited to write gets an error. It
	// fails when the hold was lost, for then someone may have written.
	ReadOnly(ctx context.Context) error
	End()
}
