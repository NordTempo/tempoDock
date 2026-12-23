package pg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/NordTempo/tempoDock/internal/data"
)

// sharedMark is the comment on the logins Share made, by which it finds
// the ones to remove.
const sharedMark = "dock connection"

// plainRole takes every power over the server from a role.
const plainRole = " NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS"

// Share implements data.Sharer. A database is owned by a role nobody logs
// in as, <name>_owner; <name>_read and <name>_write hold what the other
// projects may do in it, on tables made later too. A login is a member of
// one of the three, and an owner's works as the owner role, so what it
// makes belongs to the database and outlives the login. Only a database's
// own logins may connect to it.
func (e *Engine) Share(ctx context.Context, t data.Target, owner data.Credentials, plan []data.SharedDatabase) error {
	pg, err := e.sharedConn(ctx, t, owner)
	if err != nil {
		return err
	}
	defer func() { _ = pg.Close(context.Background()) }()
	gone, err := stopLogins(ctx, pg, plan)
	if err != nil {
		return fmt.Errorf("stop the logins that were removed: %w", err)
	}
	if err := closeToOthers(ctx, pg); err != nil {
		return fmt.Errorf("close the server's own databases: %w", err)
	}
	var errs []error
	for _, d := range plan {
		e.bound(ctx, pg)
		if err := e.shareDatabase(ctx, pg, t, owner, d, gone); err != nil {
			errs = append(errs, &data.SharedDatabaseError{Database: d.Name, Err: err})
		}
	}
	e.bound(ctx, pg)
	for _, login := range gone {
		if _, err := pg.Exec(ctx, "DROP ROLE "+ident(login)); err != nil {
			errs = append(errs, &data.SharedDatabaseError{Err: fmt.Errorf("remove the login %s, which no longer works: %w", login, err)})
		}
	}
	return errors.Join(errs...)
}

func ident(name string) string { return pgx.Identifier{name}.Sanitize() }

// sharedSettings stand over a database's own settings, which the project it
// belongs to can change: with another search_path the superuser would call
// that project's functions. A lock a project holds is not waited for long.
var sharedSettings = map[string]string{
	"search_path":                         "pg_catalog",
	"role":                                "none",
	"client_encoding":                     "UTF8",
	"standard_conforming_strings":         "on",
	"default_transaction_read_only":       "off",
	"row_security":                        "off",
	"statement_timeout":                   "30s",
	"lock_timeout":                        "5s",
	"idle_in_transaction_session_timeout": "0",
}

// sharedConn connects as the server's owner, with sharedSettings.
func (e *Engine) sharedConn(ctx context.Context, t data.Target, owner data.Credentials) (*pgx.Conn, error) {
	pg, _, err := e.ownerConnWith(ctx, t, owner, sharedSettings)
	return pg, err
}

func names(ctx context.Context, pg *pgx.Conn, sql string, args ...any) ([]string, error) {
	rows, err := pg.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// stopLogins ends the logins plan leaves out, sessions included, and
// returns them.
func stopLogins(ctx context.Context, pg *pgx.Conn, plan []data.SharedDatabase) ([]string, error) {
	have, err := names(ctx, pg, "SELECT rolname::text FROM pg_roles WHERE shobj_description(oid, 'pg_authid') = $1 ORDER BY 1", sharedMark)
	if err != nil {
		return nil, err
	}
	gone := slices.DeleteFunc(have, func(login string) bool {
		return slices.ContainsFunc(plan, func(d data.SharedDatabase) bool {
			return slices.ContainsFunc(d.Logins, func(l data.SharedLogin) bool { return l.User == login })
		})
	})
	for _, login := range gone {
		if _, err := pg.Exec(ctx, "ALTER ROLE "+ident(login)+" NOLOGIN"); err != nil {
			return nil, err
		}
	}
	_, err = pg.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = ANY($1::text[])", gone)
	return gone, err
}

// closeToOthers keeps logins out of the databases that are the server's
// own: Postgres lets everyone into a new database.
func closeToOthers(ctx context.Context, pg *pgx.Conn) error {
	open, err := names(ctx, pg, `SELECT datname::text FROM pg_database d
WHERE EXISTS (SELECT 1 FROM aclexplode(coalesce(datacl, acldefault('d', datdba))) a WHERE a.grantee = 0) ORDER BY 1`)
	if err != nil {
		return err
	}
	for _, name := range open {
		if _, err := pg.Exec(ctx, "REVOKE ALL ON DATABASE "+ident(name)+" FROM PUBLIC"); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) shareDatabase(ctx context.Context, server *pgx.Conn, t data.Target, owner data.Credentials, d data.SharedDatabase, gone []string) error {
	roles := sharedRoles(d.Name)
	db, ownerRole, write, read := ident(d.Name), ident(roles[data.SharedOwner]), ident(roles[data.SharedWrite]), ident(roles[data.SharedRead])
	for _, role := range roles {
		if err := makeRole(ctx, server, role, " NOLOGIN"); err != nil {
			return err
		}
	}
	made, err := names(ctx, server, "SELECT datname::text FROM pg_database WHERE datname = $1", d.Name)
	if err != nil {
		return err
	}
	if len(made) == 0 {
		if _, err := server.Exec(ctx, "CREATE DATABASE "+db+" OWNER "+ownerRole); err != nil {
			return err
		}
	}
	for _, sql := range []string{
		"ALTER DATABASE " + db + " OWNER TO " + ownerRole,
		"GRANT " + read + " TO " + write,
	} {
		if _, err := server.Exec(ctx, sql); err != nil {
			return err
		}
	}
	if err := closeToOutsiders(ctx, server, d, ownerRole, read); err != nil {
		return err
	}

	t.Database = d.Name
	pg, err := e.sharedConn(ctx, t, owner)
	if err != nil {
		return err
	}
	defer func() { _ = pg.Close(context.Background()) }()
	if len(made) == 0 {
		for _, ext := range d.Extensions {
			if _, err := pg.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS "+ident(ext)+" SCHEMA public"); err != nil {
				// Only a new database gets them: once a project can make
				// things in one, no superuser runs their scripts there.
				_ = pg.Close(context.Background())
				_, dropErr := server.Exec(ctx, "DROP DATABASE "+db)
				return errors.Join(err, dropErr)
			}
		}
	}
	for _, login := range gone {
		if _, err := pg.Exec(ctx, "REASSIGN OWNED BY "+ident(login)+" TO "+ownerRole); err != nil {
			return err
		}
		if _, err := pg.Exec(ctx, "DROP OWNED BY "+ident(login)); err != nil {
			return err
		}
	}
	schemas, err := userSchemas(ctx, pg)
	if err != nil {
		return err
	}
	if err := simpleExec(ctx, pg, sharedGrantsSQL(schemas, ownerRole, write, read)); err != nil {
		return err
	}
	for _, l := range d.Logins {
		if err := shareLogin(ctx, server, d.Name, l, roles); err != nil {
			return fmt.Errorf("login %s: %w", l.User, err)
		}
	}
	return nil
}

// closeToOutsiders leaves a database to the logins of its plan: whoever
// owned it could let any other login of the server in. It ends the
// sessions such a login has.
func closeToOutsiders(ctx context.Context, server *pgx.Conn, d data.SharedDatabase, ownerRole, read string) error {
	granted, err := names(ctx, server, `SELECT DISTINCT r.rolname::text FROM pg_database d, aclexplode(d.datacl) a JOIN pg_roles r ON r.oid = a.grantee
WHERE d.datname = $1 AND a.grantee <> d.datdba`, d.Name)
	if err != nil {
		return err
	}
	db := ident(d.Name)
	sql := "REVOKE ALL ON DATABASE " + db + " FROM PUBLIC CASCADE;\n"
	for _, role := range granted {
		sql += "REVOKE ALL ON DATABASE " + db + " FROM " + ident(role) + " CASCADE;\n"
	}
	if err := simpleExec(ctx, server, sql+"GRANT ALL ON DATABASE "+db+" TO "+ownerRole+";\nGRANT CONNECT ON DATABASE "+db+" TO "+read); err != nil {
		return err
	}
	logins := make([]string, len(d.Logins))
	for i, l := range d.Logins {
		logins[i] = l.User
	}
	_, err = server.Exec(ctx, `SELECT pg_terminate_backend(a.pid) FROM pg_stat_activity a JOIN pg_roles r ON r.oid = a.usesysid
WHERE a.datname = $1 AND r.rolname <> ALL($2::text[]) AND shobj_description(r.oid, 'pg_authid') = $3`, d.Name, logins, sharedMark)
	return err
}

func sharedRoles(database string) map[data.SharedAccess]string {
	return map[data.SharedAccess]string{
		data.SharedOwner: database + "_owner", data.SharedWrite: database + "_write", data.SharedRead: database + "_read",
	}
}

func makeRole(ctx context.Context, pg *pgx.Conn, role, with string) error {
	have, err := names(ctx, pg, "SELECT rolname::text FROM pg_roles WHERE rolname = $1", role)
	if err != nil {
		return err
	}
	verb := "ALTER"
	if len(have) == 0 {
		verb = "CREATE"
	}
	_, err = pg.Exec(ctx, verb+" ROLE "+ident(role)+" WITH"+with+plainRole)
	return err
}

func sharedGrantsSQL(schemas []string, owner, write, read string) string {
	var sql string
	for _, name := range schemas {
		s := ident(name)
		sql += "GRANT USAGE ON SCHEMA " + s + " TO " + read + ";\n" +
			"GRANT SELECT ON ALL TABLES IN SCHEMA " + s + " TO " + read + ";\n" +
			"GRANT INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA " + s + " TO " + write + ";\n" +
			"GRANT SELECT ON ALL SEQUENCES IN SCHEMA " + s + " TO " + read + ";\n" +
			"GRANT USAGE ON ALL SEQUENCES IN SCHEMA " + s + " TO " + write + ";\n"
	}
	later := "ALTER DEFAULT PRIVILEGES FOR ROLE " + owner + " GRANT "
	return sql + later + "USAGE ON SCHEMAS TO " + read + ";\n" +
		later + "SELECT ON TABLES TO " + read + ";\n" +
		later + "INSERT, UPDATE, DELETE ON TABLES TO " + write + ";\n" +
		later + "SELECT ON SEQUENCES TO " + read + ";\n" +
		later + "USAGE ON SEQUENCES TO " + write
}

func shareLogin(ctx context.Context, pg *pgx.Conn, database string, l data.SharedLogin, roles map[data.SharedAccess]string) error {
	verifier, err := scramVerifier(l.Password)
	if err != nil {
		return err
	}
	login := ident(l.User)
	if err := makeRole(ctx, pg, l.User, " LOGIN CONNECTION LIMIT "+strconv.Itoa(l.Limit)+" PASSWORD "+quoteLiteral(verifier)); err != nil {
		return err
	}
	as := "RESET role"
	if l.Access == data.SharedOwner {
		as = "SET role = " + quoteLiteral(roles[data.SharedOwner])
	}
	readOnly := "off"
	if l.Access == data.SharedRead {
		readOnly = "on"
	}
	sql := "COMMENT ON ROLE " + login + " IS " + quoteLiteral(sharedMark) + ";\n"
	for access, role := range roles {
		if access != l.Access {
			sql += "REVOKE " + ident(role) + " FROM " + login + ";\n"
		}
	}
	return simpleExec(ctx, pg, sql+
		"GRANT "+ident(roles[l.Access])+" TO "+login+";\n"+
		"ALTER ROLE "+login+" IN DATABASE "+ident(database)+" "+as+";\n"+
		"ALTER ROLE "+login+" SET default_transaction_read_only = "+readOnly)
}
