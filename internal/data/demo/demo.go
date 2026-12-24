// Package demo has database engines for the fake runtime, whose
// databases nothing answers for.
package demo

import (
	"context"
	"slices"
	"sync"

	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/data/mysql"
	"github.com/NordTempo/tempoDock/internal/data/pg"
)

// sharing keeps shared databases in memory only, so projects can be
// connected to one.
type sharing struct {
	mu     sync.Mutex
	shared map[int64][]data.SharedDatabase
}

// The real engines, a level down so that sharing's methods go before theirs.
type (
	realPostgres struct{ *pg.Engine }
	realMySQL    struct{ *mysql.Engine }
)

type postgres struct {
	realPostgres
	sharing
}

type mySQL struct {
	realMySQL
	sharing
}

// New returns the engines for the fake runtime whose databases projects can
// share. Pass them to core.DataEngines.
func New() (_, _ data.Engine) {
	return &postgres{realPostgres: realPostgres{pg.New()}}, &mySQL{realMySQL: realMySQL{mysql.New()}}
}

// Share implements data.Sharer.
func (s *sharing) Share(_ context.Context, t data.Target, _ data.Credentials, plan []data.SharedDatabase) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shared == nil {
		s.shared = map[int64][]data.SharedDatabase{}
	}
	s.shared[t.ServiceID] = plan
	return nil
}

// DropShared implements data.Sharer.
func (s *sharing) DropShared(_ context.Context, t data.Target, _ data.Credentials, database string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if plan, ok := s.shared[t.ServiceID]; ok {
		s.shared[t.ServiceID] = slices.DeleteFunc(slices.Clone(plan), func(d data.SharedDatabase) bool { return d.Name == database })
	}
	return nil
}

// BeginRestore implements data.SharedRestorer.
func (e *postgres) BeginRestore(_ context.Context, _ data.Target, _ data.Credentials, database data.SharedDatabase) (into, role string, err error) {
	return database.Name + data.RestoringSuffix, data.SharedOwnerRole(database.Name), nil
}

// FinishRestore implements data.SharedRestorer.
func (e *postgres) FinishRestore(context.Context, data.Target, data.Credentials, string, string) error {
	return nil
}

// SettleRestores implements data.SharedRestorer.
func (e *postgres) SettleRestores(context.Context, data.Target, data.Credentials) ([]string, error) {
	return nil, nil
}

type hold struct{}

func (hold) Settings(context.Context) ([]data.Setting, error) { return nil, nil }
func (hold) ReadOnly(context.Context) (data.Rest, error)      { return data.Rest{}, nil }
func (hold) End()                                             {}

// Hold implements data.Holder.
func (e *postgres) Hold(context.Context, data.Target, data.Credentials) (data.Hold, error) {
	return hold{}, nil
}

// TrySettings implements data.Holder.
func (e *postgres) TrySettings(context.Context, data.Target, data.Credentials, []data.Setting) error {
	return nil
}

// PutRest implements data.Holder.
func (e *postgres) PutRest(context.Context, data.Target, data.Credentials, data.Rest) error {
	return nil
}

// Writable implements data.Holder.
func (e *postgres) Writable(context.Context, data.Target, data.Credentials) error { return nil }

// SharedUsage implements data.Sharer, with numbers made up from the names.
func (s *sharing) SharedUsage(_ context.Context, t data.Target, _ data.Credentials) (data.SharedUsage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	usage := data.SharedUsage{Bytes: map[string]int64{}, Open: map[string]int{}}
	for _, d := range s.shared[t.ServiceID] {
		usage.Bytes[d.Name] = int64(len(d.Name)*len(d.Name)) * 7_340_032
		for _, l := range d.Logins {
			usage.Open[l.User] = min(len(l.User)/2, l.Limit)
		}
	}
	return usage, nil
}
