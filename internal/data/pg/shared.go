package pg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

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
	server, err := e.shareServer(ctx, t, owner)
	if err != nil {
		return err
	}
	defer server.close()
	pg := server.pg
	gone, err := removedLogins(ctx, pg, plan)
	if err != nil {
		return err
	}
	var errs []error
	fail := func(database, what string, err error) {
		if err != nil {
			errs = append(errs, &data.SharedDatabaseError{Database: database, Err: fmt.Errorf(what+"%w", err)})
		}
	}
	for _, login := range gone {
		fail("", "stop the login "+login+", which was removed: ", server.stopLogin(ctx, login))
	}
	if err := endSessions(ctx, pg, gone); err != nil {
		return fmt.Errorf("end the sessions of the logins that were removed: %w", err)
	}
	fail("", "close the server's own databases: ", closeToOthers(ctx, pg, plan))
	for _, d := range plan {
		e.bound(ctx, pg)
		fail(d.Name, "", e.shareDatabase(ctx, server, t, owner, d, gone))
	}
	e.bound(ctx, pg)
	for _, login := range gone {
		fail("", "remove the login "+login+", which no longer works: ", server.force(ctx, "DROP ROLE "+ident(login)))
	}
	fail("", "end the sessions of the logins that were removed: ", endSessions(ctx, pg, gone))
	return errors.Join(errs...)
}

// shareServer is the superuser on a shared server: pg works, and other ends
// the sessions that hold it up (force).
type shareServer struct {
	e         *Engine
	pg, other *pgx.Conn
}

func (e *Engine) shareServer(ctx context.Context, t data.Target, owner data.Credentials) (*shareServer, error) {
	pg, err := e.sharedConn(ctx, t, owner)
	if err != nil {
		return nil, err
	}
	s := &shareServer{e: e, pg: pg}
	if s.other, err = e.sharedConn(ctx, t, owner); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *shareServer) close() {
	for _, pg := range []*pgx.Conn{s.pg, s.other} {
		if pg != nil {
			_ = pg.Close(context.Background())
		}
	}
}

// force runs sql, which changes roles or databases as such, and ends every
// project's session that makes it wait: a login may change its own role,
// and an owner its database, in a transaction it never ends.
func (s *shareServer) force(ctx context.Context, sql string) error { return s.forceOn(ctx, s.pg, sql) }

// forceOn is force on pg, a superuser's connection to one of the databases.
func (s *shareServer) forceOn(ctx context.Context, pg *pgx.Conn, sql string) error {
	var err error
	for range 5 {
		done, ended := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(ended)
			for {
				select {
				case <-done:
					return
				case <-time.After(100 * time.Millisecond):
				}
				s.e.bound(ctx, s.other)
				if _, err := s.other.Exec(ctx, `SELECT pg_terminate_backend(b.pid) FROM unnest(pg_blocking_pids($1)) AS b(pid)
LEFT JOIN pg_stat_activity a ON a.pid = b.pid LEFT JOIN pg_roles r ON r.oid = a.usesysid WHERE NOT coalesce(r.rolsuper, false)`, int32(pg.PgConn().PID())); err != nil {
					return
				}
			}
		}()
		s.e.bound(ctx, pg)
		err = simpleExec(ctx, pg, sql)
		close(done)
		<-ended
		if err == nil || ctx.Err() != nil {
			return err
		}
	}
	return err
}

// SharedUsage implements data.Sharer.
func (e *Engine) SharedUsage(ctx context.Context, t data.Target, owner data.Credentials) (data.SharedUsage, error) {
	pg, err := e.sharedConn(ctx, t, owner)
	if err != nil {
		return data.SharedUsage{}, err
	}
	defer func() { _ = pg.Close(context.Background()) }()
	bytes, err := counts[int64](ctx, pg, "SELECT datname::text, pg_database_size(oid) FROM pg_database WHERE datname NOT IN ('template0', 'template1')")
	if err != nil {
		return data.SharedUsage{}, err
	}
	open, err := counts[int](ctx, pg, "SELECT usename::text, count(*) FROM pg_stat_activity WHERE usename IS NOT NULL GROUP BY usename")
	return data.SharedUsage{Bytes: bytes, Open: open}, err
}

// dropTimeout is how long deleting a database may take.
const dropTimeout = 5 * time.Minute

// errHalfDropped is about a database whose deletion was cut short: all
// that Postgres still does with it is to drop it.
var errHalfDropped = errors.New("its deletion was cut short: delete it again")

// inServer reports whether the server has a database, and errHalfDropped.
func (s *shareServer) inServer(ctx context.Context, database string) (bool, error) {
	limits, err := counts[int](ctx, s.pg, "SELECT datname::text, datconnlimit FROM pg_database")
	limit, ok := limits[database]
	if err == nil && ok && limit == -2 {
		err = errHalfDropped
	}
	return ok, err
}

// DropShared implements data.Sharer. It goes on when ctx is canceled: a
// drop that stops halfway breaks the database.
func (e *Engine) DropShared(ctx context.Context, t data.Target, owner data.Credentials, database string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropTimeout)
	defer cancel()
	server, err := e.shareServer(ctx, t, owner)
	if err != nil {
		return err
	}
	defer server.close()
	have, err := server.inServer(ctx, database)
	half := errors.Is(err, errHalfDropped)
	if err != nil && !half {
		return err
	}
	if err := server.dropGrants(ctx, t, owner, database); err != nil {
		return err
	}
	if have && !half {
		if err := server.force(ctx, "ALTER DATABASE "+ident(database)+" WITH IS_TEMPLATE false"); err != nil {
			return err
		}
	}
	if have {
		if err := server.force(ctx, "DROP DATABASE "+ident(database)+" WITH (FORCE)"); err != nil {
			return err
		}
	}
	for _, role := range sharedRoles(database) {
		have, err := names(ctx, server.pg, "SELECT rolname::text FROM pg_roles WHERE rolname = $1", role)
		if err != nil {
			return err
		}
		if len(have) == 0 {
			continue
		}
		if err := server.force(ctx, "DROP OWNED BY "+ident(role)+";\nDROP ROLE "+ident(role)); err != nil {
			return err
		}
	}
	return nil
}

// dropGrants takes from the roles of a database what other databases'
// owners granted them, which would keep the roles from being dropped.
func (s *shareServer) dropGrants(ctx context.Context, t data.Target, owner data.Credentials, database string) error {
	var roles []string
	for _, role := range sharedRoles(database) {
		roles = append(roles, role)
	}
	others, err := names(ctx, s.pg, `SELECT DISTINCT d.datname::text FROM pg_shdepend s JOIN pg_database d ON d.oid = s.dbid JOIN pg_roles r ON r.oid = s.refobjid
WHERE s.refclassid = 'pg_authid'::regclass AND r.rolname = ANY($1) AND d.datname <> $2`, roles, database)
	if err != nil {
		return err
	}
	for _, other := range others {
		t.Database = other
		pg, err := s.e.sharedConn(ctx, t, owner)
		if err != nil {
			return err
		}
		for _, role := range roles {
			have, nerr := names(ctx, pg, "SELECT rolname::text FROM pg_roles WHERE rolname = $1", role)
			if err = nerr; err == nil && len(have) > 0 {
				err = s.forceOn(ctx, pg, "DROP OWNED BY "+ident(role))
			}
			if err != nil {
				break
			}
		}
		_ = pg.Close(context.Background())
		if err != nil {
			return fmt.Errorf("take the grants of %s in %s: %w", database, other, err)
		}
	}
	return nil
}

// swapSettings are a database's settings that SwapShared leaves behind:
// they would have to be in force to be copied, which takes the superuser's
// powers from it.
var swapSettings = []string{"role", "session_authorization", "local_preload_libraries", "session_preload_libraries"}

// SwapShared implements data.Sharer. The roles that own the databases and
// hold what others may do in them change names along, so what is in each
// stays its own.
func (e *Engine) SwapShared(ctx context.Context, t data.Target, owner data.Credentials, database, with, kept string) error {
	server, err := e.shareServer(ctx, t, owner)
	if err != nil {
		return err
	}
	defer server.close()
	both := []string{database, with}
	opened := func(yes bool) error {
		var errs []error
		for _, name := range both {
			errs = append(errs, server.force(context.WithoutCancel(ctx), "ALTER DATABASE "+ident(name)+" WITH ALLOW_CONNECTIONS "+strconv.FormatBool(yes)))
		}
		return errors.Join(errs...)
	}
	if err := server.copySettings(ctx, database, with); err != nil {
		return err
	}
	var sql string
	old, fresh, left := sharedRoles(database), sharedRoles(with), sharedRoles(kept)
	for access, role := range old {
		members, err := names(ctx, server.pg, `SELECT l.rolname::text FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid JOIN pg_roles l ON l.oid = m.member
WHERE g.rolname = $1 AND shobj_description(l.oid, 'pg_authid') = $2`, role, sharedMark)
		if err != nil {
			return err
		}
		for _, login := range members {
			sql += "REVOKE " + ident(role) + " FROM " + ident(login) + ";\n"
		}
		sql += "ALTER ROLE " + ident(role) + " RENAME TO " + ident(left[access]) + ";\n" +
			"ALTER ROLE " + ident(fresh[access]) + " RENAME TO " + ident(role) + ";\n"
	}
	sql += "ALTER DATABASE " + ident(database) + " RENAME TO " + ident(kept) + ";\n" +
		"ALTER DATABASE " + ident(with) + " RENAME TO " + ident(database) + ";\n" +
		"ALTER DATABASE " + ident(kept) + " WITH ALLOW_CONNECTIONS true;\n" +
		"ALTER DATABASE " + ident(database) + " WITH ALLOW_CONNECTIONS true"
	if err := opened(false); err != nil {
		return errors.Join(err, opened(true))
	}
	if err := emptyOut(ctx, server.pg, both); err != nil {
		return errors.Join(err, opened(true))
	}
	if err := server.force(ctx, sql); err != nil {
		return errors.Join(err, opened(true))
	}
	return nil
}

// emptyOut ends every session in the databases, those too that are still
// starting, and waits for them to be gone.
func emptyOut(ctx context.Context, pg *pgx.Conn, databases []string) error {
	_, err := pg.Exec(ctx, `SELECT pg_terminate_backend(pid, 5000) FROM (
	SELECT pid FROM pg_stat_activity WHERE datname = ANY($1)
	UNION
	SELECT l.pid FROM pg_locks l JOIN pg_database d ON d.oid = l.objid
	WHERE l.locktype = 'object' AND l.classid = 'pg_database'::regclass AND d.datname = ANY($1)
) inside WHERE pid IS NOT NULL AND pid <> pg_backend_pid()`, databases)
	return err
}

// copySettings gives database to the settings that database from has.
func (s *shareServer) copySettings(ctx context.Context, from, to string) error {
	set, err := names(ctx, s.pg, `SELECT c FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase, unnest(s.setconfig) c
WHERE s.setrole = 0 AND d.datname = $1`, from)
	if err != nil {
		return err
	}
	for _, c := range set {
		name, value, _ := strings.Cut(c, "=")
		if slices.Contains(swapSettings, name) {
			continue
		}
		// In force for this one transaction only.
		sql := "SELECT pg_catalog.set_config(" + quoteLiteral(name) + ", " + quoteLiteral(value) + ", true);\n" +
			"ALTER DATABASE " + ident(to) + " SET " + settingName(name) + " FROM CURRENT"
		if err := s.force(ctx, sql); err != nil {
			return fmt.Errorf("copy the setting %s: %w", name, err)
		}
	}
	return nil
}

// settingName quotes a setting's name, which has a dot in an extension's.
func settingName(name string) string {
	parts := strings.Split(name, ".")
	return pgx.Identifier(parts).Sanitize()
}

// counts reads rows of a name and its number.
func counts[N int | int64](ctx context.Context, pg *pgx.Conn, sql string) (map[string]N, error) {
	rows, err := pg.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	out := map[string]N{}
	var name string
	var n N
	_, err = pgx.ForEachRow(rows, []any{&name, &n}, func() error {
		out[name] = n
		return nil
	})
	return out, err
}

func ident(name string) string { return pgx.Identifier{name}.Sanitize() }

// sharedSettings stand over a database's own settings, which the project it
// belongs to can change: with another search_path the superuser would call
// that project's functions, and with a library that isn't there nobody gets
// in. A lock a project holds is not waited for long.
var sharedSettings = map[string]string{
	"search_path":                         "pg_catalog",
	"role":                                "none",
	"client_encoding":                     "UTF8",
	"standard_conforming_strings":         "on",
	"default_transaction_read_only":       "off",
	"row_security":                        "off",
	"local_preload_libraries":             "",
	"idle_session_timeout":                "0",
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

// removedLogins are the logins Share made that plan leaves out.
func removedLogins(ctx context.Context, pg *pgx.Conn, plan []data.SharedDatabase) ([]string, error) {
	have, err := names(ctx, pg, "SELECT rolname::text FROM pg_roles WHERE shobj_description(oid, 'pg_authid') = $1 ORDER BY 1", sharedMark)
	return slices.DeleteFunc(have, func(login string) bool {
		return slices.ContainsFunc(plan, func(d data.SharedDatabase) bool {
			return slices.ContainsFunc(d.Logins, func(l data.SharedLogin) bool { return l.User == login })
		})
	}), err
}

// stopLogin keeps a login from connecting, and from what its groups may do.
func (s *shareServer) stopLogin(ctx context.Context, login string) error {
	groups, err := names(ctx, s.pg, "SELECT DISTINCT g.rolname::text FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid JOIN pg_roles l ON l.oid = m.member WHERE l.rolname = $1", login)
	if err != nil {
		return err
	}
	sql := "ALTER ROLE " + ident(login) + " NOLOGIN"
	for _, group := range groups {
		sql += ";\nREVOKE " + ident(group) + " FROM " + ident(login)
	}
	return s.force(ctx, sql)
}

// endSessions ends what sessions gone has, those of logins that are no more,
// and, when there are any gone, those that are still starting: one can stay
// in that state, without a name, for as long as it likes
// (post_auth_delay), and holds a lock on its database meanwhile.
func endSessions(ctx context.Context, pg *pgx.Conn, gone []string) error {
	_, err := pg.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM (
	SELECT a.pid FROM pg_stat_activity a LEFT JOIN pg_roles r ON r.oid = a.usesysid
	WHERE a.usesysid IS NOT NULL AND (r.oid IS NULL OR r.rolname = ANY($1::text[]))
	UNION
	SELECT l.pid FROM pg_locks l
	WHERE cardinality($1::text[]) > 0 AND l.locktype = 'object' AND l.classid = 'pg_database'::regclass
		AND NOT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.pid = l.pid AND a.usesysid IS NOT NULL)
) ended`, slices.Concat([]string{}, gone))
	return err
}

// closeToOthers keeps logins out of the databases that are the server's
// own: Postgres lets everyone into a new database.
func closeToOthers(ctx context.Context, pg *pgx.Conn, plan []data.SharedDatabase) error {
	open, err := names(ctx, pg, `SELECT datname::text FROM pg_database d
WHERE EXISTS (SELECT 1 FROM aclexplode(coalesce(datacl, acldefault('d', datdba))) a WHERE a.grantee = 0) ORDER BY 1`)
	errs := []error{err}
	for _, name := range open {
		if slices.ContainsFunc(plan, func(d data.SharedDatabase) bool { return d.Name == name }) {
			continue
		}
		_, err := pg.Exec(ctx, "REVOKE ALL ON DATABASE "+ident(name)+" FROM PUBLIC")
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (e *Engine) shareDatabase(ctx context.Context, server *shareServer, t data.Target, owner data.Credentials, d data.SharedDatabase, gone []string) error {
	roles := sharedRoles(d.Name)
	db, ownerRole, write, read := ident(d.Name), ident(roles[data.SharedOwner]), ident(roles[data.SharedWrite]), ident(roles[data.SharedRead])
	for _, role := range roles {
		if err := server.makeRole(ctx, role, " NOLOGIN"); err != nil {
			return err
		}
	}
	made, err := server.inServer(ctx, d.Name)
	if err != nil {
		return err
	}
	if !made {
		if err := server.force(ctx, "CREATE DATABASE "+db+" OWNER "+ownerRole); err != nil {
			return err
		}
	}
	for _, sql := range []string{
		"ALTER DATABASE " + db + " OWNER TO " + ownerRole,
		// Its owner may have closed it, to Dock too.
		"ALTER DATABASE " + db + " WITH ALLOW_CONNECTIONS true IS_TEMPLATE false CONNECTION LIMIT -1",
		"GRANT " + read + " TO " + write,
	} {
		if err := server.force(ctx, sql); err != nil {
			return err
		}
	}
	if err := server.forgetOwnersSettings(ctx, d); err != nil {
		return err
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
	if !made {
		for _, ext := range d.Extensions {
			if _, err := pg.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS "+ident(ext)+" SCHEMA public"); err != nil {
				// Only a new database gets them: once a project can make
				// things in one, no superuser runs their scripts there.
				_ = pg.Close(context.Background())
				return errors.Join(err, server.force(context.WithoutCancel(ctx), "DROP DATABASE "+db))
			}
		}
	}
	for _, login := range gone {
		// It drops the login's grants on every database, others' too.
		if err := server.forceOn(ctx, pg, "REASSIGN OWNED BY "+ident(login)+" TO "+ownerRole+";\nDROP OWNED BY "+ident(login)); err != nil {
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
		if err := server.shareLogin(ctx, d.Name, l, roles); err != nil {
			return fmt.Errorf("login %s: %w", l.User, err)
		}
	}
	return nil
}

// forgetOwnersSettings drops the settings of a database that keep logins
// out, unless they are its present owner's: its last one may have left them.
func (s *shareServer) forgetOwnersSettings(ctx context.Context, d data.SharedDatabase) error {
	if i := slices.IndexFunc(d.Logins, func(l data.SharedLogin) bool { return l.Access == data.SharedOwner }); i >= 0 {
		have, err := names(ctx, s.pg, "SELECT rolname::text FROM pg_roles WHERE rolname = $1", d.Logins[i].User)
		if err != nil || len(have) > 0 {
			return err
		}
	}
	set, err := names(ctx, s.pg, `SELECT split_part(c, '=', 1) FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase, unnest(s.setconfig) c
WHERE s.setrole = 0 AND d.datname = $1 AND split_part(c, '=', 1) = ANY($2)`, d.Name, []string{"local_preload_libraries", "transaction_timeout", "statement_timeout", "idle_session_timeout"})
	if err != nil {
		return err
	}
	for _, name := range set {
		if err := s.force(ctx, "ALTER DATABASE "+ident(d.Name)+" RESET "+ident(name)); err != nil {
			return err
		}
	}
	return nil
}

// closeToOutsiders leaves a database to the logins of its plan: whoever
// owned it could let any other login of the server in. It ends the
// sessions such a login has.
func closeToOutsiders(ctx context.Context, server *shareServer, d data.SharedDatabase, ownerRole, read string) error {
	granted, err := names(ctx, server.pg, `SELECT DISTINCT r.rolname::text FROM pg_database d, aclexplode(d.datacl) a JOIN pg_roles r ON r.oid = a.grantee
WHERE d.datname = $1 AND a.grantee <> d.datdba`, d.Name)
	if err != nil {
		return err
	}
	db := ident(d.Name)
	sql := "REVOKE ALL ON DATABASE " + db + " FROM PUBLIC CASCADE;\n"
	for _, role := range granted {
		sql += "REVOKE ALL ON DATABASE " + db + " FROM " + ident(role) + " CASCADE;\n"
	}
	if err := server.force(ctx, sql+"GRANT ALL ON DATABASE "+db+" TO "+ownerRole+";\nGRANT CONNECT ON DATABASE "+db+" TO "+read); err != nil {
		return err
	}
	logins := make([]string, len(d.Logins))
	for i, l := range d.Logins {
		logins[i] = l.User
	}
	_, err = server.pg.Exec(ctx, `SELECT pg_terminate_backend(a.pid) FROM pg_stat_activity a JOIN pg_roles r ON r.oid = a.usesysid
WHERE a.datname = $1 AND r.rolname <> ALL($2::text[]) AND shobj_description(r.oid, 'pg_authid') = $3`, d.Name, logins, sharedMark)
	return err
}

func sharedRoles(database string) map[data.SharedAccess]string {
	return map[data.SharedAccess]string{
		data.SharedOwner: data.SharedOwnerRole(database), data.SharedWrite: database + "_write", data.SharedRead: database + "_read",
	}
}

func (s *shareServer) makeRole(ctx context.Context, role, with string) error {
	have, err := names(ctx, s.pg, "SELECT rolname::text FROM pg_roles WHERE rolname = $1", role)
	if err != nil {
		return err
	}
	verb := "ALTER"
	if len(have) == 0 {
		verb = "CREATE"
	}
	return s.force(ctx, verb+" ROLE "+ident(role)+" WITH"+with+plainRole)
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

func (s *shareServer) shareLogin(ctx context.Context, database string, l data.SharedLogin, roles map[data.SharedAccess]string) error {
	with := " LOGIN CONNECTION LIMIT " + strconv.Itoa(l.Limit)
	if l.Password != "" {
		verifier, err := scramVerifier(l.Password)
		if err != nil {
			return err
		}
		with += " PASSWORD " + quoteLiteral(verifier)
	}
	login := ident(l.User)
	if err := s.makeRole(ctx, l.User, with); err != nil {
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
	return s.force(ctx, sql+
		"GRANT "+ident(roles[l.Access])+" TO "+login+";\n"+
		"ALTER ROLE "+login+" IN DATABASE "+ident(database)+" "+as+";\n"+
		"ALTER ROLE "+login+" SET default_transaction_read_only = "+readOnly)
}
