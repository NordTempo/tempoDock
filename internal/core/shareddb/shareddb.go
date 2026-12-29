// Package shareddb connects projects to databases several of them can use
// (docs/decisions/2026-12-23-shared-databases.md). A shared database is a
// database service whose server holds one database per project, and more
// logins to one when projects use the same tables. The store says who is
// connected; Sync makes the server and its networks match.
//
// Core authorizes, audits and says where a server is (Host); a Service
// never sees an Actor.
package shareddb

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	// DefaultLimit is how many connections a project may have open at
	// once when nobody says.
	DefaultLimit = 10
	// kept is how many of the server's connections stay Dock's own: its
	// backups, the Data tab and this package.
	kept = 10
	// Run tries a server again that couldn't be brought up to date after
	// retryMin, then ever less often, to every retryMax.
	retryMin = time.Second
	retryMax = time.Minute
)

// Server is a running shared database, as its superuser reaches it.
type Server struct {
	Engine    data.Sharer
	Target    data.Target
	Owner     data.Credentials
	Runtime   node.Runtime
	Container string
}

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Service finds a service by its ID.
	Service(ctx context.Context, id int64) (scope.Service, error)
	// Open says how a shared database's server is reached. Its error is
	// datapanel.ErrNotRunning when it isn't running.
	Open(ctx context.Context, svc scope.Service) (Server, error)
	// NameFree refuses a name that a service of the environment answers to,
	// though it is called something else.
	NameFree(ctx context.Context, q *store.Queries, env scope.Env, name string) error
	// Deleted records that a database nothing used any more is gone from
	// svc.
	Deleted(ctx context.Context, svc scope.Service, name string)
}

// Deps is what New needs.
type Deps struct {
	Store *store.Store
	Log   *slog.Logger
	Host  Host
	Box   *secrets.Box
	// Sealed is where a connection's password is kept, keyed by its
	// environment and name.
	Sealed secrets.Column
	// Install names the control plane in the labels of its networks.
	Install string
}

// place is a database inside a shared one's server.
type place struct {
	service int64
	name    string
}

// Service connects and disconnects projects. Make one with New, and keep
// Run and DropPreviews going.
type Service struct {
	Deps

	mu        sync.Mutex
	locks     map[int64]*sync.Mutex
	failing   map[int64]error
	taken     map[place]bool
	restoring map[int64]bool
	kick      chan struct{}
	ended     chan struct{}
}

// New returns a Service. Every shared database is brought up to date once
// Run starts.
func New(d Deps) *Service {
	return &Service{Deps: d, locks: map[int64]*sync.Mutex{}, failing: map[int64]error{}, taken: map[place]bool{}, restoring: map[int64]bool{}, kick: make(chan struct{}, 1), ended: make(chan struct{}, 1)}
}

// Run brings every shared database up to date, and tries again those that
// fail, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	ids, err := s.Store.ListSharedServices(ctx)
	if err != nil {
		s.Log.Error("list the shared databases", "err", err)
	}
	wait := retryMin
	for {
		for _, id := range ids {
			if err := s.Sync(ctx, id); err != nil && ctx.Err() == nil && !errors.Is(err, datapanel.ErrNotRunning) {
				s.Log.Warn("bring a shared database up to date", "service", id, "err", err)
			}
		}
		var again <-chan time.Time
		if ids = s.behind(); len(ids) > 0 {
			again = time.After(wait)
			wait = min(wait*2, retryMax)
		}
		select {
		case <-ctx.Done():
			return
		case <-again:
		case <-s.kick:
			wait = retryMin
		}
		ids = s.behind()
	}
}

func (s *Service) behind() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []int64
	for id := range s.failing {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Replaced has Run bring a shared database up to date, whose container is
// a new one: it is in no project's network yet, and may hold older data.
func (s *Service) Replaced(serviceID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failing[serviceID] = errors.New("it was started again and isn't connected yet")
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Trouble is why a shared database isn't up to date with who is connected
// to it, nil when it is.
func (s *Service) Trouble(serviceID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failing[serviceID]
}

func (s *Service) hold(serviceID int64) (release func()) {
	s.mu.Lock()
	l := s.locks[serviceID]
	if l == nil {
		l = &sync.Mutex{}
		s.locks[serviceID] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// Sync makes a shared database's server hold the databases and logins the
// store says, and its container join the connected projects' networks.
// Run tries again what fails.
func (s *Service) Sync(ctx context.Context, serviceID int64) error {
	release := s.hold(serviceID)
	defer release()
	err := s.sync(ctx, serviceID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil || store.IsNotFound(err) {
		delete(s.failing, serviceID)
		return nil
	}
	if s.failing[serviceID] == nil {
		select {
		case s.kick <- struct{}{}:
		default:
		}
	}
	s.failing[serviceID] = err
	return err
}

func (s *Service) sync(ctx context.Context, serviceID int64) error {
	svc, err := s.Host.Service(ctx, serviceID)
	if err != nil {
		return err
	}
	if svc.Svc.ArchivedAt != nil {
		return nil
	}
	conns, err := s.Store.ListDatabaseConnections(ctx, serviceID)
	if err != nil {
		return err
	}
	settled := s.settle(ctx, svc)
	if errors.Is(settled, datapanel.ErrNotRunning) {
		return settled
	}
	return errors.Join(settled, s.share(ctx, svc, conns))
}

// DropPreviews deletes what Discard couldn't and the databases of closed
// previews, and tries again those it can't, until ctx ends. It isn't part
// of Sync, as one may take minutes, which nobody else should wait for.
func (s *Service) DropPreviews(ctx context.Context) {
	wait := retryMin
	for {
		var again <-chan time.Time
		later, err := s.dropPreviews(ctx)
		if err != nil && ctx.Err() == nil {
			s.Log.Warn("delete databases that nothing uses any more", "err", err)
		}
		if err != nil || later {
			again = time.After(wait)
			wait = min(wait*2, retryMax)
		}
		select {
		case <-ctx.Done():
			return
		case <-again:
		case <-s.ended:
			wait = retryMin
		}
	}
}

// dropPreviews reports as later that someone else is deleting or restoring
// one now, which may fail.
func (s *Service) dropPreviews(ctx context.Context) (later bool, err error) {
	ended, err := s.Store.ListEndedPreviewDatabases(ctx)
	if err != nil {
		return false, err
	}
	var errs []error
	for _, d := range ended {
		release, ok := s.take(d.ServiceID, d.Name)
		if !ok {
			later = true
			continue
		}
		err := func() error {
			defer release()
			return s.dropPreview(ctx, d)
		}()
		if errors.Is(err, datapanel.ErrNotRunning) {
			// Run tries that until the server runs, which comes back here.
			_ = s.Sync(ctx, d.ServiceID)
		} else if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", d.Name, err))
		}
	}
	return later, errors.Join(errs...)
}

// dropPreview deletes d, whose name the caller took.
func (s *Service) dropPreview(ctx context.Context, d store.SharedDatabase) error {
	svc, err := s.Host.Service(ctx, d.ServiceID)
	if err != nil {
		return err
	}
	server, err := s.Host.Open(ctx, svc)
	if err != nil {
		return err
	}
	// After a share that began while the preview was open, and would make
	// the database again; later ones leave it out.
	s.hold(d.ServiceID)()
	// Someone else may have deleted it since, and the name be another's. As
	// long as its row is there, nobody else can have the name.
	ended, err := s.Store.ListEndedPreviewDatabases(ctx)
	if err != nil || !slices.ContainsFunc(ended, func(e store.SharedDatabase) bool { return e.ID == d.ID }) {
		return err
	}
	if err := server.Engine.DropShared(ctx, server.Target, server.Owner, d.Name); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	if err := s.Store.DeletePreviewDatabase(ctx, d.ID); err != nil {
		return err
	}
	s.Host.Deleted(ctx, svc, d.Name)
	return nil
}

// share makes svc's server and networks what conns say.
func (s *Service) share(ctx context.Context, svc scope.Service, conns []store.ListDatabaseConnectionsRow) error {
	// The ended ones first: dropPreview can delete a row in between, and
	// what is only in the second list would be made again.
	ended, err := s.Store.ListEndedPreviewDatabases(ctx)
	if err != nil {
		return err
	}
	databases, err := s.Store.ListSharedDatabases(ctx, svc.Svc.ID)
	if err != nil {
		return err
	}
	databases = slices.DeleteFunc(databases, func(d store.SharedDatabase) bool {
		return slices.ContainsFunc(ended, func(e store.SharedDatabase) bool { return e.ID == d.ID })
	})
	limits := limitsOf(svc.Svc, conns)
	plan := make([]data.SharedDatabase, len(databases))
	for i, d := range databases {
		plan[i] = data.SharedDatabase{Name: d.Name, Extensions: extensions[apitypes.Template(svc.Svc.Template)]}
		for _, c := range conns {
			if c.DatabaseConnection.DatabaseID != d.ID {
				continue
			}
			password, err := s.password(c.DatabaseConnection)
			if err != nil {
				return err
			}
			access, limit := data.SharedAccess(c.DatabaseConnection.Access), limits[c.DatabaseConnection.ID]
			if old := c.DatabaseConnection.OldLogin; old != "" {
				password, err := s.oldPassword(ctx, c.DatabaseConnection)
				if err != nil {
					return err
				}
				plan[i].Logins = append(plan[i].Logins, data.SharedLogin{User: old, Password: password, Access: access, Limit: limit.old})
			}
			plan[i].Logins = append(plan[i].Logins, data.SharedLogin{User: c.DatabaseConnection.Login, Password: password, Access: access, Limit: limit.now})
		}
	}
	server, err := s.Host.Open(ctx, svc)
	if err != nil {
		return err
	}
	if len(ended) > 0 {
		select {
		case s.ended <- struct{}{}:
		default:
		}
	}
	return errors.Join(
		server.Engine.Share(ctx, server.Target, server.Owner, plan),
		s.join(ctx, svc, server, conns),
	)
}

// extensions are created in each new database of a template's server.
var extensions = map[apitypes.Template][]string{apitypes.TemplatePgvector: {"vector"}}

// Join puts svc's container on rt in the networks of the projects connected
// to it, for a move to another server: they start there before the store
// says any of them is there.
func (s *Service) Join(ctx context.Context, svc scope.Service, rt node.Runtime, container string) error {
	conns, err := s.Store.ListDatabaseConnections(ctx, svc.Svc.ID)
	if err != nil {
		return err
	}
	return s.join(ctx, svc, Server{Runtime: rt, Container: container}, conns)
}

func (s *Service) join(ctx context.Context, svc scope.Service, server Server, conns []store.ListDatabaseConnectionsRow) error {
	var joins []node.NetworkJoin
	for _, c := range conns {
		if c.Environment.ServerID != svc.Env.ServerID {
			continue
		}
		network := scope.Env{Project: c.Project, Env: c.Environment}.Network()
		if i := slices.IndexFunc(joins, func(j node.NetworkJoin) bool { return j.Network == network }); i >= 0 {
			// Copies of connections to two servers can be to one.
			if !slices.Contains(joins[i].Aliases, c.DatabaseConnection.Host) {
				joins[i].Aliases = append(joins[i].Aliases, c.DatabaseConnection.Host)
			}
			continue
		}
		if err := server.Runtime.EnsureNetwork(ctx, network, node.Labels{
			ControlPlane: s.Install, Project: strconv.FormatInt(c.Project.ID, 10), Environment: strconv.FormatInt(c.Environment.ID, 10),
		}); err != nil {
			return fmt.Errorf("the network of %s/%s: %w", c.Project.Name, c.Environment.Name, err)
		}
		joins = append(joins, node.NetworkJoin{Network: network, Aliases: []string{c.DatabaseConnection.Host}})
	}
	return server.Runtime.JoinNetworks(ctx, server.Container, joins)
}

func (s *Service) password(c store.DatabaseConnection) (string, error) {
	b, err := s.Box.Open(c.Password, s.Sealed.AAD(strconv.FormatInt(c.EnvironmentID, 10), c.Name))
	if err != nil {
		return "", fmt.Errorf("open the password of connection %s: %w", c.Name, err)
	}
	return string(b), nil
}

// oldPassword is the password of c's old login, "" while Renew makes the
// login that replaces it.
func (s *Service) oldPassword(ctx context.Context, c store.DatabaseConnection) (string, error) {
	sealed, err := s.Store.GetReplacedDatabasePassword(ctx, store.GetReplacedDatabasePasswordParams{ConnectionID: c.ID, Login: c.OldLogin})
	if store.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	c.Password = sealed
	return s.password(c)
}

// Offers are the keys of the variables a connection to svc offers
// (Variables).
func Offers(svc store.Service) map[string]bool {
	out := map[string]bool{}
	for k := range variables(store.ListEnvironmentConnectionsRow{Service: svc}, "") {
		out[k] = true
	}
	return out
}

func variables(row store.ListEnvironmentConnectionsRow, password string) map[string]string {
	c, database := row.DatabaseConnection, "DB"
	scheme, port, prefix := "postgres", dbtemplates.PostgresPort, "POSTGRES"
	if t := apitypes.Template(row.Service.Template); mysql(t) {
		scheme, port, prefix, database = "mysql", dbtemplates.All[t].Port, strings.ToUpper(string(t)), "DATABASE"
	}
	u := url.URL{Scheme: scheme, User: url.UserPassword(c.Login, password), Host: c.Host + ":" + strconv.Itoa(port), Path: "/" + row.Data}
	return map[string]string{
		"DATABASE_URL": u.String(), prefix + "_USER": c.Login, prefix + "_PASSWORD": password, prefix + "_" + database: row.Data,
	}
}

func mysql(t apitypes.Template) bool {
	return t == apitypes.TemplateMySQL || t == apitypes.TemplateMariaDB
}

// Variables are the variables an environment's connections offer its
// services, by connection name, as a database service of that name would:
// ${{main.DATABASE_URL}}.
func (s *Service) Variables(conns []store.ListEnvironmentConnectionsRow) (map[string]map[string]string, error) {
	out := make(map[string]map[string]string, len(conns))
	for _, row := range conns {
		password, err := s.password(row.DatabaseConnection)
		if err != nil {
			return nil, err
		}
		out[row.DatabaseConnection.Name] = variables(row, password)
	}
	return out, nil
}

// Usage is what a shared database's server holds and who has connections
// open now.
func (s *Service) Usage(ctx context.Context, svc scope.Service) (data.SharedUsage, error) {
	server, err := s.Host.Open(ctx, svc)
	if err != nil {
		return data.SharedUsage{}, err
	}
	return server.Engine.SharedUsage(ctx, server.Target, server.Owner)
}

// Request is a connection to make.
type Request struct {
	// Data is the database to use, one that exists. Empty makes one for
	// the project.
	Data string
	// Access is what the project may do in a database another one owns.
	// Default: read.
	Access apitypes.DatabaseAccess
	// Limit is how many connections it may have open. Default: DefaultLimit.
	Limit int
	By    string
	// Name is what variables call the connection; no other in the
	// environment may have it. Default: the shared database's name, with
	// Data's when that is taken.
	Name string

	host string
}

// Connect gives an environment a login to a shared database svc and
// brings the server up to date. When that fails nothing is left connected.
func (s *Service) Connect(ctx context.Context, svc scope.Service, to scope.Env, req Request) (store.DatabaseConnection, error) {
	var c store.DatabaseConnection
	var database string
	err := s.Store.Tx(ctx, func(q *store.Queries) (err error) {
		c, database, err = s.Add(ctx, q, svc, to, req)
		return err
	})
	if err != nil {
		return c, err
	}
	if err := s.SyncFor(ctx, svc.Svc.ID, database); err != nil {
		if uerr := s.undo(context.WithoutCancel(ctx), svc, c, req.Data == ""); uerr != nil {
			s.Log.Error("undo a connection to a shared database that failed", "database", svc.String(), "err", uerr)
		}
		if errors.Is(err, datapanel.ErrNotRunning) {
			return c, refuse(apitypes.CodeConflict, "%s isn't running; start it, then connect %s", svc.Svc.Name, to.Project.Name)
		}
		return c, fmt.Errorf("connect %s to %s: %w", to, svc.Svc.Name, err)
	}
	return c, nil
}

// Copy connects a copy of from's environment to svc, to a new and empty
// database of its own, under from's name, so that variables that use from
// work in the copy too. The server has it once Sync ran. A preview's goes
// with the preview.
func (s *Service) Copy(ctx context.Context, q *store.Queries, svc scope.Service, to scope.Env, from store.DatabaseConnection, by string) (store.DatabaseConnection, error) {
	c, _, err := s.Add(ctx, q, svc, to, Request{Limit: int(from.ConnectionLimit), By: by, Name: from.Name, host: from.Host})
	return c, err
}

// Add is Connect's part in the store. The server has the login once Sync
// ran. It answers with the database's name too.
func (s *Service) Add(ctx context.Context, q *store.Queries, svc scope.Service, to scope.Env, req Request) (c store.DatabaseConnection, database string, err error) {
	if req.Limit == 0 {
		req.Limit = DefaultLimit
	}
	for _, e := range []scope.Env{{Project: svc.Project, Env: svc.Env}, to} {
		if at, err := q.GetEnvironment(ctx, e.Env.ID); err != nil {
			return c, "", err
		} else if at.ServerID != e.Env.ServerID {
			return c, "", refuse(apitypes.CodeConflict, "%s moved to another server meanwhile; connect again", e)
		}
		if m, err := q.GetOpenEnvironmentMove(ctx, e.Env.ID); err == nil {
			what := "is moving to another server"
			if m.ToEnvironmentID != nil {
				what = "has services that move out of it or into it"
			}
			return c, "", refuse(apitypes.CodeConflict, "%s %s; connect once the move ends", e, what)
		} else if !store.IsNotFound(err) {
			return c, "", err
		}
	}
	conns, err := q.ListDatabaseConnections(ctx, svc.Svc.ID)
	if err != nil {
		return c, "", err
	}
	if err := hasRoom(svc.Svc, conns, req.Limit); err != nil {
		return c, "", err
	}
	databases, err := q.ListSharedDatabases(ctx, svc.Svc.ID)
	if err != nil {
		return c, "", err
	}
	var db store.SharedDatabase
	access := apitypes.DatabaseOwner
	if req.Data != "" && to.Env.Preview {
		return c, "", refuse(apitypes.CodeConflict, "%s is a pull request's: it gets a database of its own, not %s", to, req.Data)
	}
	if req.Data == "" {
		if db, err = q.CreateSharedDatabase(ctx, store.CreateSharedDatabaseParams{ServiceID: svc.Svc.ID, Name: freeName(to, databases), Preview: to.Env.Preview}); err != nil {
			return c, "", err
		}
	} else {
		i := slices.IndexFunc(databases, func(d store.SharedDatabase) bool { return d.Name == req.Data })
		if s.Busy(svc.Svc.ID, req.Data) {
			return c, "", beingChanged(req.Data)
		}
		if i < 0 {
			return c, "", refuse(apitypes.CodeNotFound, "%s holds no database named %s (`dock db connections %s` lists them)", svc.Svc.Name, req.Data, svc.Svc.Name)
		}
		if db = databases[i]; db.Preview {
			return c, "", refuse(apitypes.CodeConflict, "%s is a pull request's or what a failed move left: Dock deletes it", req.Data)
		}
		for _, o := range conns {
			if o.DatabaseConnection.DatabaseID != db.ID {
				continue
			}
			if o.DatabaseConnection.EnvironmentID == to.Env.ID {
				return c, "", refuse(apitypes.CodeConflict, "%s is already connected to %s", to, req.Data)
			}
			if o.DatabaseConnection.Access == string(apitypes.DatabaseOwner) {
				access = cmp.Or(req.Access, apitypes.DatabaseRead)
			}
		}
		if req.Access != "" && access == apitypes.DatabaseOwner {
			return c, "", refuse(apitypes.CodeConflict, "no project owns %s now, so %s would own it; connect without choosing what it may do if you want that", req.Data, to)
		}
	}
	name, host := req.Name, req.host
	if name == "" {
		if name, err = connectionName(ctx, q, svc.Svc.Name, db.Name, to); err != nil {
			return c, "", err
		}
	} else if err := nameFree(ctx, q, name, svc.Svc.ID, to); err != nil {
		return c, "", err
	}
	if err := s.Host.NameFree(ctx, q, to, name); err != nil {
		return c, "", err
	}
	if host == "" {
		host = name
		if i := slices.IndexFunc(conns, func(o store.ListDatabaseConnectionsRow) bool { return o.DatabaseConnection.EnvironmentID == to.Env.ID }); i >= 0 {
			host = conns[i].DatabaseConnection.Host
		}
	}
	login, password, err := s.newLogin(svc, to, name)
	if err != nil {
		return c, "", err
	}
	c, err = q.CreateDatabaseConnection(ctx, store.CreateDatabaseConnectionParams{
		DatabaseID: db.ID, EnvironmentID: to.Env.ID, Name: name, Host: host, Access: string(access),
		Login: login, Password: password, ConnectionLimit: int64(req.Limit), CreatedBy: req.By,
	})
	return c, db.Name, err
}

func hasRoom(svc store.Service, conns []store.ListDatabaseConnectionsRow, more int) error {
	if left := ConnectionsLeft(svc, conns); more > left {
		return refuse(apitypes.CodeConflict, "%s has room for %d more connections, not %d: ask for fewer, or give another project fewer", svc.Name, left, more)
	}
	return nil
}

// SetLimit changes how many connections c may have open, once Sync ran.
func (s *Service) SetLimit(ctx context.Context, q *store.Queries, svc scope.Service, c store.DatabaseConnection, limit int) error {
	conns, err := q.ListDatabaseConnections(ctx, svc.Svc.ID)
	if err != nil {
		return err
	}
	if err := hasRoom(svc.Svc, conns, limit-int(c.ConnectionLimit)); err != nil {
		return err
	}
	return q.SetConnectionLimit(ctx, store.SetConnectionLimitParams{ConnectionLimit: int64(limit), ID: c.ID})
}

// newLogin makes up a login and a sealed password for an environment's
// connection to svc.
func (s *Service) newLogin(svc scope.Service, of scope.Env, connection string) (login string, password []byte, err error) {
	password, err = s.Box.Seal([]byte(rand.Text()+rand.Text()[:6]), s.Sealed.AAD(strconv.FormatInt(of.Env.ID, 10), connection))
	most := 32
	if mysql(apitypes.Template(svc.Svc.Template)) {
		// Its logins have at most 32 characters.
		most = 25
	}
	return fmt.Sprintf("%.*s_%s", most, roleName(of.Project), strings.ToLower(rand.Text()[:6])), password, err
}

// Renew gives connection id of of's a new login with a new password, and
// answers with the connection as it is then. The old login works until
// EndOld. While there is an old one it makes none.
func (s *Service) Renew(ctx context.Context, svc scope.Service, of scope.Env, id int64) (c store.DatabaseConnection, made bool, err error) {
	defer s.hold(svc.Svc.ID)()
	conns, err := s.Store.ListDatabaseConnections(ctx, svc.Svc.ID)
	if err != nil {
		return c, false, err
	}
	i := slices.IndexFunc(conns, func(o store.ListDatabaseConnectionsRow) bool { return o.DatabaseConnection.ID == id })
	if i < 0 {
		return c, false, refuse(apitypes.CodeConflict, "%s was disconnected from %s meanwhile", of, svc.Svc.Name)
	}
	was := conns[i].DatabaseConnection
	if was.OldLogin != "" {
		return was, false, nil
	}
	login, password, err := s.newLogin(svc, of, was.Name)
	if err != nil {
		return was, false, err
	}
	c = was
	c.OldLogin, c.Login, c.Password, c.PasswordSetAt = was.Login, login, password, new(time.Now().UTC())
	conns[i].DatabaseConnection = c
	// The server knows it before anything can deploy with it.
	err = s.share(ctx, svc, conns)
	if err == nil || othersOnly(err, conns[i].Data) {
		err = s.Store.Tx(ctx, func(q *store.Queries) error {
			if _, err := q.RenewDatabaseLogin(ctx, store.RenewDatabaseLoginParams{Login: login, Password: password, PasswordSetAt: c.PasswordSetAt, ID: id}); err != nil {
				return err
			}
			return q.AddReplacedDatabaseLogin(ctx, store.AddReplacedDatabaseLoginParams{ConnectionID: id, Login: was.Login, Password: was.Password})
		})
	}
	if err == nil {
		return c, true, nil
	}
	if errors.Is(err, datapanel.ErrNotRunning) {
		return was, false, refuse(apitypes.CodeConflict, "%s isn't running; start it first", svc.Svc.Name)
	}
	if uerr := s.sync(context.WithoutCancel(ctx), svc.Svc.ID); uerr != nil {
		s.Log.Warn("remove a new login that failed", "database", svc.String(), "login", login, "err", uerr)
		s.Replaced(svc.Svc.ID)
	}
	return was, false, fmt.Errorf("give %s a new password for %s: %w", of, svc.Svc.Name, err)
}

// EndOld ends the login c had before its latest new password, at the
// latest when the server starts. It reports false when that was done
// already.
func (s *Service) EndOld(ctx context.Context, serviceID int64, c store.DatabaseConnection) (bool, error) {
	n, err := s.Store.ForgetOldDatabaseLogin(ctx, store.ForgetOldDatabaseLoginParams{ID: c.ID, Login: c.OldLogin})
	if err != nil || n == 0 {
		return false, err
	}
	if err := s.Sync(ctx, serviceID); err != nil && !errors.Is(err, datapanel.ErrNotRunning) {
		return true, err
	}
	return true, nil
}

// Current replaces the logins that an environment's connections had before,
// and their passwords, with those they have; nil when there are none.
func (s *Service) Current(ctx context.Context, q *store.Queries, environmentID int64) (*strings.Replacer, error) {
	rows, err := q.ListReplacedDatabaseLogins(ctx, environmentID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	var pairs []string
	for _, r := range rows {
		now, err := s.password(r.DatabaseConnection)
		if err != nil {
			return nil, err
		}
		was := r.DatabaseConnection
		was.Password = r.Password
		old, err := s.password(was)
		if err != nil {
			return nil, err
		}
		pairs = append(pairs, r.Login, r.DatabaseConnection.Login, old, now)
	}
	return strings.NewReplacer(pairs...), nil
}

// DeleteData deletes a database of a shared one that no project is
// connected to.
func (s *Service) DeleteData(ctx context.Context, svc scope.Service, name string) error {
	release, ok := s.take(svc.Svc.ID, name)
	if !ok {
		return beingChanged(name)
	}
	defer release()
	return s.deleteData(ctx, svc, name, func(store.SharedDatabase) bool { return true })
}

// deleteData deletes the database called name, which the caller took, if
// it is the one meant.
func (s *Service) deleteData(ctx context.Context, svc scope.Service, name string, is func(store.SharedDatabase) bool) error {
	defer s.hold(svc.Svc.ID)()
	databases, err := s.Store.ListSharedDatabases(ctx, svc.Svc.ID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(databases, func(d store.SharedDatabase) bool { return d.Name == name && is(d) })
	if i < 0 {
		return refuse(apitypes.CodeNotFound, "%s holds no database named %s (`dock db connections %s` lists them)", svc.Svc.Name, name, svc.Svc.Name)
	}
	server, err := s.Host.Open(ctx, svc)
	if errors.Is(err, datapanel.ErrNotRunning) {
		return refuse(apitypes.CodeConflict, "%s isn't running; start it first", svc.Svc.Name)
	}
	if err != nil {
		return err
	}
	// After whoever is connecting now.
	err = s.Store.Tx(ctx, func(q *store.Queries) error {
		n, err := q.CountDataConnections(ctx, databases[i].ID)
		if err == nil && n > 0 {
			err = refuse(apitypes.CodeConflict, "%s is a project's: disconnect it first, or delete the project if it is archived", name)
		}
		return err
	})
	if err != nil {
		return err
	}
	if err := server.Engine.DropShared(ctx, server.Target, server.Owner, name); err != nil {
		return fmt.Errorf("delete %s from %s: %w", name, svc.Svc.Name, err)
	}
	return s.Store.DeleteUnusedSharedDatabase(context.WithoutCancel(ctx), databases[i].ID)
}

// Discard ends c, the only connection to the database called name, and
// deletes that. What fails here is in its error, and DropPreviews tries
// again, also after a restart. Nobody can connect to the database or
// restore it meanwhile, and one that is being restored stays, as data no
// project uses.
func (s *Service) Discard(ctx context.Context, svc scope.Service, c store.DatabaseConnection, name string) error {
	release, ok := s.take(svc.Svc.ID, name)
	if !ok {
		return errors.Join(beingChanged(name), s.disconnect(ctx, svc, c, false))
	}
	defer release()
	err := s.disconnect(ctx, svc, c, true)
	if derr := s.deleteData(ctx, svc, name, func(d store.SharedDatabase) bool { return d.ID == c.DatabaseID }); derr != nil {
		// It has DropPreviews try again, now or once the server runs.
		return errors.Join(err, derr, s.Sync(ctx, svc.Svc.ID))
	}
	s.Host.Deleted(context.WithoutCancel(ctx), svc, name)
	return err
}

func beingChanged(name string) error {
	return refuse(apitypes.CodeConflict, "%s is being restored or deleted; try again when that is done", name)
}

// take marks a database that is being deleted or restored: nobody can
// connect to it until release. It isn't ok while another has it.
func (s *Service) take(serviceID int64, name string) (release func(), ok bool) {
	at := place{serviceID, name}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.taken[at] {
		return nil, false
	}
	s.taken[at] = true
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.taken, at)
	}, true
}

// Busy reports whether a database is nobody's to use now.
func (s *Service) Busy(serviceID int64, name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.taken[place{serviceID, name}]
}

// Restore replaces what database name of a shared one holds. load fills
// into, a new and empty database, with what belongs to role; then it takes
// the place of the one there is, which goes on under the name Restore
// answers with, as data no project uses. When anything fails, all stays as
// it was. Run one at a time for a shared database.
func (s *Service) Restore(ctx context.Context, svc scope.Service, name string, load func(ctx context.Context, into, role string) error) (kept string, err error) {
	kept, err = s.replace(ctx, svc, name, load)
	ctx = context.WithoutCancel(ctx)
	// It takes in what was replaced, or deletes what was loaded. Run tries
	// again what fails here.
	if serr := s.Sync(ctx, svc.Svc.ID); serr != nil {
		s.Log.Warn("bring a shared database up to date after a restore", "database", svc.String(), "err", serr)
	}
	if err == nil {
		return kept, nil
	}
	// The server may have done it and lost the connection.
	databases, lerr := s.Store.ListSharedDatabases(ctx, svc.Svc.ID)
	if lerr == nil && slices.ContainsFunc(databases, func(d store.SharedDatabase) bool { return d.Name == kept }) {
		return kept, nil
	}
	if kept != "" {
		err = fmt.Errorf("%w (if %s turns up as data no project uses, it was restored after all)", err, kept)
	}
	return "", err
}

func (s *Service) replace(ctx context.Context, svc scope.Service, name string, load func(ctx context.Context, into, role string) error) (kept string, err error) {
	defer s.restore(svc.Svc.ID)()
	release, ok := s.take(svc.Svc.ID, name)
	if !ok {
		return "", beingChanged(name)
	}
	defer release()
	server, err := s.Host.Open(ctx, svc)
	if err != nil {
		return "", err
	}
	restorer, ok := server.Engine.(data.SharedRestorer)
	if !ok {
		return "", fmt.Errorf("%s can't restore one database of several", svc)
	}
	let := s.hold(svc.Svc.ID)
	into, role, err := restorer.BeginRestore(ctx, server.Target, server.Owner, data.SharedDatabase{Name: name, Extensions: extensions[apitypes.Template(svc.Svc.Template)]})
	let()
	if err != nil {
		return "", fmt.Errorf("make a database to restore %s into: %w", name, err)
	}
	if err := load(ctx, into, role); err != nil {
		return "", err
	}
	defer s.hold(svc.Svc.ID)()
	if server, err = s.Host.Open(ctx, svc); err != nil {
		return "", err
	}
	databases, err := s.Store.ListSharedDatabases(ctx, svc.Svc.ID)
	if err != nil {
		return "", err
	}
	base := fmt.Sprintf("%.40s_%s", name, time.Now().UTC().Format("20060102_1504"))
	kept = base
	for n := 2; slices.ContainsFunc(databases, func(d store.SharedDatabase) bool { return d.Name == kept }); n++ {
		kept = base + "_" + strconv.Itoa(n)
	}
	if err := restorer.FinishRestore(ctx, server.Target, server.Owner, name, kept); err != nil {
		return kept, fmt.Errorf("put the restored %s in its place: %w", name, err)
	}
	return kept, nil
}

// restore marks a shared database as being restored in part, until release.
func (s *Service) restore(serviceID int64) (release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restoring[serviceID] = true
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.restoring, serviceID)
	}
}

// settle makes the store and the server agree on the restores that ran:
// one that was cut short leaves nothing, and what a finished one replaced
// is in the store.
func (s *Service) settle(ctx context.Context, svc scope.Service) error {
	s.mu.Lock()
	restoring := s.restoring[svc.Svc.ID]
	s.mu.Unlock()
	if restoring {
		return nil
	}
	server, err := s.Host.Open(ctx, svc)
	if err != nil {
		return err
	}
	restorer, ok := server.Engine.(data.SharedRestorer)
	if !ok {
		return nil
	}
	kept, serr := restorer.SettleRestores(ctx, server.Target, server.Owner)
	databases, err := s.Store.ListSharedDatabases(ctx, svc.Svc.ID)
	if err != nil {
		return err
	}
	for _, name := range kept {
		if slices.ContainsFunc(databases, func(d store.SharedDatabase) bool { return d.Name == name }) {
			continue
		}
		if _, err := s.Store.CreateSharedDatabase(ctx, store.CreateSharedDatabaseParams{ServiceID: svc.Svc.ID, Name: name}); err != nil {
			return err
		}
	}
	if serr != nil {
		// It is about no project's database.
		return &data.SharedDatabaseError{Err: fmt.Errorf("clean up after a restore: %w", serr)}
	}
	return nil
}

// SyncFor is Sync that fails only when what it couldn't do is about one
// database, or about them all.
func (s *Service) SyncFor(ctx context.Context, serviceID int64, database string) error {
	if err := s.Sync(ctx, serviceID); err != nil && !othersOnly(err, database) {
		return err
	}
	return nil
}

// othersOnly reports whether err is only about databases other than name.
func othersOnly(err error, name string) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return !slices.ContainsFunc(joined.Unwrap(), func(e error) bool { return !othersOnly(e, name) })
	}
	about, ok := errors.AsType[*data.SharedDatabaseError](err)
	return ok && about.Database != name
}

func (s *Service) undo(ctx context.Context, svc scope.Service, c store.DatabaseConnection, made bool) error {
	err := s.Store.Tx(ctx, func(q *store.Queries) error {
		if err := q.DeleteDatabaseConnection(ctx, c.ID); err != nil || !made {
			return err
		}
		return q.DeleteUnusedSharedDatabase(ctx, c.DatabaseID)
	})
	if err == nil {
		_ = s.Sync(ctx, svc.Svc.ID)
	}
	return err
}

// Disconnect ends a connection: its password stops working and the server
// leaves the project's network. The data stays. When the server can't be
// reached now, both happen once it is.
func (s *Service) Disconnect(ctx context.Context, svc scope.Service, c store.DatabaseConnection) error {
	return s.disconnect(ctx, svc, c, false)
}

func (s *Service) disconnect(ctx context.Context, svc scope.Service, c store.DatabaseConnection, discard bool) error {
	databases, err := s.Store.ListSharedDatabases(ctx, svc.Svc.ID)
	if err != nil {
		return err
	}
	if err := s.Store.Tx(ctx, func(q *store.Queries) error {
		for _, name := range slices.Compact([]string{c.Name, c.Host}) {
			if err := q.CreateConnectionPlace(ctx, store.CreateConnectionPlaceParams{EnvironmentID: c.EnvironmentID, Name: name, Since: c.CreatedAt, LeftAt: time.Now().UTC()}); err != nil {
				return err
			}
		}
		if err := q.DeleteDatabaseConnection(ctx, c.ID); err != nil || !discard {
			return err
		}
		return q.DiscardSharedDatabase(ctx, c.DatabaseID)
	}); err != nil {
		return err
	}
	i := slices.IndexFunc(databases, func(d store.SharedDatabase) bool { return d.ID == c.DatabaseID })
	if i < 0 {
		return s.Sync(ctx, svc.Svc.ID)
	}
	return s.SyncFor(ctx, svc.Svc.ID, databases[i].Name)
}

// Users are the other projects connected to a service, as project or
// project/environment; none when it isn't a shared database.
func Users(ctx context.Context, q *store.Queries, svc scope.Service) ([]string, error) {
	if svc.Project.Kind != string(apitypes.ProjectDatabase) {
		return nil, nil
	}
	conns, err := q.ListDatabaseConnections(ctx, svc.Svc.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range conns {
		if name := (scope.Env{Project: c.Project, Env: c.Environment}).String(); !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

var maxConnectionsRe = regexp.MustCompile(`max[_-]connections=(\d+)`)

// MaxConnections is how many connections a database service's server
// takes, by its start command.
func MaxConnections(svc store.Service) int {
	if m := maxConnectionsRe.FindStringSubmatch(svc.StartCommand); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return n
		}
	}
	return 100
}

// ConnectionsLeft is how many connections a shared database can still
// give to projects, besides conns.
func ConnectionsLeft(svc store.Service, conns []store.ListDatabaseConnectionsRow) int {
	left := MaxConnections(svc) - kept
	for _, c := range conns {
		left -= int(c.DatabaseConnection.ConnectionLimit)
	}
	return max(left, 0)
}

type loginLimits struct{ now, old int }

// limitsOf are how many connections each connection's logins may have open.
// While an old login works beside the present one they share what the
// connection has, and what the server has left.
func limitsOf(svc store.Service, conns []store.ListDatabaseConnectionsRow) map[int64]loginLimits {
	two := 0
	for _, c := range conns {
		if c.DatabaseConnection.OldLogin != "" {
			two++
		}
	}
	out := map[int64]loginLimits{}
	for _, c := range conns {
		limit := int(c.DatabaseConnection.ConnectionLimit)
		l := loginLimits{now: limit}
		if c.DatabaseConnection.OldLogin != "" {
			both := min(2*limit, limit+ConnectionsLeft(svc, conns)/two)
			l = loginLimits{now: both - both/2, old: max(both/2, 1)}
		}
		out[c.DatabaseConnection.ID] = l
	}
	return out
}

func refuse(code apitypes.ErrorCode, format string, args ...any) error {
	return datapanel.Errorf(code, format, args...)
}

// serverNames are the databases the servers have of their own.
var serverNames = []string{"app", "postgres", "template0", "template1", "mysql", "sys", "information_schema", "performance_schema"}

// roleName is what a project's roles and databases start with. Postgres
// keeps names that start with pg_ for itself.
func roleName(p store.Project) string {
	if p.Name == "pg" {
		return "project-pg"
	}
	return p.Name
}

// freeName names a project's own database: the project, and its
// environment too when that is taken or a preview.
func freeName(to scope.Env, have []store.SharedDatabase) string {
	free := func(name string) bool {
		return !slices.Contains(serverNames, name) && !slices.ContainsFunc(have, func(d store.SharedDatabase) bool { return d.Name == name })
	}
	project := roleName(to.Project)
	if free(project) && !to.Env.Preview {
		return project
	}
	base := fmt.Sprintf("%.48s", project+"_"+to.Env.Name)
	name := base
	for n := 2; !free(name); n++ {
		name = base + "_" + strconv.Itoa(n)
	}
	return name
}

// Named reports whether a connection has a name in its environment, as the
// scope of its variables or as the server's address: no service may have it.
func Named(c store.DatabaseConnection, name string) bool { return c.Name == name || c.Host == name }

// nameFree refuses a name for a connection to a server that another in the
// environment has, or that is the address of another server there.
func nameFree(ctx context.Context, q *store.Queries, name string, serviceID int64, to scope.Env) error {
	conns, err := q.ListEnvironmentConnections(ctx, to.Env.ID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(conns, func(c store.ListEnvironmentConnectionsRow) bool {
		return c.DatabaseConnection.Name == name || c.DatabaseConnection.Host == name && c.Service.ID != serviceID
	}) {
		return refuse(apitypes.CodeConflict, "%s has a connection to a shared database that goes by %s; pick another name", to, name)
	}
	return nil
}

// ConnectionName is what to would call a connection to a new database in
// svc.
func ConnectionName(ctx context.Context, q *store.Queries, svc scope.Service, to scope.Env) (string, error) {
	databases, err := q.ListSharedDatabases(ctx, svc.Svc.ID)
	if err != nil {
		return "", err
	}
	return connectionName(ctx, q, svc.Svc.Name, freeName(to, databases), to)
}

// connectionName is what an environment calls a connection: the shared
// database's name, with the data's for a second one.
var nameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidName says whether a connection may have this name: it is an address
// in the project's network, and can be longer than a service's.
func ValidName(name string) bool { return nameRe.MatchString(name) }

func connectionName(ctx context.Context, q *store.Queries, server, database string, to scope.Env) (string, error) {
	svcs, err := q.ListServices(ctx, to.Env.ID)
	if err != nil {
		return "", err
	}
	conns, err := q.ListEnvironmentConnections(ctx, to.Env.ID)
	if err != nil {
		return "", err
	}
	taken := func(name string) bool {
		return slices.ContainsFunc(svcs, func(v store.Service) bool { return v.Name == name }) ||
			slices.ContainsFunc(conns, func(c store.ListEnvironmentConnectionsRow) bool { return Named(c.DatabaseConnection, name) })
	}
	if !taken(server) {
		return server, nil
	}
	name := strings.TrimRight(fmt.Sprintf("%.63s", server+"-"+strings.ReplaceAll(database, "_", "-")), "-")
	if taken(name) {
		return "", refuse(apitypes.CodeConflict, "%s has a service named %s and one named %s; rename or remove one first", to, server, name)
	}
	return name, nil
}
