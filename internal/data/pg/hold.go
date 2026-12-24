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

type hold struct {
	e         *Engine
	t         data.Target
	owner     data.Credentials
	pg        *pgx.Conn
	made      string
	sequences map[string]data.Sequence
}

// Hold implements data.Holder, with a lock on every table and on the large
// objects. Dock going away ends it.
func (e *Engine) Hold(ctx context.Context, t data.Target, owner data.Credentials) (data.Hold, error) {
	pg, err := e.sharedConn(ctx, t, owner)
	if err != nil {
		return nil, err
	}
	h := &hold{e: e, t: t, owner: owner, pg: pg}
	if h.made, h.sequences, err = h.state(ctx); err == nil {
		err = h.lock(ctx)
	}
	if err != nil {
		h.End()
		return nil, fmt.Errorf("lock its tables: %w", err)
	}
	return h, nil
}

func (h *hold) lock(ctx context.Context) error {
	tables, err := names(ctx, h.pg, `SELECT format('%I.%I', n.nspname, c.relname) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p') AND c.relpersistence <> 't' AND n.nspname <> 'information_schema' AND n.nspname NOT LIKE 'pg\_%' ORDER BY c.oid`)
	if err != nil {
		return err
	}
	tables = append(tables, "pg_largeobject", "pg_largeobject_metadata")
	return simpleExec(ctx, h.pg, "BEGIN;\nLOCK TABLE "+strings.Join(tables, ", ")+" IN SHARE MODE")
}

// catalogs are where a database keeps what is in it, each with what to
// leave out: what sessions made for themselves, and what belongs to a
// table's storage. The rows of o are compared without volatile's columns.
var catalogs = []struct{ name, where string }{
	{"pg_namespace", "o.oid NOT IN (SELECT oid FROM passing)"},
	{"pg_class", "o.relnamespace NOT IN (SELECT oid FROM passing)"},
	{"pg_attribute", "o.attrelid NOT IN (SELECT oid FROM others)"},
	{"pg_attrdef", "o.adrelid NOT IN (SELECT oid FROM others)"},
	{"pg_index", "o.indrelid NOT IN (SELECT oid FROM others)"},
	{"pg_sequence", "o.seqrelid NOT IN (SELECT oid FROM others)"},
	{"pg_rewrite", "o.ev_class NOT IN (SELECT oid FROM others)"},
	{"pg_type", "o.typnamespace NOT IN (SELECT oid FROM passing)"},
	{"pg_constraint", "o.connamespace NOT IN (SELECT oid FROM passing)"},
	{"pg_proc", "o.pronamespace NOT IN (SELECT oid FROM passing)"},
	{"pg_enum", "true"}, {"pg_range", "true"}, {"pg_aggregate", "true"}, {"pg_operator", "true"}, {"pg_opclass", "true"},
	{"pg_opfamily", "true"}, {"pg_amop", "true"}, {"pg_amproc", "true"}, {"pg_cast", "true"}, {"pg_collation", "true"},
	{"pg_conversion", "true"}, {"pg_extension", "true"}, {"pg_language", "true"}, {"pg_event_trigger", "true"},
	{"pg_ts_config", "true"}, {"pg_ts_config_map", "true"}, {"pg_ts_dict", "true"}, {"pg_ts_parser", "true"}, {"pg_ts_template", "true"},
	{"pg_publication", "true"}, {"pg_publication_rel", "true"}, {"pg_foreign_server", "true"}, {"pg_foreign_data_wrapper", "true"}, {"pg_foreign_table", "true"},
	{"pg_largeobject_metadata", "true"},
}

// volatile are the columns that change without anyone changing what the
// database holds: upkeep's and a refreshed view's, and grants, which a dump
// leaves behind.
const volatile = "'{relpages,reltuples,relallvisible,relallfrozen,relfrozenxid,relminmxid,relfilenode,reltoastrelid,relispopulated,indcheckxmin,attmissingval," +
	"nspacl,relacl,attacl,typacl,proacl,lanacl,lomacl,srvacl,fdwacl}'::text[]"

// state is what can change in a database whose tables are locked: made
// tells apart everything there is in it, and sequences are the numbers they
// gave out last. A refreshed view doesn't count: a dump holds its query.
func (h *hold) state(ctx context.Context) (made string, sequences map[string]data.Sequence, err error) {
	h.e.bound(ctx, h.pg)
	sums := make([]string, len(catalogs))
	for i, c := range catalogs {
		sums[i] = fmt.Sprintf("(SELECT count(*) || ':' || coalesce(sum(hashtextextended((to_jsonb(o) - %s)::text, 0)), 0) FROM pg_catalog.%s o WHERE %s)", volatile, c.name, c.where)
	}
	if err := h.pg.QueryRow(ctx, `WITH passing AS MATERIALIZED (SELECT oid FROM pg_namespace WHERE nspname ~ '^pg_(toast|temp_)'),
others AS MATERIALIZED (SELECT oid FROM pg_class WHERE relnamespace IN (SELECT oid FROM passing))
SELECT concat_ws(' ', `+strings.Join(sums, ",\n")+")").Scan(&made); err != nil {
		return "", nil, err
	}
	sequences, err = h.numbers(ctx)
	return made, sequences, err
}

// numbers are the sequences by name.
func (h *hold) numbers(ctx context.Context) (map[string]data.Sequence, error) {
	all, err := names(ctx, h.pg, "SELECT format('%I.%I', schemaname, sequencename) FROM pg_sequences ORDER BY 1")
	if err != nil {
		return nil, err
	}
	out := make(map[string]data.Sequence, len(all))
	for some := range slices.Chunk(all, 100) {
		reads := make([]string, len(some))
		for i, name := range some {
			reads[i] = "SELECT " + quoteLiteral(name) + "::text, last_value, NOT is_called FROM " + name
		}
		rows, err := h.pg.Query(ctx, strings.Join(reads, " UNION ALL "))
		if err != nil {
			return nil, err
		}
		found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (s data.Sequence, err error) {
			return s, row.Scan(&s.Name, &s.Last, &s.Unused)
		})
		if err != nil {
			return nil, err
		}
		for _, s := range found {
			out[s.Name] = s
		}
	}
	return out, nil
}

// Settings implements data.Hold.
func (h *hold) Settings(ctx context.Context) ([]data.Setting, error) {
	h.e.bound(ctx, h.pg)
	all, err := databaseSettings(ctx, h.pg, h.t.Database)
	var out []data.Setting
	for _, s := range all {
		if s.login == "" && s.Name != "default_transaction_read_only" && !slices.Contains(leftSettings, s.Name) {
			out = append(out, s.Setting)
		}
	}
	return out, err
}

func (h *hold) ReadOnly(ctx context.Context) (data.Rest, error) {
	var rest data.Rest
	if err := h.e.setReadOnly(ctx, h.t, h.owner, true, h.pg.PgConn().PID()); err != nil {
		return rest, err
	}
	made, sequences, err := h.state(ctx)
	if err != nil {
		return rest, fmt.Errorf("the lock on its tables was lost: %w", err)
	}
	if made != h.made {
		return rest, errors.New("its tables, functions or large objects changed while it was copied: try again")
	}
	for name, now := range sequences {
		if h.sequences[name] != now {
			rest.Sequences = append(rest.Sequences, now)
		}
	}
	rest.Settings, err = h.Settings(ctx)
	return rest, err
}

func (h *hold) End() { _ = h.pg.Close(context.Background()) }

// TrySettings implements data.Holder. A copy that is loaded with the
// settings in place isn't always the same (array_nulls), so it leaves none.
func (e *Engine) TrySettings(ctx context.Context, t data.Target, as data.Credentials, settings []data.Setting) error {
	if len(settings) == 0 {
		return nil
	}
	pg, err := e.restConn(ctx, t, as)
	if err != nil {
		return err
	}
	defer func() { _ = pg.Close(context.Background()) }()
	if err := simpleExec(ctx, pg, "BEGIN"); err != nil {
		return err
	}
	if err := putSettings(ctx, pg, t.Database, settings); err != nil {
		return err
	}
	return simpleExec(ctx, pg, "ROLLBACK")
}

func (e *Engine) restConn(ctx context.Context, t data.Target, as data.Credentials) (*pgx.Conn, error) {
	pg, _, err := e.ownerConnWith(ctx, t, as, map[string]string{
		"search_path": "pg_catalog", "client_encoding": "UTF8", "standard_conforming_strings": "on", "default_transaction_read_only": "off",
	})
	return pg, err
}

func putSettings(ctx context.Context, pg *pgx.Conn, database string, settings []data.Setting) error {
	for _, s := range settings {
		if err := simpleExec(ctx, pg, settingSQL("ALTER DATABASE "+ident(database), s)); err != nil {
			return fmt.Errorf("its setting %s can't come along, reset it first (ALTER DATABASE ... RESET %s): %w", s.Name, s.Name, err)
		}
	}
	return nil
}

// PutRest implements data.Holder.
func (e *Engine) PutRest(ctx context.Context, t data.Target, as data.Credentials, rest data.Rest) error {
	if len(rest.Sequences) == 0 && len(rest.Settings) == 0 {
		return nil
	}
	pg, err := e.restConn(ctx, t, as)
	if err != nil {
		return err
	}
	defer func() { _ = pg.Close(context.Background()) }()
	for _, s := range rest.Sequences {
		if err := simpleExec(ctx, pg, "SELECT setval("+quoteLiteral(s.Name)+", "+strconv.FormatInt(s.Last, 10)+", "+strconv.FormatBool(!s.Unused)+")"); err != nil {
			return fmt.Errorf("set the sequence %s: %w", s.Name, err)
		}
	}
	return putSettings(ctx, pg, t.Database, rest.Settings)
}

// Writable implements data.Holder. It ends every session in the database:
// one keeps the setting it began with.
func (e *Engine) Writable(ctx context.Context, t data.Target, owner data.Credentials) error {
	return e.setReadOnly(ctx, t, owner, false, 0)
}

// setReadOnly sets it for the database, and for the logins that may write
// in every other (Share), whose own setting stands over the database's.
func (e *Engine) setReadOnly(ctx context.Context, t data.Target, owner data.Credentials, on bool, keep uint32) error {
	pg, err := e.sharedConn(ctx, t, owner)
	if err != nil {
		return err
	}
	defer func() { _ = pg.Close(context.Background()) }()
	logins, err := names(ctx, pg, `SELECT r.rolname::text FROM pg_roles r JOIN pg_db_role_setting s ON s.setrole = r.oid AND s.setdatabase = 0
WHERE 'default_transaction_read_only=off' = ANY(s.setconfig) AND NOT r.rolsuper AND has_database_privilege(r.oid, current_database(), 'CONNECT')`)
	if err != nil {
		return err
	}
	set := "RESET default_transaction_read_only"
	if on {
		set = "SET default_transaction_read_only = on"
	}
	db := ident(t.Database)
	sql := "ALTER DATABASE " + db + " " + set
	for _, login := range logins {
		sql += ";\nALTER ROLE " + ident(login) + " IN DATABASE " + db + " " + set
	}
	if err := simpleExec(ctx, pg, sql); err != nil {
		return err
	}
	_, err = pg.Exec(ctx, "SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE datname = $1 AND backend_type = 'client backend' AND pid <> ALL($2)",
		t.Database, []int64{int64(keep), int64(pg.PgConn().PID())})
	return err
}
