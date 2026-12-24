package pg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/NordTempo/tempoDock/internal/data"
)

// keptMark is the comment on a database that another one took the place of.
const keptMark = "dock: replaced by a restore"

// restoringName is the database a restore of another one fills.
func restoringName(database string) string {
	return fmt.Sprintf("%.50s%s", database, data.RestoringSuffix)
}

// BeginRestore implements data.Sharer.
func (e *Engine) BeginRestore(ctx context.Context, t data.Target, owner data.Credentials, database data.SharedDatabase) (into, role string, err error) {
	server, err := e.shareServer(ctx, t, owner)
	if err != nil {
		return "", "", err
	}
	defer server.close()
	if err := server.dropLeftovers(ctx); err != nil {
		return "", "", err
	}
	into, role = restoringName(database.Name), data.SharedOwnerRole(database.Name)
	// Nobody opens it before it has its extensions: no superuser runs
	// their scripts where a project can make things.
	for _, sql := range []string{
		"CREATE DATABASE " + ident(into) + " ALLOW_CONNECTIONS false",
		"REVOKE ALL ON DATABASE " + ident(into) + " FROM PUBLIC",
		"ALTER DATABASE " + ident(into) + " WITH ALLOW_CONNECTIONS true",
	} {
		if err := server.force(ctx, sql); err != nil {
			return "", "", err
		}
	}
	t.Database = into
	pg, err := e.sharedConn(ctx, t, owner)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = pg.Close(context.Background()) }()
	if err := createExtensions(ctx, pg, database.Extensions); err != nil {
		return "", "", err
	}
	return into, role, server.force(ctx, "ALTER DATABASE "+ident(into)+" OWNER TO "+ident(role))
}

func createExtensions(ctx context.Context, pg *pgx.Conn, extensions []string) error {
	for _, ext := range extensions {
		if _, err := pg.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS "+ident(ext)+" SCHEMA public"); err != nil {
			return err
		}
	}
	return nil
}

// FinishRestore implements data.Sharer. The restored database belongs to
// the roles of the one it replaces from the start, which its policies and
// grants name. The one it replaces gets roles of its own: at once for the
// database, and with adopt for what is in it.
func (e *Engine) FinishRestore(ctx context.Context, t data.Target, owner data.Credentials, database, kept string) error {
	server, err := e.shareServer(ctx, t, owner)
	if err != nil {
		return err
	}
	defer server.close()
	into := restoringName(database)
	if err := server.copySettings(ctx, database, into); err != nil {
		return err
	}
	var sql string
	for _, role := range sharedRoles(kept) {
		sql += "CREATE ROLE " + ident(role) + " WITH NOLOGIN" + plainRole + ";\n"
	}
	closed, err := server.closeSQL(ctx, database)
	if err != nil {
		return err
	}
	sql += closed + "ALTER DATABASE " + ident(database) + " OWNER TO " + ident(data.SharedOwnerRole(kept)) + ";\n" +
		"ALTER DATABASE " + ident(database) + " RENAME TO " + ident(kept) + ";\n" +
		"ALTER DATABASE " + ident(into) + " RENAME TO " + ident(database) + ";\n" +
		"GRANT CONNECT ON DATABASE " + ident(database) + " TO " + ident(sharedRoles(database)[data.SharedRead]) + ";\n" +
		"COMMENT ON DATABASE " + ident(kept) + " IS " + quoteLiteral(keptMark) + ";\n" +
		"ALTER DATABASE " + ident(kept) + " WITH ALLOW_CONNECTIONS true;\n" +
		"ALTER DATABASE " + ident(database) + " WITH ALLOW_CONNECTIONS true"
	both := []string{database, into}
	opened := func(yes bool) error {
		var errs []error
		for _, name := range both {
			errs = append(errs, server.force(context.WithoutCancel(ctx), "ALTER DATABASE "+ident(name)+" WITH ALLOW_CONNECTIONS "+strconv.FormatBool(yes)))
		}
		return errors.Join(errs...)
	}
	if err = opened(false); err == nil {
		err = emptyOut(ctx, server.pg, both)
	}
	if err == nil {
		err = server.force(ctx, sql)
	}
	if err != nil {
		return errors.Join(err, opened(true))
	}
	return nil
}

// SettleRestores implements data.Sharer.
func (e *Engine) SettleRestores(ctx context.Context, t data.Target, owner data.Credentials) ([]string, error) {
	server, err := e.shareServer(ctx, t, owner)
	if err != nil {
		return nil, err
	}
	defer server.close()
	kept, err := names(ctx, server.pg, "SELECT datname::text FROM pg_database WHERE shobj_description(oid, 'pg_database') = $1 ORDER BY 1", keptMark)
	if err == nil {
		err = server.dropLeftovers(ctx)
	}
	return kept, errors.Join(err, server.dropHelpers(ctx, t, owner))
}

// dropLeftovers deletes the databases that restores didn't finish.
func (s *shareServer) dropLeftovers(ctx context.Context) error {
	left, err := names(ctx, s.pg, "SELECT datname::text FROM pg_database WHERE right(datname, length($1)) = $1", data.RestoringSuffix)
	if err != nil {
		return err
	}
	for _, name := range left {
		if err := s.dropDatabase(ctx, name); err != nil {
			return err
		}
	}
	return nil
}

// dropHelpers drops the roles a restore made for itself (data.RestoreMark),
// with what the backup and other projects grant them. What fails in one
// project's database keeps none of them.
func (s *shareServer) dropHelpers(ctx context.Context, t data.Target, owner data.Credentials) error {
	roles, err := names(ctx, s.pg, "SELECT rolname::text FROM pg_roles WHERE shobj_description(oid, 'pg_authid') = $1", data.RestoreMark)
	if err != nil || len(roles) == 0 {
		return err
	}
	var errs []error
	for _, role := range roles {
		errs = append(errs, s.stopLogin(ctx, role))
	}
	errs = append(errs, endSessions(ctx, s.pg, roles))
	where, err := names(ctx, s.pg, `SELECT DISTINCT d.datname::text FROM pg_shdepend s JOIN pg_database d ON d.oid = s.dbid JOIN pg_roles r ON r.oid = s.refobjid
WHERE s.refclassid = 'pg_authid'::regclass AND r.rolname = ANY($1)`, roles)
	errs = append(errs, err)
	for _, database := range where {
		if err := s.clear(ctx, t, owner, database, roles); err != nil {
			errs = append(errs, &data.SharedDatabaseError{Database: database, Err: fmt.Errorf("take what restores left to %s: %w", strings.Join(roles, ", "), err)})
		}
	}
	if ctx.Err() == nil {
		for _, role := range roles {
			errs = append(errs, s.dropRole(ctx, role, leftName()))
		}
	}
	return errors.Join(errs...)
}

// clear gives what roles have in a database to its owner, and takes their
// grants.
func (s *shareServer) clear(ctx context.Context, t data.Target, owner data.Credentials, database string, roles []string) error {
	// Its owner may have closed it, to Dock too.
	if err := s.force(ctx, "ALTER DATABASE "+ident(database)+" WITH ALLOW_CONNECTIONS true"); err != nil {
		return err
	}
	to, err := names(ctx, s.pg, "SELECT pg_get_userbyid(datdba)::text FROM pg_database WHERE datname = $1", database)
	if err != nil || len(to) == 0 {
		return err
	}
	t.Database = database
	pg, err := s.e.sharedConn(ctx, t, owner)
	if err != nil {
		return err
	}
	defer func() { _ = pg.Close(context.Background()) }()
	for _, role := range roles {
		err = errors.Join(err, s.handOver(ctx, pg, role, to[0]))
	}
	return err
}

// adopt makes a database whose name another one has now (FinishRestore)
// its own roles': what is in it belonged to those of its old name, and its
// policies name them. The old ones' defaults for what they make next stay
// theirs; they make nothing there any more.
func (s *shareServer) adopt(ctx context.Context, pg *pgx.Conn, database string) error {
	own := sharedRoles(database)
	suffix := data.SharedOwnerRole("")
	owners, err := names(ctx, pg, `SELECT DISTINCT r.rolname::text FROM pg_shdepend s JOIN pg_roles r ON r.oid = s.refobjid
WHERE s.refclassid = 'pg_authid'::regclass AND s.deptype = 'o' AND s.classid <> 'pg_default_acl'::regclass AND s.dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
	AND r.rolname <> $1 AND right(r.rolname, length($2)) = $2 AND EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, own[data.SharedOwner], suffix)
	if err != nil {
		return err
	}
	for _, old := range owners {
		mine := map[string]string{}
		if err := s.largeObjects(ctx, pg, old, own[data.SharedOwner], false); err != nil {
			return fmt.Errorf("give %s the large objects of %s in it: %w", database, old, err)
		}
		for access, role := range sharedRoles(strings.TrimSuffix(old, suffix)) {
			mine[role] = own[access]
		}
		sql, err := policiesSQL(ctx, pg, mine)
		if err != nil {
			return err
		}
		// REASSIGN OWNED takes the databases of a role along, too.
		theirs, err := names(ctx, pg, "SELECT datname::text FROM pg_database d JOIN pg_roles r ON r.oid = d.datdba WHERE r.rolname = $1", old)
		if err != nil {
			return err
		}
		sql += "REASSIGN OWNED BY " + ident(old) + " TO " + ident(own[data.SharedOwner])
		for _, name := range theirs {
			sql += ";\nALTER DATABASE " + ident(name) + " OWNER TO " + ident(old)
		}
		if err := s.forceOn(ctx, pg, sql); err != nil {
			return fmt.Errorf("give %s what belongs to %s in it: %w", database, old, err)
		}
	}
	return nil
}

// policiesSQL gives the policies in pg's database that are for a role in
// mine to the one that is there for it.
func policiesSQL(ctx context.Context, pg *pgx.Conn, mine map[string]string) (string, error) {
	rows, err := pg.Query(ctx, `SELECT format('%I ON %I.%I', p.polname, n.nspname, c.relname), array_agg(r.rolname::text)
FROM pg_policy p JOIN pg_class c ON c.oid = p.polrelid JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_roles r ON r.oid = ANY(p.polroles)
GROUP BY 1`)
	if err != nil {
		return "", err
	}
	var sql, policy string
	var roles []string
	_, err = pgx.ForEachRow(rows, []any{&policy, &roles}, func() error {
		if !slices.ContainsFunc(roles, func(r string) bool { return mine[r] != "" }) {
			return nil
		}
		to := make([]string, len(roles))
		for i, r := range roles {
			if own := mine[r]; own != "" {
				r = own
			}
			to[i] = ident(r)
		}
		sql += "ALTER POLICY " + policy + " TO " + strings.Join(to, ", ") + ";\n"
		return nil
	})
	return sql, err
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

// leftSettings are a database's settings that a restored one doesn't get:
// they could keep the superuser out of it, or name what isn't there.
var leftSettings = []string{"role", "session_authorization", "local_preload_libraries", "session_preload_libraries", "temp_tablespaces"}

// copySettings gives database to the settings that database from has, for
// all and for single logins.
func (s *shareServer) copySettings(ctx context.Context, from, to string) error {
	set, err := databaseSettings(ctx, s.pg, from)
	if err != nil {
		return err
	}
	for _, c := range set {
		// An owner's login works as the owner role (Share).
		asOwner := c.login != "" && c.Name == "role" && c.Value == data.SharedOwnerRole(from)
		if slices.Contains(leftSettings, c.Name) && !asOwner {
			continue
		}
		alter := "ALTER DATABASE " + ident(to)
		if c.login != "" {
			alter = "ALTER ROLE " + ident(c.login) + " IN DATABASE " + ident(to)
		}
		if err := s.force(ctx, settingSQL(alter, c.Setting)); err != nil {
			return fmt.Errorf("copy the setting %s: %w", c.Name, err)
		}
	}
	return nil
}

// databaseSetting is a setting of a database, for all or for one login.
type databaseSetting struct {
	login string
	data.Setting
}

func databaseSettings(ctx context.Context, pg *pgx.Conn, database string) ([]databaseSetting, error) {
	rows, err := pg.Query(ctx, `SELECT coalesce(r.rolname::text, ''), split_part(c, '=', 1), substr(c, strpos(c, '=') + 1) FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase
LEFT JOIN pg_roles r ON r.oid = s.setrole, unnest(s.setconfig) c WHERE d.datname = $1 AND (s.setrole = 0 OR r.oid IS NOT NULL)`, database)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (s databaseSetting, err error) {
		return s, row.Scan(&s.login, &s.Name, &s.Value)
	})
}

// settingSQL sets s with alter, such as ALTER DATABASE "docs".
func settingSQL(alter string, s data.Setting) string {
	alter += " SET " + settingName(s.Name)
	if s.Name == "search_path" {
		// A list: as one literal it would be one name.
		return "SELECT pg_catalog.set_config('search_path', " + quoteLiteral(s.Value) + ", true);\n" + alter + " FROM CURRENT"
	}
	return alter + " TO " + quoteLiteral(s.Value)
}

// settingName quotes a setting's name, which has a dot in an extension's.
func settingName(name string) string {
	return pgx.Identifier(strings.Split(name, ".")).Sanitize()
}
