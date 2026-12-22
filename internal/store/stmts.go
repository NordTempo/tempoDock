package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"sync"
)

type stmts struct {
	db *sql.DB

	mu sync.RWMutex
	m  map[string]*sql.Stmt

	spare []*sql.Stmt

	preparing chan struct{}

	warming map[string]bool

	closed bool
	warms  sync.WaitGroup
	ctx    context.Context
	stop   context.CancelFunc
}

var errStmtsClosed = errors.New("sql: database is closed")

func newStmts(db *sql.DB) *stmts {
	s := &stmts{db: db, m: map[string]*sql.Stmt{}, warming: map[string]bool{}, preparing: make(chan struct{}, poolSize)}
	s.ctx, s.stop = context.WithCancel(context.Background())
	return s
}

func (s *stmts) cached(query string) *sql.Stmt {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.m[query]
}

func (s *stmts) warm(query string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.m[query] != nil || s.warming[query] {
		return
	}
	s.warming[query] = true
	s.warms.Go(func() {
		_, _ = s.get(s.ctx, query)
		s.mu.Lock()
		delete(s.warming, query)
		s.mu.Unlock()
	})
}

// get returns the query's statement, preparing it on first use. No more
// callers prepare at once than there are connections, and the ones that
// waited look again first, so a query has at most poolSize-1 spares.
func (s *stmts) get(ctx context.Context, query string) (*sql.Stmt, error) {
	if st := s.cached(query); st != nil {
		return st, nil
	}
	select {
	case s.preparing <- struct{}{}:
		defer func() { <-s.preparing }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if st := s.cached(query); st != nil {
		return st, nil
	}
	st, err := s.db.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return s.keep(query, st)
}

// keep makes st the query's statement, or returns the one another
// goroutine prepared meanwhile. st is then left open until Close: closing
// it takes the lock of its connection, which a transaction waiting for the
// write lock can hold for up to busy_timeout.
func (s *stmts) keep(query string, st *sql.Stmt) (*sql.Stmt, error) {
	s.mu.Lock()
	prev, closed := s.m[query], s.closed
	switch {
	case closed:
	case prev != nil:
		s.spare = append(s.spare, st)
	default:
		s.m[query] = st
	}
	s.mu.Unlock()
	if closed {
		_ = st.Close()
		return nil, errStmtsClosed
	}
	return cmp.Or(prev, st), nil
}

// ExecContext implements DBTX.
func (s *stmts) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	st, err := s.get(ctx, query)
	if err != nil {
		return nil, err
	}
	return st.ExecContext(ctx, args...)
}

// QueryContext implements DBTX.
func (s *stmts) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	st, err := s.get(ctx, query)
	if err != nil {
		return nil, err
	}
	return st.QueryContext(ctx, args...)
}

// QueryRowContext implements DBTX. A query that doesn't prepare runs
// unprepared, so the *sql.Row carries its error.
func (s *stmts) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	st, err := s.get(ctx, query)
	if err != nil {
		return s.db.QueryRowContext(ctx, query, args...)
	}
	return st.QueryRowContext(ctx, args...)
}

// PrepareContext implements DBTX.
func (s *stmts) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return s.get(ctx, query)
}

// Close closes every statement prepared so far, after the background
// prepares have ended. One left running took a connection of its own,
// which database/sql's Close doesn't wait for: the connection was opened
// after the database closed and made SQLite's -wal and -shm files again,
// in a directory the caller thought it was done with.
func (s *stmts) Close() error {
	s.mu.Lock()
	s.closed = true
	all := slices.AppendSeq(s.spare, maps.Values(s.m))
	s.m, s.spare = map[string]*sql.Stmt{}, nil
	s.mu.Unlock()
	s.stop()
	s.warms.Wait()
	var errs []error
	for _, st := range all {
		errs = append(errs, st.Close())
	}
	return errors.Join(errs...)
}

type txStmts struct {
	tx *sql.Tx
	s  *stmts
}

// ExecContext implements DBTX.
func (t txStmts) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	st := t.s.cached(query)
	if st == nil {
		t.s.warm(query)
		return t.tx.ExecContext(ctx, query, args...)
	}
	return t.tx.StmtContext(ctx, st).ExecContext(ctx, args...)
}

// QueryContext implements DBTX.
func (t txStmts) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	st := t.s.cached(query)
	if st == nil {
		t.s.warm(query)
		return t.tx.QueryContext(ctx, query, args...)
	}
	return t.tx.StmtContext(ctx, st).QueryContext(ctx, args...)
}

// QueryRowContext implements DBTX.
func (t txStmts) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	st := t.s.cached(query)
	if st == nil {
		t.s.warm(query)
		return t.tx.QueryRowContext(ctx, query, args...)
	}
	return t.tx.StmtContext(ctx, st).QueryRowContext(ctx, args...)
}

// PrepareContext implements DBTX: a statement of the transaction's own.
func (t txStmts) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	if st := t.s.cached(query); st != nil {
		return t.tx.StmtContext(ctx, st), nil
	}
	return t.tx.PrepareContext(ctx, query)
}
