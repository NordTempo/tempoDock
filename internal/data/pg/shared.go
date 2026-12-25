package pg

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/sorted"
)

// sharedMark is the comment on the logins Share made, by which it finds
// the ones to remove.
const sharedMark = "dock connection"

// leftMark is the comment on a role that is of no use any more and that
// something a project made still names (dropRole).
const leftMark = "dock left"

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
	// What nobody uses comes last: a restore can leave much to do there.
	plan = slices.Clone(plan)
	sorted.StableBy(plan, func(a, b data.SharedDatabase) int { return cmp.Compare(min(len(b.Logins), 1), min(len(a.Logins), 1)) })
	var ready []string
	for _, d := range plan {
		e.bound(ctx, pg)
		err := e.shareDatabase(ctx, server, t, owner, d)
		fail(d.Name, "", err)
		if err == nil {
			ready = append(ready, d.Name)
		}
	}
	// No login waits for what is left of others. Each time another
	// database is first, so one with much in it doesn't keep the rest.
	mathrand.Shuffle(len(ready), func(i, j int) { ready[i], ready[j] = ready[j], ready[i] })
	until := time.Now().Add(clearTime)
	for _, name := range ready {
		if err := e.clearLogins(ctx, server, t, owner, name, gone, until); err != nil {
			fail("", "clear away the logins that are gone from "+name+": ", err)
		}
	}
	e.bound(ctx, pg)
	settled := len(errs) == 0
	for _, login := range gone {
		left := ""
		if settled {
			left = leftName()
		}
		fail("", "remove the login "+login+", which no longer works: ", server.dropRole(ctx, login, left))
	}
	left, err := names(ctx, pg, "SELECT rolname::text FROM pg_roles WHERE shobj_description(oid, 'pg_authid') = $1", leftMark)
	fail("", "list the roles that are of no use: ", err)
	for _, role := range left {
		fail("", "remove the role "+role+": ", server.dropRole(ctx, role, ""))
	}
	fail("", "end the sessions of the logins that were removed: ", endSessions(ctx, pg, gone))
	return errors.Join(errs...)
}

// clearTime is how long one Share goes on to the next login to clear away
// what it left. The rest waits for the next time.
var clearTime = 20 * time.Second

var errClearLater = errors.New("it takes longer, and goes on the next time")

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
	if err := s.standOver(ctx, owner); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

// standOver keeps a database's transaction_timeout from ending what the
// superuser does in it. It is new in Postgres 17, so no session can ask
// for it before it knows the server; a role's own setting wins too.
func (s *shareServer) standOver(ctx context.Context, owner data.Credentials) error {
	todo, err := names(ctx, s.pg, `SELECT name FROM pg_settings WHERE name = 'transaction_timeout' AND NOT EXISTS (
	SELECT 1 FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole WHERE r.rolname = $1 AND s.setdatabase = 0 AND 'transaction_timeout=0' = ANY(s.setconfig))`, owner.User)
	if err != nil || len(todo) == 0 {
		return err
	}
	return simpleExec(ctx, s.pg, "ALTER ROLE "+ident(owner.User)+" SET transaction_timeout = 0")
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
		if err == nil || ctx.Err() != nil || hasCode(err, dependedOn) || hasCode(err, canceled) {
			return err
		}
	}
	return err
}

// Postgres's codes for a role that something still names, and for a
// statement that took longer than it may.
const dependedOn, canceled = "2BP01", "57014"

func hasCode(err error, code string) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == code
}

// dropRole drops a role that nobody needs. Any project can grant it
// something, in a way that keeps Postgres from dropping it: then it stays,
// as one that can do nothing and with the name left, for Share to try
// again. Without a left it stays as it is.
func (s *shareServer) dropRole(ctx context.Context, role, left string) error {
	err := s.force(ctx, "DROP ROLE "+ident(role))
	if !hasCode(err, dependedOn) {
		return err
	}
	if left == "" {
		return nil
	}
	if err := s.stopLogin(ctx, role); err != nil {
		return err
	}
	r := ident(role)
	return s.force(ctx, "ALTER ROLE "+r+" RESET ALL;\nCOMMENT ON ROLE "+r+" IS "+quoteLiteral(leftMark)+";\nALTER ROLE "+r+" RENAME TO "+ident(left))
}

// leftName is a new name for a role that dropRole leaves, or for the
// database whose roles they were.
func leftName() string { return "dock-left-" + strings.ToLower(rand.Text()[:16]) }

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
	if err := server.dropDatabase(ctx, database); err != nil {
		return err
	}
	left := sharedRoles(leftName())
	for access, role := range sharedRoles(database) {
		have, err := names(ctx, server.pg, "SELECT rolname::text FROM pg_roles WHERE rolname = $1", role)
		if err != nil {
			return err
		}
		if len(have) == 0 {
			continue
		}
		if err := server.force(ctx, "DROP OWNED BY "+ident(role)); err != nil {
			return err
		}
		if err := server.dropRole(ctx, role, left[access]); err != nil {
			return err
		}
	}
	return nil
}

// dropDatabase deletes a database if the server has it.
func (s *shareServer) dropDatabase(ctx context.Context, database string) error {
	have, err := s.inServer(ctx, database)
	if errors.Is(err, errHalfDropped) {
		err = nil
	} else if have && err == nil {
		err = s.force(ctx, "ALTER DATABASE "+ident(database)+" WITH IS_TEMPLATE false")
	}
	if err != nil || !have {
		return err
	}
	return s.force(ctx, "DROP DATABASE "+ident(database)+" WITH (FORCE)")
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

// shareDatabase makes one database and its logins what the plan says.
func (e *Engine) shareDatabase(ctx context.Context, server *shareServer, t data.Target, owner data.Credentials, d data.SharedDatabase) error {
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
		// Only a new database gets them: once a project can make things
		// in one, no superuser runs their scripts there.
		if err := createExtensions(ctx, pg, d.Extensions); err != nil {
			_ = pg.Close(context.Background())
			return errors.Join(err, server.force(context.WithoutCancel(ctx), "DROP DATABASE "+db))
		}
	}
	if err := server.adopt(ctx, pg, d.Name); err != nil {
		return err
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

// clearLogins gives what the logins gone have in a database to its owner
// role, and takes their grants.
func (e *Engine) clearLogins(ctx context.Context, server *shareServer, t data.Target, owner data.Credentials, database string, gone []string, until time.Time) error {
	t.Database = database
	pg, err := e.sharedConn(ctx, t, owner)
	if err != nil {
		return err
	}
	defer func() { _ = pg.Close(context.Background()) }()
	// What a restore replaced still names the roles of the database it was.
	dead, err := names(ctx, pg, `SELECT DISTINCT r.rolname::text FROM pg_shdepend s JOIN pg_roles r ON r.oid = s.refobjid JOIN pg_database d ON d.oid = s.dbid
WHERE d.datname = current_database() AND s.refclassid = 'pg_authid'::regclass AND shobj_description(d.oid, 'pg_database') = $1 AND shobj_description(r.oid, 'pg_authid') = $2`, keptMark, leftMark)
	errs := []error{err}
	for _, login := range slices.Concat(gone, dead) {
		if time.Now().After(until) {
			return errors.Join(append(errs, errClearLater)...)
		}
		if err := server.handOver(ctx, pg, login, data.SharedOwnerRole(database)); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", login, err))
		}
	}
	return errors.Join(errs...)
}

// largeObjects gives a role's large objects in pg's database to another one
// and, with grants, takes what the role may do with others'. It does some
// at a time: there can be more than one statement gets done in its time,
// and what it did stays, so a slow server gets there too.
func (s *shareServer) largeObjects(ctx context.Context, pg *pgx.Conn, from, to string, grants bool) error {
	kinds := "'o'"
	if grants {
		kinds = "'o', 'a'"
	}
	return s.forceOn(ctx, pg, `DO $dock$
DECLARE d record; n int := 0;
BEGIN
	FOR d IN SELECT s.objid, s.deptype FROM pg_shdepend s JOIN pg_roles r ON r.oid = s.refobjid
		WHERE s.refclassid = 'pg_authid'::regclass AND r.rolname = `+quoteLiteral(from)+` AND s.classid = 'pg_largeobject'::regclass
			AND s.dbid = (SELECT oid FROM pg_database WHERE datname = current_database()) AND s.deptype IN (`+kinds+`) LOOP
		IF d.deptype = 'o' THEN
			EXECUTE format('ALTER LARGE OBJECT %s OWNER TO %I', d.objid, `+quoteLiteral(to)+`);
		ELSE
			EXECUTE format('REVOKE ALL ON LARGE OBJECT %s FROM %I CASCADE', d.objid, `+quoteLiteral(from)+`);
		END IF;
		n := n + 1;
		IF n % 250 = 0 THEN COMMIT; END IF;
	END LOOP;
END $dock$`)
}

// handOver gives what a role has in pg's database to another one, and takes
// its grants, those on other projects' databases too.
func (s *shareServer) handOver(ctx context.Context, pg *pgx.Conn, from, to string) error {
	if err := s.largeObjects(ctx, pg, from, to, true); err != nil {
		return err
	}
	return s.forceOn(ctx, pg, "REASSIGN OWNED BY "+ident(from)+" TO "+ident(to)+";\nDROP OWNED BY "+ident(from))
}

// forgetOwnersSettings drops the settings of a database that keep logins
// out or from writing, unless they are its present owner's: its last one may
// have left them.
func (s *shareServer) forgetOwnersSettings(ctx context.Context, d data.SharedDatabase) error {
	if i := slices.IndexFunc(d.Logins, func(l data.SharedLogin) bool { return l.Access == data.SharedOwner }); i >= 0 {
		have, err := names(ctx, s.pg, "SELECT rolname::text FROM pg_roles WHERE rolname = $1", d.Logins[i].User)
		if err != nil || len(have) > 0 {
			return err
		}
	}
	set, err := names(ctx, s.pg, `SELECT split_part(c, '=', 1) FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase, unnest(s.setconfig) c
WHERE s.setrole = 0 AND d.datname = $1 AND split_part(c, '=', 1) = ANY($2)`, d.Name, []string{"local_preload_libraries", "transaction_timeout", "statement_timeout", "idle_session_timeout", "default_transaction_read_only"})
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
	sql, err := server.closeSQL(ctx, d.Name)
	if err != nil {
		return err
	}
	db := ident(d.Name)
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

// closeSQL takes a database from everyone but its owner, whoever let them
// in. Postgres takes back only what the owner granted, and what others then
// passed on, but not from a member of the owner role: that one always may
// pass on. So the members leave the role meanwhile, and each one who passed
// something on takes that back itself.
func (s *shareServer) closeSQL(ctx context.Context, database string) (string, error) {
	const from = " FROM pg_database d, aclexplode(d.datacl) a LEFT JOIN pg_roles r ON r.oid = "
	granted, err := names(ctx, s.pg, "SELECT DISTINCT coalesce(quote_ident(r.rolname), 'PUBLIC')"+from+"a.grantee WHERE d.datname = $1", database)
	if err != nil {
		return "", err
	}
	passers, err := names(ctx, s.pg, "SELECT DISTINCT quote_ident(r.rolname)"+from+"a.grantor WHERE d.datname = $1 AND a.grantor <> d.datdba", database)
	if err != nil {
		return "", err
	}
	owner, err := names(ctx, s.pg, "SELECT quote_ident(r.rolname) FROM pg_database d JOIN pg_roles r ON r.oid = d.datdba WHERE d.datname = $1", database)
	if err != nil || len(owner) == 0 {
		return "", err
	}
	all := " ALL ON DATABASE " + ident(database)
	revoke := func(from []string) (sql string) {
		for _, role := range from {
			sql += "REVOKE" + all + " FROM " + role + " CASCADE;\n"
		}
		return sql
	}
	others := slices.DeleteFunc(slices.Clone(granted), func(role string) bool { return role == owner[0] })
	if len(passers) == 0 {
		return revoke(append(others, "PUBLIC")), nil
	}
	members, err := names(ctx, s.pg, "SELECT DISTINCT quote_ident(r.rolname) FROM pg_auth_members m JOIN pg_database d ON d.datdba = m.roleid JOIN pg_roles r ON r.oid = m.member WHERE d.datname = $1", database)
	if err != nil {
		return "", err
	}
	var sql, back string
	for _, member := range members {
		sql += "REVOKE " + owner[0] + " FROM " + member + ";\n"
		back += "GRANT " + owner[0] + " TO " + member + ";\n"
	}
	for _, role := range passers {
		sql += "GRANT" + all + " TO " + role + " WITH GRANT OPTION;\n"
	}
	for _, role := range passers {
		sql += "SET ROLE " + role + ";\n" + revoke(granted)
	}
	return sql + "SET ROLE none;\n" + revoke(slices.Concat(others, passers, []string{"PUBLIC"})) + back, nil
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
	return s.force(ctx, verb+" ROLE "+ident(role)+" WITH"+with+plainRole+";\nCOMMENT ON ROLE "+ident(role)+" IS NULL")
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
	// Who only reads makes nothing: a large object is anybody's to make.
	const making = "EXECUTE ON FUNCTION lo_create(oid), lo_creat(integer), lo_from_bytea(oid, bytea) "
	sql += "REVOKE " + making + "FROM PUBLIC;\nGRANT " + making + "TO " + owner + ", " + write + ";\n"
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
