package pg

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/data/conncache"
)

const scramIterations = 4096

type existingRole struct {
	Privileged bool

	MemberOf []string
}

type roleSpec struct {
	name     data.Role
	verifier string

	settings [][2]string
}

// Setup creates or rotates Dock's roles as the owner and grants them their
// privileges:
//
//   - dock_reader: LOGIN, default_transaction_read_only on,
//     statement_timeout capped at the longest read; SELECT on the
//     relations and sequences of every user schema.
//
//   - dock_writer: LOGIN, statement and idle-in-transaction timeouts of a
//     commit; SELECT, INSERT, UPDATE and DELETE on the relations of every
//     user schema and USAGE on their sequences (DML, no DDL).
//
//   - dock_reader_masked (with t.ReaderMasked set): LOGIN, read-only like
//     dock_reader; SyncGrants grants its columns.
//
//   - dock_monitor (with t.Monitor set), after the transaction and best
//     effort: LOGIN, read-only, a member of pg_monitor only, no table
//     privileges (ensureMonitor). It reads statistics for insights.
//
// With a superuser owner, the errors of the first three stay out of the
// server's log (quietSQL). They are members of no role: predefined roles
// such as pg_read_all_data would also open the system catalogs (password
// hashes in pg_authid, user mapping options, large objects), which Dock's
// roles must never read. All are stripped of superuser, createdb, createrole,
// replication and bypassrls, so row-level security applies to them.
// Passwords are sent as SCRAM-SHA-256 verifiers, so the plain text never
// reaches the server or its logs. Everything runs in one transaction;
// re-running it is safe. Setup then drops the service's cached
// connections and schema.
func (e *Engine) Setup(ctx context.Context, t data.Target, owner, reader, writer data.Credentials) (data.ServerInfo, error) {
	specs, err := roleSpecs(reader, writer, t.ReaderMasked)
	if err != nil {
		return data.ServerInfo{}, err
	}
	pg, info, err := e.ownerConn(ctx, t, owner)
	if err != nil {
		return info, err
	}
	defer func() { _ = pg.Close(context.Background()) }()

	existing, err := existingRoles(ctx, pg)
	if err != nil {
		return info, fmt.Errorf("read roles: %w", err)
	}
	schemas, err := userSchemas(ctx, pg)
	if err != nil {
		return info, fmt.Errorf("read schemas: %w", err)
	}
	stmts := append(setupSQL(specs, existing, t.Database), grantsSQL(schemas)...)
	for _, s := range specs {
		stmts = append(stmts, quietSQL(pg, s.name)...)
	}
	err = pgx.BeginFunc(ctx, pg, func(tx pgx.Tx) error {
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return info, fmt.Errorf("set up roles as %s (needs a superuser or CREATEROLE owner): %w", owner.User, err)
	}
	if t.Monitor.User != "" {

		_ = ensureMonitor(ctx, pg, data.RoleMonitor, t.Monitor.Password, t.Database)
	}
	e.Forget(t.ServiceID)
	return info, nil
}

func (e *Engine) ownerConn(ctx context.Context, t data.Target, owner data.Credentials) (*pgx.Conn, data.ServerInfo, error) {
	return e.ownerConnWith(ctx, t, owner, nil)
}

func (e *Engine) ownerConnWith(ctx context.Context, t data.Target, owner data.Credentials, settings map[string]string) (*pgx.Conn, data.ServerInfo, error) {
	if owner.User == "" || t.Dial == nil {
		return nil, data.ServerInfo{}, fmt.Errorf("%w: no owner credentials", data.ErrLoginFailed)
	}
	pg, err := e.connectWith(ctx, t, owner, settings)
	if err != nil {
		return nil, data.ServerInfo{}, loginError(ctx, err, data.ErrLoginFailed)
	}
	e.bound(ctx, pg)
	var num int
	if err := pg.QueryRow(ctx, "SELECT pg_catalog.current_setting('server_version_num')::pg_catalog.int4").Scan(&num); err != nil {
		_ = pg.Close(context.Background())
		return nil, data.ServerInfo{}, fmt.Errorf("%w: %w", data.ErrUnreachable, err)
	}
	info := serverInfo(pg, num)
	if num < data.MinPostgresVersion {
		_ = pg.Close(context.Background())
		return nil, info, unsupported(info)
	}
	return pg, info, nil
}

// SyncGrants brings the Dock roles' privileges in line with the schema and
// the sensitive columns, as the owner, in one transaction: it revokes any
// role membership they hold (setups before explicit grants made them
// members of pg_read_all_data and pg_write_all_data), grants dock_reader
// and dock_writer their privileges on every user schema (grantsSQL), and
// in every user schema revokes all of dock_reader_masked's table
// privileges (which also drops column grants), grants it USAGE, then
// SELECT on each relation's columns that aren't sensitive, nor computed
// next to a sensitive one. Relations another role creates later stay
// invisible to the roles until the next sync (the owner's get
// dock_reader's and dock_writer's grants through default privileges). The
// owner's fresh catalog replaces the cached one, so the returned hash
// matches what Schema reports. It also gives the three roles the log
// settings Setup does, and drops the service's cached connections.
func (e *Engine) SyncGrants(ctx context.Context, t data.Target, owner data.Credentials, sensitive []apitypes.DataColumnRef) (string, error) {
	pg, _, err := e.ownerConn(ctx, t, owner)
	if err != nil {
		return "", err
	}
	defer func() { _ = pg.Close(context.Background()) }()
	existing, err := existingRoles(ctx, pg)
	if err != nil {
		return "", fmt.Errorf("read roles: %w", err)
	}
	schemas, err := userSchemas(ctx, pg)
	if err != nil {
		return "", fmt.Errorf("read schemas: %w", err)
	}
	_, forgets := e.cached(t.ServiceID, whole)
	cat, err := readWhole(ctx, pg)
	if err != nil {
		return "", err
	}
	marks := cat.links.marks(sensitive)
	schema := markSensitive(cat, marks)
	var leaks map[relRef]bool
	if len(sensitive) > 0 {
		deps, err := viewDeps(ctx, pg)
		if err != nil {
			return "", fmt.Errorf("read views: %w", err)
		}
		leaks = leakingViews(deps, marks)
	}
	stmts := membershipSQL(existing)
	stmts = append(stmts, grantsSQL(schemas)...)
	stmts = append(stmts, maskedGrantsSQL(schemas, cat, marks, leaks)...)
	stmts = append(stmts, quietSQL(pg, data.RoleReader, data.RoleWriter, data.RoleReaderMasked)...)
	if err := simpleExec(ctx, pg, "BEGIN;\n"+strings.Join(stmts, ";\n")+";\nCOMMIT"); err != nil {
		return "", fmt.Errorf("grant %s, %s and %s their privileges as %s: %w", data.RoleReader, data.RoleWriter, data.RoleReaderMasked, owner.User, err)
	}
	// The roles' settings hold from a connection's start.
	e.conns.Drop(func(k conncache.Key) bool { return k.ID == t.ServiceID })
	e.keep(t.ServiceID, whole, cat, forgets)
	return data.GrantsHash(schema.Tables), nil
}

const userSchemasSQL = `SELECT nspname FROM pg_namespace
WHERE nspname NOT IN ('pg_catalog', 'information_schema') AND nspname !~ '^pg_(toast|temp_)'
ORDER BY 1`

func userSchemas(ctx context.Context, pg *pgx.Conn) ([]string, error) {
	rows, err := pg.Query(ctx, userSchemasSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func grantsSQL(schemas []string) []string {
	r := pgx.Identifier{string(data.RoleReader)}.Sanitize()
	w := pgx.Identifier{string(data.RoleWriter)}.Sanitize()
	out := make([]string, 0, 5*len(schemas)+5)
	for _, name := range schemas {
		s := pgx.Identifier{name}.Sanitize()
		out = append(out,
			"GRANT USAGE ON SCHEMA "+s+" TO "+r+", "+w,
			"GRANT SELECT ON ALL TABLES IN SCHEMA "+s+" TO "+r,
			"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA "+s+" TO "+w,
			"GRANT SELECT ON ALL SEQUENCES IN SCHEMA "+s+" TO "+r,
			"GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA "+s+" TO "+w)
	}
	return append(out,
		"ALTER DEFAULT PRIVILEGES GRANT USAGE ON SCHEMAS TO "+r+", "+w,
		"ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO "+r,
		"ALTER DEFAULT PRIVILEGES GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO "+w,
		"ALTER DEFAULT PRIVILEGES GRANT SELECT ON SEQUENCES TO "+r,
		"ALTER DEFAULT PRIVILEGES GRANT USAGE, SELECT ON SEQUENCES TO "+w)
}

func membershipSQL(existing map[string]existingRole) []string {
	var out []string
	for _, name := range []data.Role{data.RoleReader, data.RoleWriter, data.RoleReaderMasked} {
		for _, m := range existing[string(name)].MemberOf {
			out = append(out, "REVOKE "+pgx.Identifier{m}.Sanitize()+" FROM "+pgx.Identifier{string(name)}.Sanitize())
		}
	}
	return out
}

// quietSQL keeps the errors of roles, which quote rows and what was typed,
// out of the server's log; Query and Commit return them to who ran the SQL
// or made the change. A session that is ended is logged without its
// statement. Statements a server is set to log (log_statement) still are.
// Only a superuser may set it: for another owner there is nothing to run.
func quietSQL(owner *pgx.Conn, roles ...data.Role) []string {
	if owner.PgConn().ParameterStatus("is_superuser") != "on" {
		return nil
	}
	out := make([]string, 0, 2*len(roles))
	for _, role := range roles {
		alter := "ALTER ROLE " + ident(string(role)) + " SET "
		out = append(out, alter+"log_min_messages = 'log'", alter+"log_min_error_statement = 'panic'")
	}
	return out
}

type viewDep struct {
	view, rel relRef
	column    string
	computed  bool
}

const viewDepsSQL = `SELECT vn.nspname, vc.relname, rn.nspname, rc.relname, coalesce(a.attname, ''), coalesce(a.attgenerated <> '', false)
FROM pg_rewrite r
JOIN pg_class vc ON vc.oid = r.ev_class AND vc.relkind IN ('v', 'm')
JOIN pg_namespace vn ON vn.oid = vc.relnamespace
JOIN pg_depend d ON d.classid = 'pg_rewrite'::regclass AND d.objid = r.oid
  AND d.refclassid = 'pg_class'::regclass AND d.refobjid <> r.ev_class
JOIN pg_class rc ON rc.oid = d.refobjid
JOIN pg_namespace rn ON rn.oid = rc.relnamespace
LEFT JOIN pg_attribute a ON a.attrelid = d.refobjid AND a.attnum = d.refobjsubid AND d.refobjsubid > 0`

func viewDeps(ctx context.Context, pg *pgx.Conn) ([]viewDep, error) {
	rows, err := pg.Query(ctx, viewDepsSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (viewDep, error) {
		var d viewDep
		err := r.Scan(&d.view.schema, &d.view.name, &d.rel.schema, &d.rel.name, &d.column, &d.computed)
		return d, err
	})
}

func leakingViews(deps []viewDep, m marks) map[relRef]bool {
	leaks := map[relRef]bool{}
	for changed := true; changed; {
		changed = false
		for _, d := range deps {
			if leaks[d.view] {
				continue
			}
			if leaks[d.rel] || m.has(d.rel, d.column) || (d.column == "" || d.computed) && m.rels[d.rel] {
				leaks[d.view], changed = true, true
			}
		}
	}
	return leaks
}

func maskedGrantsSQL(schemas []string, cat *catalog, m marks, leaks map[relRef]bool) []string {
	role := pgx.Identifier{string(data.RoleReaderMasked)}.Sanitize()
	var out []string
	// Every schema: a table listed before may be a partition now.
	for _, name := range schemas {
		out = append(out, "REVOKE ALL ON ALL TABLES IN SCHEMA "+pgx.Identifier{name}.Sanitize()+" FROM "+role)
	}
	var schema string
	for _, t := range cat.tables {
		if t.Schema != schema {
			schema = t.Schema
			out = append(out, "GRANT USAGE ON SCHEMA "+pgx.Identifier{schema}.Sanitize()+" TO "+role)
		}
		if leaks[relRef{t.Schema, t.Name}] {
			continue
		}
		hidden := cat.byName[tableKey(t.Schema, t.Name)].hidden(m)
		var cols []string
		for _, c := range t.Columns {
			if !hidden[c.Name] {
				cols = append(cols, c.Name)
			}
		}
		if len(cols) > 0 {
			out = append(out, "GRANT SELECT ("+quoteAll(cols)+") ON "+pgx.Identifier{t.Schema, t.Name}.Sanitize()+" TO "+role)
		}
	}
	return out
}

func roleSpecs(reader, writer, masked data.Credentials) ([]roleSpec, error) {
	rv, err := scramVerifier(reader.Password)
	if err != nil {
		return nil, fmt.Errorf("reader password: %w", err)
	}
	wv, err := scramVerifier(writer.Password)
	if err != nil {
		return nil, fmt.Errorf("writer password: %w", err)
	}
	readSettings := [][2]string{
		{"default_transaction_read_only", "on"},
		{"statement_timeout", fmt.Sprint(maxReadTimeout.Milliseconds())},
	}
	specs := []roleSpec{
		{
			name:     data.RoleReader,
			verifier: rv,
			settings: readSettings,
		},
		{
			name:     data.RoleWriter,
			verifier: wv,
			settings: [][2]string{
				{"statement_timeout", fmt.Sprint(data.WriteStatementTimeout.Milliseconds())},
				{"idle_in_transaction_session_timeout", fmt.Sprint(data.WriteIdleTimeout.Milliseconds())},
			},
		},
	}
	if masked.User != "" {
		mv, err := scramVerifier(masked.Password)
		if err != nil {
			return nil, fmt.Errorf("masked reader password: %w", err)
		}
		specs = append(specs, roleSpec{name: data.RoleReaderMasked, verifier: mv, settings: readSettings})
	}
	return specs, nil
}

func existingRoles(ctx context.Context, pg *pgx.Conn) (map[string]existingRole, error) {
	rows, err := pg.Query(ctx, `
SELECT r.rolname,
       r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls,
       coalesce(array_agg(g.rolname) FILTER (WHERE g.rolname IS NOT NULL), '{}')
FROM pg_roles r
LEFT JOIN pg_auth_members m ON m.member = r.oid
LEFT JOIN pg_roles g ON g.oid = m.roleid
WHERE r.rolname = ANY($1)
GROUP BY 1, 2`, []string{string(data.RoleReader), string(data.RoleWriter), string(data.RoleReaderMasked)})
	if err != nil {
		return nil, err
	}
	out := map[string]existingRole{}
	for rows.Next() {
		var name string
		var r existingRole
		if err := rows.Scan(&name, &r.Privileged, &r.MemberOf); err != nil {
			return nil, err
		}
		out[name] = r
	}
	return out, rows.Err()
}

func setupSQL(specs []roleSpec, existing map[string]existingRole, database string) []string {
	var out []string
	db := pgx.Identifier{database}.Sanitize()
	for _, s := range specs {
		role := pgx.Identifier{string(s.name)}.Sanitize()
		cur, exists := existing[string(s.name)]
		switch {
		case !exists:
			out = append(out, "CREATE ROLE "+role+" WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS INHERIT PASSWORD "+quoteLiteral(s.verifier))
		case cur.Privileged:
			out = append(out, "ALTER ROLE "+role+" WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS INHERIT PASSWORD "+quoteLiteral(s.verifier))
		default:
			out = append(out, "ALTER ROLE "+role+" WITH LOGIN INHERIT PASSWORD "+quoteLiteral(s.verifier))
		}
		for _, m := range cur.MemberOf {
			out = append(out, "REVOKE "+pgx.Identifier{m}.Sanitize()+" FROM "+role)
		}
		for _, kv := range s.settings {
			out = append(out, "ALTER ROLE "+role+" SET "+kv[0]+" = "+quoteLiteral(kv[1]))
		}
		out = append(out, "GRANT CONNECT ON DATABASE "+db+" TO "+role)
	}
	return out
}

func contains(list []string, s string) bool {
	return slices.Contains(list, s)
}

func scramVerifier(password string) (string, error) {
	if password == "" {
		return "", fmt.Errorf("%w: empty password", data.ErrInvalid)
	}
	for i := range len(password) {
		if password[i] < 0x21 || password[i] > 0x7e {
			return "", fmt.Errorf("%w: passwords must be printable ASCII", data.ErrInvalid)
		}
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return scramVerifierSalt(password, salt, scramIterations)
}

func scramVerifierSalt(password string, salt []byte, iterations int) (string, error) {
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return "", err
	}
	clientKey := hmacSHA256(salted, "Client Key")
	storedKey := sha256.Sum256(clientKey)
	serverKey := hmacSHA256(salted, "Server Key")
	b64 := base64.StdEncoding.EncodeToString
	var b strings.Builder
	fmt.Fprintf(&b, "SCRAM-SHA-256$%d:%s$%s:%s", iterations, b64(salt), b64(storedKey[:]), b64(serverKey))
	return b.String(), nil
}

func hmacSHA256(key []byte, msg string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(msg))
	return h.Sum(nil)
}
