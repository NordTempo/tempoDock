package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// purgeBatch is how many rows PurgeServiceCounts deletes per transaction:
// tens of milliseconds of the write lock.
const purgeBatch = 2000

// serviceCounts are the tables of what a service's requests added up to,
// each with its primary key, which service_id leads. A service can have
// 100,000s of rows in them.
var serviceCounts = []struct{ table, key string }{
	{"traffic_stats", "service_id, res, at"},
	{"traffic_paths", "service_id, at, method, path"},
	{"traffic_bots", "service_id, at, bot"},
	{"outgoing_stats", "service_id, res, at, host"},
	{"outgoing_answers", "service_id, at, host, status"},
	{"outgoing_paths", "service_id, at, host, method, path"},
	{"outgoing_traced", "service_id"},
}

// PurgeServiceCounts deletes the traffic and outgoing request counts
// (serviceCounts) of services that no longer exist, and returns how many
// rows went (without the batch it was in, if ctx ended it). Run it after
// DeleteProject and DeleteEnvironments, and now and then for what a crash
// or a late count left: it finds the services by their missing rows, and
// IDs are never reused. It deletes in short transactions and rests as long
// as each took, so other writes get their turn. A table that fails doesn't
// keep the others from being purged.
func (s *Store) PurgeServiceCounts(ctx context.Context) (int64, error) {
	var total int64
	var failed []error
	for _, c := range serviceCounts {
		n, err := s.purgeTable(ctx, c.table, c.key)
		total += n
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("purge %s: %w", c.table, err))
		}
	}
	return total, errors.Join(failed...)
}

func (s *Store) purgeTable(ctx context.Context, table, key string) (int64, error) {
	gone, err := s.goneServices(ctx, table)
	if err != nil {
		return 0, err
	}
	var total int64
	purge := purgeStatement(table, key)
	for _, id := range gone {
		for n := int64(purgeBatch); n == purgeBatch; {
			start := time.Now()
			res, err := s.DB.ExecContext(ctx, purge, id, purgeBatch)
			if err != nil {
				return total, err
			}
			if n, err = res.RowsAffected(); err != nil {
				return total, err
			}
			total += n
			select {
			case <-ctx.Done():
				return total, ctx.Err()
			case <-time.After(time.Since(start)):
			}
		}
	}
	return total, nil
}

func purgeStatement(table, key string) string {
	return "DELETE FROM " + table + " WHERE (" + key + ") IN (SELECT " + key + " FROM " + table + " WHERE service_id = +? LIMIT +?)"
}

// goneServices lists the service IDs in one of serviceCounts' tables that
// have no service. It seeks from one ID to the next, so it reads a row per
// service and not the table.
func (s *Store) goneServices(ctx context.Context, table string) ([]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `WITH RECURSIVE ids (id) AS (
		SELECT min(service_id) FROM `+table+`
		UNION ALL
		SELECT (SELECT min(service_id) FROM `+table+` WHERE service_id > ids.id) FROM ids WHERE ids.id IS NOT NULL
	) SELECT id FROM ids WHERE id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM services WHERE services.id = ids.id)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
