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
}

// SharedRestorer is a Sharer that can put a backup's copy of one database
// in its place while the others go on.
type SharedRestorer interface {
	Sharer
	// BeginRestore makes an empty database, into, that is to take the
	// place of another one of t's. All that is put in it must belong to
	// role. FinishRestore puts it there, and what there was goes on as
	// kept: all at once, or not at all. It ends every session in both.
	BeginRestore(ctx context.Context, t Target, owner Credentials, database SharedDatabase) (into, role string, err error)
	FinishRestore(ctx context.Context, t Target, owner Credentials, database, kept string) error
	// SettleRestores deletes what a restore that didn't finish left on t's
	// server, and names the databases that others took the place of. Call
	// it only while none runs.
	SettleRestores(ctx context.Context, t Target, owner Credentials) (kept []string, err error)
}

const (
	// RestoringSuffix ends the name of the database a restore fills. No
	// project's database has a ~ in its name.
	RestoringSuffix = "~restoring"
	// RestoreMark is the comment on a role that is there for a restore
	// only: the login that loads the data, and those that stand in for
	// roles the backup names and the server no longer has.
	RestoreMark = "dock restore"
)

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
