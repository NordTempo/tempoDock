// Package demo has database engines for the fake runtime, whose
// databases nothing answers for.
package demo

import (
	"context"
	"slices"
	"sync"

	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/data/pg"
)

// Postgres is Postgres whose shared databases exist in memory only, so
// projects can be connected to one. Make one with New.
type Postgres struct {
	*pg.Engine

	mu     sync.Mutex
	shared map[int64][]data.SharedDatabase
}

// New returns a Postgres engine for the fake runtime.
func New() *Postgres {
	return &Postgres{Engine: pg.New(), shared: map[int64][]data.SharedDatabase{}}
}

// Share implements data.Sharer.
func (e *Postgres) Share(_ context.Context, t data.Target, _ data.Credentials, plan []data.SharedDatabase) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.shared[t.ServiceID] = plan
	return nil
}

// DropShared implements data.Sharer.
func (e *Postgres) DropShared(_ context.Context, t data.Target, _ data.Credentials, database string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.shared[t.ServiceID] = slices.DeleteFunc(slices.Clone(e.shared[t.ServiceID]), func(d data.SharedDatabase) bool { return d.Name == database })
	return nil
}

// BeginRestore implements data.Sharer.
func (e *Postgres) BeginRestore(_ context.Context, _ data.Target, _ data.Credentials, database data.SharedDatabase) (into, role string, err error) {
	return database.Name + data.RestoringSuffix, data.SharedOwnerRole(database.Name), nil
}

// FinishRestore implements data.Sharer.
func (e *Postgres) FinishRestore(context.Context, data.Target, data.Credentials, string, string) error {
	return nil
}

// SettleRestores implements data.Sharer.
func (e *Postgres) SettleRestores(context.Context, data.Target, data.Credentials) ([]string, error) {
	return nil, nil
}

type hold struct{}

func (hold) Settings(context.Context) ([]data.Setting, error) { return nil, nil }
func (hold) ReadOnly(context.Context) (data.Rest, error)      { return data.Rest{}, nil }
func (hold) End()                                             {}

// Hold implements data.Holder.
func (e *Postgres) Hold(context.Context, data.Target, data.Credentials) (data.Hold, error) {
	return hold{}, nil
}

// TrySettings implements data.Holder.
func (e *Postgres) TrySettings(context.Context, data.Target, data.Credentials, []data.Setting) error {
	return nil
}

// PutRest implements data.Holder.
func (e *Postgres) PutRest(context.Context, data.Target, data.Credentials, data.Rest) error {
	return nil
}

// Writable implements data.Holder.
func (e *Postgres) Writable(context.Context, data.Target, data.Credentials) error { return nil }

// SharedUsage implements data.Sharer, with numbers made up from the names.
func (e *Postgres) SharedUsage(_ context.Context, t data.Target, _ data.Credentials) (data.SharedUsage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	usage := data.SharedUsage{Bytes: map[string]int64{}, Open: map[string]int{}}
	for _, d := range e.shared[t.ServiceID] {
		usage.Bytes[d.Name] = int64(len(d.Name)*len(d.Name)) * 7_340_032
		for _, l := range d.Logins {
			usage.Open[l.User] = min(len(l.User)/2, l.Limit)
		}
	}
	return usage, nil
}
