package mysql

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/data/mysql/wire"
)

var _ data.Sharer = (*Engine)(nil)

// sharedRole is a role without privileges that every login Share made is
// in, by which it finds the ones to remove.
const sharedRole = "`dock_connection`"

// dropTimeout is how long deleting a database may take.
const dropTimeout = 5 * time.Minute

// sharedPrivileges are what a login may do in its database.
var sharedPrivileges = map[data.SharedAccess][]string{
	data.SharedOwner: {"ALL PRIVILEGES"},
	data.SharedWrite: {"SELECT", "SHOW VIEW", "INSERT", "UPDATE", "DELETE"},
	data.SharedRead:  {"SELECT", "SHOW VIEW"},
}

// Share implements data.Sharer. A login has privileges on its one database
// and may not pass them on. What an owner's login makes there (a view, a
// trigger) works as that login for good, so one that is replaced stays,
// locked, until its database is deleted.
func (e *Engine) Share(ctx context.Context, t data.Target, owner data.Credentials, plan []data.SharedDatabase) error {
	c, err := e.serverConn(ctx, t, owner)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := c.exec(ctx, "CREATE ROLE IF NOT EXISTS "+sharedRole); err != nil {
		return err
	}
	have, err := c.sharedLogins(ctx)
	if err != nil {
		return err
	}
	var errs []error
	fail := func(database, what string, err error) {
		if err != nil {
			errs = append(errs, &data.SharedDatabaseError{Database: database, Err: fmt.Errorf(what+"%w", err)})
		}
	}
	var ended []string
	for login, locked := range have {
		if locked || slices.ContainsFunc(plan, func(d data.SharedDatabase) bool {
			return slices.ContainsFunc(d.Logins, func(l data.SharedLogin) bool { return l.User == login })
		}) {
			continue
		}
		fail("", "stop the login "+login+", which was removed: ", c.exec(ctx, "ALTER USER "+account(login)+" ACCOUNT LOCK"))
		ended = append(ended, login)
	}
	if len(ended) > 0 {
		// One that is still logging in has no name yet.
		if err := c.endSessions(ctx, "USER", append(ended, "unauthenticated user")); err != nil {
			return fmt.Errorf("end the sessions of the logins that were removed: %w", err)
		}
	}
	databases, err := userDatabases(ctx, c, "")
	if err != nil {
		return err
	}
	for _, d := range plan {
		if !slices.Contains(databases, d.Name) {
			if err := c.exec(ctx, "CREATE DATABASE "+quoteIdent(d.Name)); err != nil {
				fail(d.Name, "", err)
				continue
			}
		}
		for _, l := range d.Logins {
			fail(d.Name, "login "+l.User+": ", c.shareLogin(ctx, d.Name, l))
		}
	}
	fail("", "clear away the logins that were removed: ", c.dropLocked(ctx))
	return errors.Join(errs...)
}

// SharedUsage implements data.Sharer. A table that is locked, which MariaDB
// can't measure, counts for nothing.
func (e *Engine) SharedUsage(ctx context.Context, t data.Target, owner data.Credentials) (data.SharedUsage, error) {
	c, err := e.serverConn(ctx, t, owner)
	if err != nil {
		return data.SharedUsage{}, err
	}
	defer func() { _ = c.Close() }()
	usage := data.SharedUsage{Bytes: map[string]int64{}, Open: map[string]int{}}
	if err := c.query(ctx, "SELECT USER, COUNT(*) FROM information_schema.PROCESSLIST GROUP BY USER", 2, func(r [][]byte) (err error) {
		usage.Open[string(r[0])], err = strconv.Atoi(string(r[1]))
		return err
	}); err != nil {
		return usage, err
	}
	// MySQL keeps the sizes it read for a day.
	fresh := "SET information_schema_stats_expiry = 0"
	if c.mariadb {
		fresh = "SET lock_wait_timeout = 0"
	}
	if err := c.exec(ctx, fresh); err != nil {
		return usage, err
	}
	err = c.query(ctx, `SELECT s.SCHEMA_NAME, CAST(COALESCE(SUM(t.DATA_LENGTH + t.INDEX_LENGTH), 0) AS UNSIGNED)
FROM information_schema.SCHEMATA s LEFT JOIN information_schema.TABLES t ON t.TABLE_SCHEMA = s.SCHEMA_NAME
WHERE `+databasesFilter("s.SCHEMA_NAME", "")+" GROUP BY s.SCHEMA_NAME", 2, func(r [][]byte) (err error) {
		usage.Bytes[string(r[0])], err = strconv.ParseInt(string(r[1]), 10, 64)
		return err
	})
	if wire.ErrorCode(err) == errLockWait {
		err = nil
	}
	return usage, err
}

// DropShared implements data.Sharer. It goes on when ctx is canceled.
func (e *Engine) DropShared(ctx context.Context, t data.Target, owner data.Credentials, database string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropTimeout)
	defer cancel()
	c, err := e.serverConn(ctx, t, owner)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	databases, err := userDatabases(ctx, c, "")
	if err != nil {
		return err
	}
	if slices.Contains(databases, database) {
		if err := c.endSessions(ctx, "DB", []string{database}); err != nil {
			return err
		}
		if !c.mariadb && serverInfo(c.Version).VersionNum >= 80022 {
			// Its owner may have closed it to changes.
			if err := c.exec(ctx, "ALTER DATABASE "+quoteIdent(database)+" READ ONLY = 0"); err != nil {
				return err
			}
		}
		if err := c.exec(ctx, "DROP DATABASE "+quoteIdent(database)); err != nil {
			return err
		}
	}
	return c.dropLocked(ctx)
}

// serverConn is ownerConn in no database.
func (e *Engine) serverConn(ctx context.Context, t data.Target, owner data.Credentials) (*conn, error) {
	t.Database = ""
	c, _, err := e.ownerConn(ctx, t, owner)
	return c, err
}

func account(login string) string { return quoteString(login) + "@'%'" }

// sharedLogins are the logins in sharedRole, and which of them are locked.
func (c *conn) sharedLogins(ctx context.Context) (map[string]bool, error) {
	from := "TO_USER FROM mysql.role_edges WHERE FROM_USER"
	if c.mariadb {
		from = "User FROM mysql.roles_mapping WHERE Admin_option = 'N' AND Role"
	}
	names, err := c.names(ctx, "SELECT "+from+" = "+quoteString(strings.Trim(sharedRole, "`")))
	if err != nil {
		return nil, err
	}
	logins := make(map[string]bool, len(names))
	for _, login := range names {
		made, err := c.names(ctx, "SHOW CREATE USER "+account(login))
		if err != nil {
			return nil, err
		}
		logins[login] = strings.Contains(strings.Join(made, ""), " ACCOUNT LOCK")
	}
	return logins, nil
}

// grantPattern is a database's name in a grant, where _ and % stand for
// other names too.
func grantPattern(database string) string {
	return strings.NewReplacer(`\`, `\\`, "_", `\_`, "%", `\%`).Replace(database)
}

func (c *conn) shareLogin(ctx context.Context, database string, l data.SharedLogin) error {
	login := account(l.User)
	alter := "ALTER USER " + login
	if l.Password != "" {
		alter += " IDENTIFIED BY " + quoteString(l.Password)
	}
	pattern := grantPattern(database)
	sql := []string{
		"CREATE USER IF NOT EXISTS " + login + " IDENTIFIED BY " + quoteString(rand.Text()) + " ACCOUNT LOCK",
		"GRANT " + sharedRole + " TO " + login,
	}
	var more []string
	if err := c.query(ctx, "SELECT PRIVILEGE_TYPE, TABLE_SCHEMA FROM information_schema.SCHEMA_PRIVILEGES WHERE GRANTEE = "+quoteString(login), 2, func(r [][]byte) error {
		privilege, on := string(r[0]), string(r[1])
		if on != pattern || l.Access != data.SharedOwner && !slices.Contains(sharedPrivileges[l.Access], privilege) {
			more = append(more, "REVOKE "+privilege+" ON "+quoteIdent(on)+".* FROM "+login)
		}
		return nil
	}); err != nil {
		return err
	}
	sql = slices.Concat(sql, more, []string{
		"GRANT " + strings.Join(sharedPrivileges[l.Access], ", ") + " ON " + quoteIdent(pattern) + ".* TO " + login,
		alter + " WITH MAX_USER_CONNECTIONS " + strconv.Itoa(l.Limit) + " ACCOUNT UNLOCK",
	})
	for _, s := range sql {
		if err := c.exec(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// dropLocked drops the locked logins whose databases are gone. While one is
// there, something in it may work as the login. The server can't be asked
// what does: MariaDB leaves out the triggers of a table that is locked.
func (c *conn) dropLocked(ctx context.Context) error {
	logins, err := c.sharedLogins(ctx)
	if err != nil {
		return err
	}
	databases, err := userDatabases(ctx, c, "")
	if err != nil {
		return err
	}
	needed := map[string]bool{}
	if err := c.query(ctx, "SELECT DISTINCT GRANTEE, TABLE_SCHEMA FROM information_schema.SCHEMA_PRIVILEGES", 2, func(r [][]byte) error {
		if slices.ContainsFunc(databases, func(d string) bool { return grantPattern(d) == string(r[1]) }) {
			needed[string(r[0])] = true
		}
		return nil
	}); err != nil {
		return err
	}
	for login, locked := range logins {
		if !locked || needed[account(login)] {
			continue
		}
		if err := c.exec(ctx, "DROP USER "+account(login)); err != nil {
			return err
		}
	}
	return nil
}

// endSessions ends the sessions with one of values in a column of the
// process list.
func (c *conn) endSessions(ctx context.Context, column string, values []string) error {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = quoteString(v)
	}
	ids, err := c.names(ctx, "SELECT ID FROM information_schema.PROCESSLIST WHERE "+column+" IN ("+strings.Join(quoted, ", ")+")")
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := c.exec(ctx, "KILL "+id); err != nil {
			if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != errUnknownThread {
				return err
			}
		}
	}
	return nil
}

// names reads the first column of a query's rows.
func (c *conn) names(ctx context.Context, sql string) ([]string, error) {
	var out []string
	err := c.query(ctx, sql, 1, func(r [][]byte) error { out = append(out, string(r[0])); return nil })
	return out, err
}
