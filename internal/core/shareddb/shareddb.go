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

// Service connects and disconnects projects. Make one with New, and keep
// Run going.
type Service struct {
	Deps

	mu      sync.Mutex
	locks   map[int64]*sync.Mutex
	failing map[int64]error
	kick    chan struct{}
}

// New returns a Service. Every shared database is brought up to date once
// Run starts.
func New(d Deps) *Service {
	return &Service{Deps: d, locks: map[int64]*sync.Mutex{}, failing: map[int64]error{}, kick: make(chan struct{}, 1)}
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
	databases, err := s.Store.ListSharedDatabases(ctx, serviceID)
	if err != nil {
		return err
	}
	conns, err := s.Store.ListDatabaseConnections(ctx, serviceID)
	if err != nil {
		return err
	}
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
			if old := c.DatabaseConnection.OldLogin; old != "" {
				plan[i].Logins = append(plan[i].Logins, data.SharedLogin{
					User:   old,
					Access: data.SharedAccess(c.DatabaseConnection.Access), Limit: int(c.DatabaseConnection.ConnectionLimit),
				})
			}
			plan[i].Logins = append(plan[i].Logins, data.SharedLogin{
				User: c.DatabaseConnection.Login, Password: password,
				Access: data.SharedAccess(c.DatabaseConnection.Access), Limit: int(c.DatabaseConnection.ConnectionLimit),
			})
		}
	}
	server, err := s.Host.Open(ctx, svc)
	if err != nil {
		return err
	}
	return errors.Join(
		server.Engine.Share(ctx, server.Target, server.Owner, plan),
		s.join(ctx, svc, server, conns),
	)
}

// extensions are created in each new database of a template's server.
var extensions = map[apitypes.Template][]string{apitypes.TemplatePgvector: {"vector"}}

func (s *Service) join(ctx context.Context, svc scope.Service, server Server, conns []store.ListDatabaseConnectionsRow) error {
	var joins []node.NetworkJoin
	for _, c := range conns {
		if c.Environment.ServerID != svc.Env.ServerID {
			continue
		}
		network := scope.Env{Project: c.Project, Env: c.Environment}.Network()
		if slices.ContainsFunc(joins, func(j node.NetworkJoin) bool { return j.Network == network }) {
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

// Variables are the variables an environment's connections offer its
// services, by connection name, as a Postgres service of that name would:
// ${{main.DATABASE_URL}}.
func (s *Service) Variables(conns []store.ListEnvironmentConnectionsRow) (map[string]map[string]string, error) {
	out := make(map[string]map[string]string, len(conns))
	for _, row := range conns {
		c := row.DatabaseConnection
		password, err := s.password(c)
		if err != nil {
			return nil, err
		}
		u := url.URL{Scheme: "postgres", User: url.UserPassword(c.Login, password), Host: c.Host + ":" + strconv.Itoa(dbtemplates.PostgresPort), Path: "/" + row.Data}
		out[c.Name] = map[string]string{
			"DATABASE_URL": u.String(), "POSTGRES_USER": c.Login, "POSTGRES_PASSWORD": password, "POSTGRES_DB": row.Data,
		}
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
}

// Connect gives an environment a login to a shared database svc and
// brings the server up to date. When that fails nothing is left connected.
func (s *Service) Connect(ctx context.Context, svc scope.Service, to scope.Env, req Request) (store.DatabaseConnection, error) {
	if req.Limit == 0 {
		req.Limit = DefaultLimit
	}
	var c store.DatabaseConnection
	var database string
	err := s.Store.Tx(ctx, func(q *store.Queries) error {
		conns, err := q.ListDatabaseConnections(ctx, svc.Svc.ID)
		if err != nil {
			return err
		}
		if left := ConnectionsLeft(svc.Svc, conns); req.Limit > left {
			return refuse(apitypes.CodeConflict, "%s has room for %d more connections, not %d: ask for fewer, or give another project fewer", svc.Svc.Name, left, req.Limit)
		}
		databases, err := q.ListSharedDatabases(ctx, svc.Svc.ID)
		if err != nil {
			return err
		}
		var db store.SharedDatabase
		access := apitypes.DatabaseOwner
		if req.Data == "" {
			if db, err = q.CreateSharedDatabase(ctx, store.CreateSharedDatabaseParams{ServiceID: svc.Svc.ID, Name: freeName(to, databases)}); err != nil {
				return err
			}
		} else {
			i := slices.IndexFunc(databases, func(d store.SharedDatabase) bool { return d.Name == req.Data })
			if i < 0 {
				return refuse(apitypes.CodeNotFound, "%s holds no database named %s (`dock db connections %s` lists them)", svc.Svc.Name, req.Data, svc.Svc.Name)
			}
			db = databases[i]
			for _, o := range conns {
				if o.DatabaseConnection.DatabaseID != db.ID {
					continue
				}
				if o.DatabaseConnection.EnvironmentID == to.Env.ID {
					return refuse(apitypes.CodeConflict, "%s is already connected to %s", to, req.Data)
				}
				if o.DatabaseConnection.Access == string(apitypes.DatabaseOwner) {
					access = cmp.Or(req.Access, apitypes.DatabaseRead)
				}
			}
			if req.Access != "" && access == apitypes.DatabaseOwner {
				return refuse(apitypes.CodeConflict, "no project owns %s now, so %s would own it; connect without choosing what it may do if you want that", req.Data, to)
			}
		}
		database = db.Name
		name, err := connectionName(ctx, q, svc.Svc.Name, db.Name, to)
		if err != nil {
			return err
		}
		host := name
		if i := slices.IndexFunc(conns, func(o store.ListDatabaseConnectionsRow) bool { return o.DatabaseConnection.EnvironmentID == to.Env.ID }); i >= 0 {
			host = conns[i].DatabaseConnection.Host
		}
		login, password, err := s.newLogin(to, name, fmt.Sprintf("%.32s_", roleName(to.Project)))
		if err != nil {
			return err
		}
		c, err = q.CreateDatabaseConnection(ctx, store.CreateDatabaseConnectionParams{
			DatabaseID: db.ID, EnvironmentID: to.Env.ID, Name: name, Host: host, Access: string(access),
			Login: login, Password: password, ConnectionLimit: int64(req.Limit), CreatedBy: req.By,
		})
		return err
	})
	if err != nil {
		return c, err
	}
	if err := s.Sync(ctx, svc.Svc.ID); err != nil && !othersOnly(err, database) {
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

// loginEnd is what tells a login from the others that start the same.
const loginEnd = 6

func loginStem(login string) string { return login[:max(len(login)-loginEnd, 0)] }

// LoginsLike are the logins in text that are login, or were the same
// connection's before a new password.
func LoginsLike(login, text string) []string {
	return regexp.MustCompile(regexp.QuoteMeta(loginStem(login))+fmt.Sprintf("[a-z2-7]{%d}", loginEnd)).FindAllString(text, -1)
}

// newLogin makes up a login that starts with stem, and a sealed password,
// for an environment's connection.
func (s *Service) newLogin(of scope.Env, connection, stem string) (login string, password []byte, err error) {
	password, err = s.Box.Seal([]byte(rand.Text()+rand.Text()[:6]), s.Sealed.AAD(strconv.FormatInt(of.Env.ID, 10), connection))
	return stem + strings.ToLower(rand.Text()[:loginEnd]), password, err
}

// Renew gives of's connection c a new login with a new password. The old
// one works until EndOld. It does nothing while there is an old one.
func (s *Service) Renew(ctx context.Context, svc scope.Service, of scope.Env, c store.DatabaseConnection) error {
	login, password, err := s.newLogin(of, c.Name, loginStem(c.Login))
	if err != nil {
		return err
	}
	n, err := s.Store.RenewDatabaseLogin(ctx, store.RenewDatabaseLoginParams{Login: login, Password: password, PasswordSetAt: new(time.Now().UTC()), ID: c.ID})
	if err != nil || n == 0 {
		return err
	}
	conns, err := s.Store.ListEnvironmentConnections(ctx, of.Env.ID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(conns, func(o store.ListEnvironmentConnectionsRow) bool { return o.DatabaseConnection.ID == c.ID })
	if i < 0 {
		return refuse(apitypes.CodeConflict, "%s was disconnected from %s meanwhile", of, svc.Svc.Name)
	}
	if err := s.Sync(ctx, svc.Svc.ID); err != nil && !othersOnly(err, conns[i].Data) {
		back := context.WithoutCancel(ctx)
		if uerr := s.Store.SetDatabaseLogin(back, store.SetDatabaseLoginParams{Login: c.Login, Password: c.Password, PasswordSetAt: c.PasswordSetAt, ID: c.ID}); uerr != nil {
			s.Log.Error("undo a new password for a shared database that failed", "database", svc.String(), "err", uerr)
		}
		_ = s.Sync(back, svc.Svc.ID)
		if errors.Is(err, datapanel.ErrNotRunning) {
			return refuse(apitypes.CodeConflict, "%s isn't running; start it first", svc.Svc.Name)
		}
		return fmt.Errorf("give %s a new password for %s: %w", of, svc.Svc.Name, err)
	}
	return nil
}

// EndOld ends the login c had before its latest new password.
func (s *Service) EndOld(ctx context.Context, serviceID int64, c store.DatabaseConnection) error {
	if err := s.Store.ForgetOldDatabaseLogin(ctx, store.ForgetOldDatabaseLoginParams{ID: c.ID, Login: c.OldLogin}); err != nil {
		return err
	}
	return s.Sync(ctx, serviceID)
}

// DeleteData deletes a database of a shared one that no project is
// connected to.
func (s *Service) DeleteData(ctx context.Context, svc scope.Service, name string) error {
	defer s.hold(svc.Svc.ID)()
	databases, err := s.Store.ListSharedDatabases(ctx, svc.Svc.ID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(databases, func(d store.SharedDatabase) bool { return d.Name == name })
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
	// Whoever connects from here on finds it gone.
	err = s.Store.Tx(ctx, func(q *store.Queries) error {
		n, err := q.CountDataConnections(ctx, databases[i].ID)
		if err != nil {
			return err
		}
		if n > 0 {
			return refuse(apitypes.CodeConflict, "%s is a project's: disconnect it first, or delete the project if it is archived", name)
		}
		return q.DeleteUnusedSharedDatabase(ctx, databases[i].ID)
	})
	if err != nil {
		return err
	}
	if err := server.Engine.DropShared(ctx, server.Target, server.Owner, name); err != nil {
		if _, uerr := s.Store.CreateSharedDatabase(context.WithoutCancel(ctx), store.CreateSharedDatabaseParams{ServiceID: svc.Svc.ID, Name: name}); uerr != nil {
			s.Log.Error("list a database again that wasn't deleted", "database", name, "err", uerr)
		}
		return fmt.Errorf("delete %s from %s: %w", name, svc.Svc.Name, err)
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
	if err := s.Store.DeleteDatabaseConnection(ctx, c.ID); err != nil {
		return err
	}
	return s.Sync(ctx, svc.Svc.ID)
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

var maxConnectionsRe = regexp.MustCompile(`max_connections=(\d+)`)

// MaxConnections is how many connections a Postgres service's server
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
		if c.DatabaseConnection.OldLogin != "" {
			left -= int(c.DatabaseConnection.ConnectionLimit)
		}
	}
	return max(left, 0)
}

func refuse(code apitypes.ErrorCode, format string, args ...any) error {
	return datapanel.Errorf(code, format, args...)
}

// serverNames are the databases a Postgres server has of its own.
var serverNames = []string{"app", "postgres", "template0", "template1"}

// roleName is what a project's roles and databases start with. Postgres
// keeps names that start with pg_ for itself.
func roleName(p store.Project) string {
	if p.Name == "pg" {
		return "project-pg"
	}
	return p.Name
}

// freeName names a project's own database: the project, and its
// environment too when that is taken.
func freeName(to scope.Env, have []store.SharedDatabase) string {
	free := func(name string) bool {
		return !slices.Contains(serverNames, name) && !slices.ContainsFunc(have, func(d store.SharedDatabase) bool { return d.Name == name })
	}
	project := roleName(to.Project)
	if free(project) {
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

// connectionName is what an environment calls a connection: the shared
// database's name, with the data's for a second one.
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
	name := fmt.Sprintf("%.63s", server+"-"+strings.ReplaceAll(database, "_", "-"))
	if taken(name) {
		return "", refuse(apitypes.CodeConflict, "%s has a service named %s and one named %s; rename or remove one first", to, server, name)
	}
	return name, nil
}
