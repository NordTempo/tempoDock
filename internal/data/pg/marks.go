package pg

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

type relRef struct{ schema, name string }

type colRef struct {
	relRef
	column string
}

// links are the tables that share rows: each partition with the table it is
// of, and each table with those it inherits from, under both.
type links map[relRef][]link

type link struct {
	child, parent relRef
	// own are the child's columns that this parent lacks.
	own []string
	// computed are those the child computes differently: from other columns,
	// or while the parent stores them.
	computed []string
}

const linksSQL = `
SELECT coalesce(json_agg(json_build_object(
    'child', json_build_array(cn.nspname, c.relname),
    'parent', json_build_array(pn.nspname, p.relname),
    'own', (SELECT json_agg(a.attname) FROM pg_attribute a
      WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped AND NOT c.relispartition
        AND NOT EXISTS (SELECT FROM pg_attribute pa WHERE pa.attrelid = p.oid AND pa.attname = a.attname)),
    'computed', (SELECT json_agg(a.attname) FROM pg_attribute a
      JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
      JOIN pg_attribute pa ON pa.attrelid = p.oid AND pa.attname = a.attname
      LEFT JOIN pg_attrdef pd ON pd.adrelid = pa.attrelid AND pd.adnum = pa.attnum AND pa.attgenerated <> ''
      WHERE a.attrelid = c.oid AND a.attnum > 0 AND a.attgenerated <> ''
        AND pg_get_expr(d.adbin, d.adrelid) IS DISTINCT FROM pg_get_expr(pd.adbin, pd.adrelid)))), '[]')::text
FROM pg_inherits i
JOIN pg_class c ON c.oid = i.inhrelid AND c.relkind IN ('r', 'p', 'f')
JOIN pg_namespace cn ON cn.oid = c.relnamespace
JOIN pg_class p ON p.oid = i.inhparent
JOIN pg_namespace pn ON pn.oid = p.relnamespace`

func parseLinks(doc []byte) (links, error) {
	var raw []struct {
		Child, Parent [2]string
		Own, Computed []string
	}
	if err := json.Unmarshal(doc, &raw); err != nil {
		return nil, fmt.Errorf("read which tables share rows: %w", err)
	}
	out := links{}
	for _, r := range raw {
		l := link{relRef{r.Child[0], r.Child[1]}, relRef{r.Parent[0], r.Parent[1]}, r.Own, r.Computed}
		out[l.child], out[l.parent] = append(out[l.child], l), append(out[l.parent], l)
	}
	return out, nil
}

// marks are the columns that show the values of a sensitive one: itself and
// the same column in the tables that share its rows.
type marks struct {
	cols map[colRef]bool
	rels map[relRef]bool
}

func (ls links) marks(sensitive []apitypes.DataColumnRef) marks {
	m := marks{cols: make(map[colRef]bool, len(sensitive)), rels: map[relRef]bool{}}
	todo := make([]colRef, len(sensitive))
	for i, s := range sensitive {
		todo[i] = colRef{relRef{s.Schema, s.Table}, s.Column}
	}
	for len(todo) > 0 {
		c := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if m.cols[c] {
			continue
		}
		m.cols[c], m.rels[c.relRef] = true, true
		for _, l := range ls[c.relRef] {
			if !slices.Contains(l.own, c.column) {
				todo = append(todo, colRef{l.child, c.column}, colRef{l.parent, c.column})
			}
			if l.child == c.relRef {
				for _, col := range l.computed {
					todo = append(todo, colRef{l.child, col})
				}
			}
		}
	}
	return m
}

func (m marks) has(rel relRef, column string) bool { return m.cols[colRef{rel, column}] }

// marks is the call's sensitive columns, for a table read with cat.
func (e *Engine) marks(ctx context.Context, t data.Target, cn *conn, c data.Call, cat *catalog) (marks, error) {
	if len(c.Sensitive) == 0 {
		return marks{}, nil
	}
	if cat.links != nil {
		return cat.links.marks(c.Sensitive), nil
	}
	at := scope{links: true}
	kept, forgets := e.cached(t.ServiceID, at)
	// An older one lacks what a table that is new in cat shares.
	if kept == nil || kept.links == nil || kept.readAt.Before(cat.readAt) {
		kept = &catalog{readAt: time.Now()}
		var doc string
		if err := cn.Conn.QueryRow(ctx, linksSQL, pgx.QueryExecModeExec).Scan(&doc); err != nil {
			return marks{}, fmt.Errorf("read which tables share rows: %w", err)
		}
		var err error
		if kept.links, err = parseLinks([]byte(doc)); err != nil {
			return marks{}, err
		}
		e.keep(t.ServiceID, at, kept, forgets)
	}
	return kept.links.marks(c.Sensitive), nil
}

// masks is the columns a call sees masked in tm.
func (m marks) masks(c data.Call, tm *tableMeta) map[string]bool {
	if !c.Masked {
		return nil
	}
	return tm.hidden(m)
}
