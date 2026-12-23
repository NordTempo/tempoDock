package data

import "context"

// Sharer is an engine whose server can hold a database for each of
// several projects, each with logins of its own.
type Sharer interface {
	// Share makes t's server hold exactly plan's databases' logins, as
	// owner (a superuser): databases and logins that are missing are
	// made, a login the plan leaves out stops working at once and is
	// removed. A database it leaves out is left alone. What fails for one
	// database doesn't stop the others.
	Share(ctx context.Context, t Target, owner Credentials, plan []SharedDatabase) error
}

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

// SharedLogin is a login that reaches one database of a shared server.
type SharedLogin struct {
	Credentials
	Access SharedAccess
	// Limit is how many connections it may have open at once.
	Limit int
}
