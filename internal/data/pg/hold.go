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
	sequences map[string]int64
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

// state is what can change in a database whose tables are locked: made
// tells apart everything there is in it, and sequences are the numbers they
// gave out last. A refreshed view doesn't count: a dump holds its query.
func (h *hold) state(ctx context.Context) (made string, sequences map[string]int64, err error) {
	h.e.bound(ctx, h.pg)
	const sum = "count(*) || ':' || coalesce(sum(hashtextextended(o.oid || ' ' || o.xmin, 0)), 0)"
	const views = "SELECT oid FROM pg_class WHERE relkind = 'm'"
	if err := h.pg.QueryRow(ctx, `WITH mine AS (SELECT oid FROM pg_namespace WHERE nspname <> 'information_schema' AND nspname NOT LIKE 'pg\_%')
SELECT concat_ws(' ',
	(SELECT `+sum+` FROM pg_namespace o WHERE o.oid IN (SELECT oid FROM mine)),
	(SELECT `+sum+` FROM pg_class o WHERE o.relnamespace IN (SELECT oid FROM mine) AND o.relkind <> 'm'
		AND o.oid NOT IN (SELECT indexrelid FROM pg_index WHERE indrelid IN (`+views+`))),
	(SELECT `+sum+` FROM pg_proc o WHERE o.pronamespace IN (SELECT oid FROM mine)),
	(SELECT `+sum+` FROM pg_type o WHERE o.typnamespace IN (SELECT oid FROM mine)),
	(SELECT `+sum+` FROM pg_rewrite o WHERE o.ev_class IN (SELECT oid FROM pg_class WHERE relnamespace IN (SELECT oid FROM mine))),
	(SELECT `+sum+` FROM pg_largeobject_metadata o))`).Scan(&made); err != nil {
		return "", nil, err
	}
	sequences, err = counts[int64](ctx, h.pg, "SELECT format('%I.%I', schemaname, sequencename), last_value FROM pg_sequences WHERE last_value IS NOT NULL")
	return made, sequences, err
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
	for name, last := range sequences {
		if was, ok := h.sequences[name]; !ok || was != last {
			rest.Sequences = append(rest.Sequences, data.Sequence{Name: name, Last: last})
		}
	}
	settings, err := databaseSettings(ctx, h.pg, h.t.Database)
	for _, s := range settings {
		if s.login == "" && s.Name != "default_transaction_read_only" && !slices.Contains(leftSettings, s.Name) {
			rest.Settings = append(rest.Settings, s.Setting)
		}
	}
	return rest, err
}

func (h *hold) End() { _ = h.pg.Close(context.Background()) }

// PutRest implements data.Holder.
func (e *Engine) PutRest(ctx context.Context, t data.Target, as data.Credentials, rest data.Rest) error {
	if len(rest.Sequences) == 0 && len(rest.Settings) == 0 {
		return nil
	}
	pg, _, err := e.ownerConnWith(ctx, t, as, map[string]string{
		"search_path": "pg_catalog", "client_encoding": "UTF8", "standard_conforming_strings": "on", "default_transaction_read_only": "off",
	})
	if err != nil {
		return err
	}
	defer func() { _ = pg.Close(context.Background()) }()
	for _, s := range rest.Sequences {
		if err := simpleExec(ctx, pg, "SELECT setval("+quoteLiteral(s.Name)+", "+strconv.FormatInt(s.Last, 10)+")"); err != nil {
			return fmt.Errorf("set the sequence %s: %w", s.Name, err)
		}
	}
	for _, s := range rest.Settings {
		if err := simpleExec(ctx, pg, settingSQL("ALTER DATABASE "+ident(t.Database), s)); err != nil {
			return fmt.Errorf("its setting %s can't come along, reset it first (ALTER DATABASE ... RESET %s): %w", s.Name, s.Name, err)
		}
	}
	return nil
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
