package data

import "context"

// Sharer is an engine whose server can hold a database for each of
// several projects, each with logins of its own.
type Sharer interface {
	// Share makes t's server hold exactly plan's databases' logins, as
	// owner (a superuser): databases and logins that are missing are
	// made, a login the plan leaves out stops working at once and is
	// removed. A database it leaves out is left alone. What fails for one
	// database is a SharedDatabaseError and doesn't stop the others; all of
	// them come joined.
	Share(ctx context.Context, t Target, owner Credentials, plan []SharedDatabase) error
	// SharedUsage reads what t's databases and logins take, as owner.
	SharedUsage(ctx context.Context, t Target, owner Credentials) (SharedUsage, error)
	// DropShared deletes one of t's databases, as owner, with all in it.
	DropShared(ctx context.Context, t Target, owner Credentials, database string) error
	// SwapShared puts one of t's databases, with, in the place of another,
	// which goes on as kept: all at once, or not at all. It ends every
	// session in both, and no login opens either until the next Share.
	SwapShared(ctx context.Context, t Target, owner Credentials, database, with, kept string) error
}

// SharedUsage is what a shared server's databases take, by name, and how
// many connections each login has open.
type SharedUsage struct {
	Bytes map[string]int64
	Open  map[string]int
}

// SharedDatabaseError is what failed for one database of a shared server,
// or, without a Database, for a login that is gone.
type SharedDatabaseError struct {
	Database string
	Err      error
}

func (e *SharedDatabaseError) Error() string {
	if e.Database == "" {
		return e.Err.Error()
	}
	return "database " + e.Database + ": " + e.Err.Error()
}

func (e *SharedDatabaseError) Unwrap() error { return e.Err }

// SharedDatabase is one database of a shared server and who may log in.
type SharedDatabase struct {
	Name string
	// Extensions are created with the database.
	Extensions []string
	Logins     []SharedLogin
}

// SharedAccess is what a login may do in its database.
type SharedAccess string

// Shared access, from most to least: change its tables, change the rows
// in them, read them.
const (
	SharedOwner SharedAccess = "owner"
	SharedWrite SharedAccess = "write"
	SharedRead  SharedAccess = "read"
)

// SharedOwnerRole is the role a shared server's database, and all in it,
// belongs to. Nobody logs in as it.
func SharedOwnerRole(database string) string { return database + "_owner" }

// SharedLogin is a login that reaches one database of a shared server.
// Without a Password it keeps the one it has.
type SharedLogin struct {
	Credentials
	Access SharedAccess
	// Limit is how many connections it may have open at once.
	Limit int
}
