package pg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/NordTempo/tempoDock/internal/data"
)

type hold struct {
	e      *Engine
	t      data.Target
	owner  data.Credentials
	pg     *pgx.Conn
	tables []string
}

// Hold implements data.Holder, with a lock on every table. Dock going away
// ends it.
func (e *Engine) Hold(ctx context.Context, t data.Target, owner data.Credentials) (data.Hold, error) {
	pg, err := e.sharedConn(ctx, t, owner)
	if err != nil {
		return nil, err
	}
	h := &hold{e: e, t: t, owner: owner, pg: pg}
	if h.tables, err = heldTables(ctx, pg); err == nil {
		sql := "BEGIN"
		if len(h.tables) > 0 {
			sql += ";\nLOCK TABLE " + strings.Join(h.tables, ", ") + " IN SHARE MODE"
		}
		err = simpleExec(ctx, pg, sql)
	}
	if err != nil {
		h.End()
		return nil, fmt.Errorf("lock its tables: %w", err)
	}
	return h, nil
}

func heldTables(ctx context.Context, pg *pgx.Conn) ([]string, error) {
	return names(ctx, pg, `SELECT format('%I.%I', n.nspname, c.relname) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p') AND c.relpersistence <> 't' AND n.nspname <> 'information_schema' AND n.nspname NOT LIKE 'pg\_%' ORDER BY c.oid`)
}

func (h *hold) ReadOnly(ctx context.Context) error {
	if err := h.e.setReadOnly(ctx, h.t, h.owner, true, h.pg.PgConn().PID()); err != nil {
		return err
	}
	// Nobody makes a table any more: one made since the hold began isn't in
	// the copy.
	h.e.bound(ctx, h.pg)
	now, err := heldTables(ctx, h.pg)
	if err != nil {
		return fmt.Errorf("the lock on its tables was lost: %w", err)
	}
	if !slices.Equal(now, h.tables) {
		return errors.New("its tables changed while it was copied")
	}
	return nil
}

func (h *hold) End() { _ = h.pg.Close(context.Background()) }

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
