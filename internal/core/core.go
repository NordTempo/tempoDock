// Package core is the platform's domain logic: projects, environments,
// services, variables, releases and the deploy state machine, domains, auth
// and audit. It talks to SQLite through internal/store and to servers only
// through node.Runtime; it knows nothing about HTTP or Docker.
//
// Every exported operation takes the calling Actor and checks permissions
// itself, so the API (and anything else) can't forget to.
package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/NordTempo/tempoDock/internal/acmedns"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/alerts/channels"
	"github.com/NordTempo/tempoDock/internal/core/backupcheck"
	"github.com/NordTempo/tempoDock/internal/core/backupmove"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/backupsched"
	"github.com/NordTempo/tempoDock/internal/core/builders"
	"github.com/NordTempo/tempoDock/internal/core/certificates"
	"github.com/NordTempo/tempoDock/internal/core/claims"
	"github.com/NordTempo/tempoDock/internal/core/dnsconn"
	"github.com/NordTempo/tempoDock/internal/core/drill"
	"github.com/NordTempo/tempoDock/internal/core/email"
	"github.com/NordTempo/tempoDock/internal/core/errorissues"
	"github.com/NordTempo/tempoDock/internal/core/hostcerts"
	"github.com/NordTempo/tempoDock/internal/core/images"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/logdrains"
	"github.com/NordTempo/tempoDock/internal/core/outgoing"
	"github.com/NordTempo/tempoDock/internal/core/perms"
	"github.com/NordTempo/tempoDock/internal/core/pitr"
	"github.com/NordTempo/tempoDock/internal/core/registryupkeep"
	"github.com/NordTempo/tempoDock/internal/core/repohost"
	"github.com/NordTempo/tempoDock/internal/core/restore"
	"github.com/NordTempo/tempoDock/internal/core/scans"
	"github.com/NordTempo/tempoDock/internal/core/shareddb"
	"github.com/NordTempo/tempoDock/internal/core/sites"
	"github.com/NordTempo/tempoDock/internal/core/sitewatch"
	"github.com/NordTempo/tempoDock/internal/core/sso"
	"github.com/NordTempo/tempoDock/internal/core/status"
	"github.com/NordTempo/tempoDock/internal/core/status/hooks"
	"github.com/NordTempo/tempoDock/internal/core/updates"
	"github.com/NordTempo/tempoDock/internal/core/uptime"
	"github.com/NordTempo/tempoDock/internal/core/volumelocks"
	"github.com/NordTempo/tempoDock/internal/core/vulns"
	"github.com/NordTempo/tempoDock/internal/cpbackup"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/data/clickhouse"
	"github.com/NordTempo/tempoDock/internal/data/libsql"
	"github.com/NordTempo/tempoDock/internal/data/mongo"
	"github.com/NordTempo/tempoDock/internal/data/mysql"
	"github.com/NordTempo/tempoDock/internal/data/pg"
	"github.com/NordTempo/tempoDock/internal/data/redis"
	"github.com/NordTempo/tempoDock/internal/dnsprovider"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/update"
	"github.com/NordTempo/tempoDock/internal/version"
)

const stopTimeout = 30 * time.Second

// DefaultCutoverDrain is how long the old container keeps running after
// routes switch to a new release. Existing proxy connections (HTTP/2
// keep-alive) can use the old upstream until Caddy's 10s grace period
// closes them.
const DefaultCutoverDrain = 12 * time.Second

// Options are Core's dependencies.
type Options struct {
	Config  config.Config
	Store   *store.Store
	Secrets *secrets.Box
	// Runtime is the local server's node runtime. It may be nil for
	// commands that only touch the database (e.g. admin bootstrap).
	Runtime node.Runtime
	// Registry is the platform registry; nil means none (see Registry).
	// Remote servers are plugged in with SetNodes.
	Registry Registry
	Logger   *slog.Logger
	// DataEngines are the database panel's engines (ADR 0016), one per
	// kind; nil uses Postgres, MySQL and Redis (internal/data/pg,
	// data/mysql, data/redis).
	DataEngines []data.Engine
	// CutoverDrain overrides DefaultCutoverDrain when positive (tests use
	// a tiny value).
	CutoverDrain time.Duration
	// UptimeSecond, when positive, is how long a second of an uptime
	// check's interval lasts (ADR 0055), so tests probe every few
	// milliseconds.
	UptimeSecond time.Duration
	// ScanQuiet, when positive, replaces [scan] quiet_seconds: how long
	// nothing may be busy before an image scan starts (ADR 0074), so
	// tests don't wait a minute.
	ScanQuiet time.Duration
	// PasswordCost, when positive, is the bcrypt cost of new password
	// hashes instead of bcrypt.DefaultCost; tests use bcrypt.MinCost so
	// creating and logging in users doesn't take ~50 ms each.
	PasswordCost int
	// GitHubAPI overrides the GitHub REST API's base URL
	// (https://api.github.com) for push-to-deploy; tests point it at a
	// fake.
	GitHubAPI string
	// CloudflareAPI overrides Cloudflare's API base URL (ADR 0036); tests
	// point it at a fake.
	CloudflareAPI string
	// DNSProviderAPI overrides every DNS provider's API base URL, and
	// NewDNSProvider how one is made (ADR 2026-12-16-dns-providers);
	// tests point them at fakes.
	DNSProviderAPI string
	NewDNSProvider func(dnsprovider.Kind, dnsprovider.Credentials) (dnsprovider.Provider, error)
	// OTLPPort is the port containers on the control plane's own server
	// reach its trace ingest on, 0 when they can't; nil is the config's.
	OTLPPort *int
	// FirewallApplied reports whether the app firewall's rules are in on
	// the control plane's own server (firewall.Applied); Start asks once
	// and raises an alert when they aren't. Nil where no firewall is
	// expected (the fake runtime, a daemon outside systemd): no alert.
	FirewallApplied func() (bool, error)
	// ConfigPath is the daemon config file, archived by the control
	// plane's own backup (ADR 0021); empty leaves it out.
	ConfigPath string
	// Recovery puts the control plane in recovery mode (ADR 0098): the
	// data dir's recovery file, read by `dock serve`. Nil is the normal
	// mode.
	Recovery *cpbackup.Recovery
	// Updates is the release source (ADR 0028); nil uses [updates] in
	// Config. UpdaterUnit overrides update.PathUnit, whose existence says
	// the updater is installed. Tests set both.
	Updates     update.Source
	UpdaterUnit string
	// ObtainCertificate gets a base domain's wildcard certificate (ADR
	// 0090) and WaitTXT waits for its challenge records to be visible;
	// nil uses acmedns. ACMEClient talks to the CA; nil is
	// http.DefaultClient. Tests stand in for the CA.
	ObtainCertificate func(context.Context, acmedns.Request) (acmedns.Certificate, error)
	WaitTXT           func(ctx context.Context, zone, name string, values []string) error
	ACMEClient        *http.Client
	// LookupTXT looks up a name's TXT records, for custom domain
	// verification (ADR 0042); nil uses the system resolver. Tests answer
	// from a map.
	LookupTXT func(ctx context.Context, name string) ([]string, error)
	// LookupIP resolves a hostname, to tell whether a new domain is
	// public before Dock adds an uptime check for it (ADR 0059) and
	// whether servers may pull from a registry (checkRegistry); nil uses
	// the system resolver.
	LookupIP func(ctx context.Context, host string) ([]netip.Addr, error)
}

// Core is the control plane.
type Core struct {
	replays replayers
	cfg     config.Config

	configPath string

	firewallApplied func() (bool, error)
	otlp            *int
	store           *store.Store
	box             *secrets.Box
	rt              node.Runtime
	nodes           Nodes
	reg             Registry
	log             *slog.Logger
	bus             *bus

	renameMu sync.Mutex

	setupMu sync.Mutex

	localID  int64
	localNow atomic.Pointer[string]
	drain    time.Duration

	install string

	serversMu sync.Mutex
	servers   map[int64]*serverState

	regUpkeep *registryupkeep.Service

	domainKick chan struct{}

	addressVarsMu sync.Mutex
	addressVars   map[int64]addressVar

	checksMu sync.Mutex
	checks   map[int64]domainCheck

	checking map[int64]chan struct{}

	routed map[string]bool

	composeMu      sync.Mutex
	composeSyncing map[int64]chan struct{}
	composeWorkers map[int64]*bool

	lookupTXT func(ctx context.Context, name string) ([]string, error)

	lookupIP func(ctx context.Context, host string) ([]netip.Addr, error)

	pulls egress.Guard

	// routeLocks has a server's route applies take turns, each from
	// reading the rows to the server's answer, so an older table never
	// replaces a newer one.
	routeLocks serverLocks

	routesFailed routesFailed

	statusMu sync.Mutex
	status   map[int64]storedStatus

	statusSets uint64

	removing map[string]chan struct{}

	health healthWatch

	loginLimit    *httpkit.LoginLimiter
	bcryptSem     chan struct{}
	bcryptWaiting atomic.Int32

	passwordCost int

	stats *statsState
	week  weekReader

	alerts       *alertEngine
	alerting     *alerts.Service
	channels     *channels.Service
	sitewatch    *sitewatch.Service
	sites        *sites.Service
	jobrun       *jobrun.Runner
	backupChecks *backupcheck.Service
	backupSched  *backupsched.Service
	backupRun    *backuprun.Service
	restores     *restore.Service
	drills       *drill.Service
	backupMove   *backupmove.Service
	retention    *retention

	heartbeat heartbeat

	logDrains *drainManager

	errorIssues *errorissues.Service

	cliLogins *cliLogins

	streams streamCounts

	access accessWatch

	ceremonies   *ceremonies
	operators2FA atomic.Bool

	demoReady atomic.Bool

	routesChanged atomic.Uint64

	sso      sso.Client
	ssoFlows *ceremonies

	data  []data.Engine
	panel *dataPanel

	tunnels tunnelSet

	backups backupState
	claims  *claims.Set

	recovery atomic.Pointer[cpbackup.Recovery]

	recoveryRun recoveryRun
	pitr        *pitr.Service

	volumes *volumelocks.Locks
	cut     map[int64]cutRestore

	runs runState

	execTickets execTickets
	hostShells  hostShells

	deploys deployRuns

	builders *builders.Service
	images   *images.Service

	uptime      *uptime.Service
	outgoing    *outgoing.Service
	shared      *shareddb.Service
	pages       *status.Service
	statusHooks *hooks.Service

	sleep sleepState

	jobs  jobState
	scans *scans.Service
	vulns *vulns.Service

	enforceGrants atomic.Bool

	agentRules sync.Map
	rulesGen   atomic.Int64
	email      *email.Service
	// moves holds the environment moves being driven (ADR 0053).
	moves moveState
	// fwd holds the listeners of moved services' forwards (ADR 0063).
	fwd forwardState
	// drains are the server drains being driven (ADR 0063).
	drains serverDrainState

	uploadsMu sync.Mutex
	uploads   map[int64]int64

	envDeletes sync.Map
	// renaming has the ID of every environment a service is renamed in.
	renaming sync.Map

	git gitState

	previews previewState

	analytics analyticsState

	traces tracesState

	statusPages statusState
	// maint is the status pages' maintenance windows (ADR 0073).
	maint status.Maintenance

	updates *updates.Service

	address atomic.Pointer[string]

	cf cfState

	dnsConns *dnsconn.Service

	wild wildState

	certs     *certificates.Service
	hostCerts *hostcerts.Service

	obtain   func(context.Context, acmedns.Request) (acmedns.Certificate, error)
	waitTXT  func(ctx context.Context, zone, name string, values []string) error
	acmeHTTP *http.Client

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	diskReads singleflight.Group
	disk      diskState
	inventory inventoryState
	// hostChecks is when each server last checked its host (ADR 0109).
	hostChecks hostCheckState
}

func checkRuntime(rt node.Runtime) error {
	if rt == nil {
		return nil
	}
	if v := reflect.ValueOf(rt); v.Kind() == reflect.Pointer && v.IsNil() {
		return fmt.Errorf("core: the runtime is a nil %T", rt)
	}
	if l, ok := rt.(node.Local); ok {
		if m := l.Missing(); len(m) > 0 {
			return fmt.Errorf("core: the local runtime has no %s", strings.Join(m, ", "))
		}
	}
	return nil
}

// DataEngines are the database panel's engines, with the given ones for
// Postgres and MySQL.
func DataEngines(postgres, mysql data.Engine) []data.Engine {
	return []data.Engine{postgres, mysql, redis.New(), mongo.New(), libsql.New(), clickhouse.New()}
}

// New creates the control plane and makes sure the local server is
// registered. Call Start to recover state and begin background work.
func New(ctx context.Context, o Options) (*Core, error) {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if err := checkRuntime(o.Runtime); err != nil {
		return nil, err
	}
	shadowLog.Store(o.Logger)
	for _, dir := range []string{"builds", "uploads", "requests", "sboms"} {
		if err := os.MkdirAll(filepath.Join(o.Config.DataDir, dir), 0o700); err != nil {
			return nil, err
		}
	}
	c := &Core{
		cfg:             o.Config,
		configPath:      o.ConfigPath,
		firewallApplied: o.FirewallApplied,
		otlp:            o.OTLPPort,
		store:           o.Store,
		box:             o.Secrets,
		rt:              o.Runtime,
		reg:             o.Registry,
		stats:           newStatsState(),
		alerts:          newAlertEngine(o.Config.Network.AllowPrivate),
		logDrains:       newDrainManager(),
		retention:       newRetention(),
		log:             o.Logger,
		bus:             newBus(),
		servers:         map[int64]*serverState{},
		domainKick:      make(chan struct{}, 1),
		checks:          map[int64]domainCheck{},
		addressVars:     map[int64]addressVar{},
		checking:        map[int64]chan struct{}{},
		composeSyncing:  map[int64]chan struct{}{},
		composeWorkers:  map[int64]*bool{},
		lookupTXT:       o.LookupTXT,
		lookupIP:        o.LookupIP,
		status:          map[int64]storedStatus{},
		removing:        map[string]chan struct{}{},
		health:          newHealthWatch(),
		uploads:         map[int64]int64{},
		loginLimit:      httpkit.NewLoginLimiter(),
		bcryptSem:       make(chan struct{}, 2),
		cliLogins:       newCLILogins(),
		streams:         streamCounts{perSession: o.Config.Demo.Enabled()},
		ceremonies:      newCeremonies(),
		sso:             sso.New(),
		ssoFlows:        newCeremonies(),
		backups:         newBackupState(),
		claims:          claims.New(),
		runs:            runState{running: map[int64]int{}, oneOff: map[int64]int{}, ended: map[int64]chan struct{}{}},
		jobs:            newJobState(),
		moves:           newMoveState(),
		fwd:             newForwardState(),
		routesFailed:    routesFailed{after: routesRetryAfter, servers: map[int64]*routesRetry{}},
		drains:          newServerDrainState(),
		drain:           DefaultCutoverDrain,
		data:            o.DataEngines,
		git:             newGitState(),
		previews:        newPreviewState(),
		cf:              newCFState(o.CloudflareAPI),
		wild:            newWildState(),
		obtain:          o.ObtainCertificate,
		waitTXT:         o.WaitTXT,
		acmeHTTP:        o.ACMEClient,
	}
	if c.obtain == nil {
		c.obtain = acmedns.Obtain
	}
	if c.waitTXT == nil {
		c.waitTXT = acmedns.WaitTXT
	}
	if c.data == nil {
		c.data = DataEngines(pg.New(), mysql.New())
	}
	if c.lookupTXT == nil {
		c.lookupTXT = net.DefaultResolver.LookupTXT
	}
	c.pulls.What, c.pulls.Private, c.pulls.Allow = "image pulls", true, o.Config.Network.AllowPrivate
	c.git.hosts.What, c.git.hosts.Private, c.git.hosts.Allow = "git hosts", true, o.Config.Network.AllowPrivate
	c.git.github = repohost.NewGitHub(c.repoDeps(), o.GitHubAPI)
	c.git.hostClient = repohost.HTTPClient(&c.git.hosts)
	if c.lookupIP == nil {
		c.lookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	c.panel = newDataPanel(c)
	if o.CutoverDrain > 0 {
		c.drain = o.CutoverDrain
	}
	c.backupSched = backupsched.New(backupsched.Deps{Store: c.store, Log: c.log, Host: backupSchedHost{c}, Claims: c.claims})
	c.alerting = alerts.New(alerts.Deps{Store: c.store, Log: c.log, Host: alertsHost{c}, Settle: time.Duration(c.cfg.Alerts.SettleMinutes) * time.Minute})
	c.dnsConns = dnsconn.New(dnsconn.Deps{
		Store: c.store, Log: c.log, Host: dnsHost{c}, Box: c.box, Sealed: sealedDNSCredentials,
		NewProvider: o.NewDNSProvider, API: o.DNSProviderAPI, Go: c.goCounted, Safely: c.safely,
	})
	c.errorIssues = errorissues.New(errorissues.Deps{Store: c.store, Log: c.log, Host: errorIssuesHost{c}, Alerts: c.alerting})
	c.uptime = uptime.New(uptime.Deps{Store: c.store, Log: c.log, Host: uptimeHost{c}, Alerts: c.alerting, Local: c.rt, Second: o.UptimeSecond})
	c.outgoing = outgoing.New(outgoing.Deps{Store: c.store, Alerts: c.alerting, Host: outgoingHost{c}})
	c.pages = status.New(status.Deps{Store: c.store, Host: pagesHost{c}, Uptime: c.uptime})
	c.passwordCost = bcrypt.DefaultCost
	if o.PasswordCost > 0 {
		c.passwordCost = o.PasswordCost
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	c.logDrains.svc = logdrains.New(logdrains.Deps{
		Log: c.log, Allow: o.Config.Network.AllowPrivate, BatchWait: drainBatchWait, Ctx: c.ctx, Go: c.goCounted, Safely: c.safely,
	})
	c.channels = channels.New(channels.Deps{
		Store: c.store, Log: c.log, Host: channelsHost{c}, Alerts: c.alerting, Box: c.box, Sealed: sealedAlertChannel,
		Platform: channels.Egress{Guard: &c.alerts.guard, Client: c.alerts.client},
		Org:      channels.Egress{Guard: &c.alerts.orgGuard, Client: c.alerts.orgClient},
		Ctx:      c.ctx, Go: c.goCounted, Safely: c.safely, Backoff: deliveryBackoff, GroupWindow: groupWindow,
	})
	c.email = email.New(email.Deps{
		Store: c.store, Log: c.log, Host: emailHost{c}, Box: c.box,
		SealedPassword: sealedEmailPassword, SealedBody: sealedEmailBody, Channels: c.channels,
		Ctx: c.ctx, Go: c.goCounted, Safely: c.safely,
	})
	src := o.Updates
	if src == nil {
		src = update.NewSource(o.Config.Updates.Source, o.Config.Updates.TokenFile)
	}
	c.certs = certificates.New(certificates.Deps{
		Store: c.store, Log: c.log, Host: certsHost{c}, Alerts: c.alerting, Box: c.box, Sealed: sealedCertificateKey, Retry: hostcerts.RetryMin,
	})
	c.hostCerts = hostcerts.New(hostcerts.Deps{
		Store: c.store, Log: c.log, Host: hostCertsHost{c}, Alerts: c.alerting, Box: c.box, Sealed: sealedDomainCertKey,
	})
	c.updates = updates.New(updates.Deps{
		Store: c.store, Log: c.log, Host: updatesHost{c}, Alerts: c.alerting, DataDir: c.cfg.DataDir,
		Source: src, PathUnit: o.UpdaterUnit, DrainWait: updateDrainWait, Ctx: c.ctx, Go: c.goCounted,
	})
	c.statusHooks = hooks.New(hooks.Deps{
		Store: c.store, Log: c.log, Pages: c.pages, PageURL: c.statusPageURL, Box: c.box, Sealed: sealedStatusHook,
		Client: c.alerts.orgClient, Backoff: deliveryBackoff, Timeout: deliveryTimeout, Ctx: c.ctx, Go: c.goCounted, Safely: c.safely,
	})
	c.sites = sites.New(sites.Deps{
		Store: c.store, Log: c.log, Host: sitesHost{c}, TrafficKept: trafficKeepHours * time.Second,
		GoGroup:      func(g *errgroup.Group, what string, fn func() error) { goGroup(g, c.log, what, fn) },
		AllowPrivate: o.Config.Network.AllowPrivate,
	})
	c.sitewatch = sitewatch.New(sitewatch.Deps{
		Store: c.store, Log: c.log, Alerts: c.alerting, Host: sitewatchHost{c}, RefreshEvery: liveRefreshEvery,
		Ctx: c.ctx, Go: c.goCounted, Safely: c.safely,
	})
	var err error
	if c.install, err = c.store.GetInstallID(ctx); err != nil {
		return nil, fmt.Errorf("read install ID: %w", err)
	}
	c.shared = shareddb.New(shareddb.Deps{Store: c.store, Log: c.log, Host: sharedHost{c}, Box: c.box, Sealed: sealedDatabasePassword, Install: c.install})
	registryHost := ""
	if c.reg != nil {
		registryHost = c.reg.Host()
	}
	c.images = images.New(images.Deps{
		Store: c.store, Log: c.log, Host: imagesHost{c}, Config: &c.cfg, Registry: registryHost,
		Pulls: &c.pulls, LookupIP: c.lookupIP, Ctx: c.ctx, Go: c.goCounted, Safely: c.safely,
	})
	c.builders = builders.New(builders.Deps{
		Store: c.store, Log: c.log, Host: buildersHost{c}, Registry: c.reg != nil, File: c.cfg.BuildKit, Ctx: c.ctx, Go: c.goCounted,
	})
	c.regUpkeep = registryupkeep.New(registryupkeep.Deps{
		Store: c.store, Log: c.log, Reg: c.reg, Host: upkeepHost{c}, Alerts: c.alerting,
		Install: c.install, KeepReleases: c.images.KeepReleases(), Ctx: c.ctx, Go: c.goCounted,
	})
	c.volumes = volumelocks.New(c.store, volumesHost{c})
	c.jobrun = jobrun.New(jobrun.Deps{
		Store: c.store, Host: jobrunHost{c}, Install: c.install,
		ResticImage: c.cfg.Backup.ResticImage, RcloneImage: c.cfg.Backup.RcloneImage,
	})
	c.backupRun = backuprun.New(backuprun.Deps{
		Store: c.store, Log: c.log, Host: backupRunHost{c}, Claims: c.claims, Jobs: c.jobrun,
		Install: c.install, ResticImage: c.cfg.Backup.ResticImage, Kick: c.backupSched.Kick,
	})
	c.restores = restore.New(restore.Deps{
		Store: c.store, Log: c.log, Host: restoreHost{c}, Alerts: c.alerting, Claims: c.claims, Locks: c.volumes, Jobs: c.jobrun, Runs: c.backupRun,
		Install: c.install, ResticImage: c.cfg.Backup.ResticImage, System: System.Name, Ctx: c.ctx, Go: c.goCounted,
		Caught: func(what string, fn func() error) error { return caughtErr(c.log, what, fn) },
	})
	c.drills = drill.New(drill.Deps{
		Store: c.store, Log: c.log, Host: drillHost{c}, Alerts: c.alerting, Claims: c.claims, Started: c.backups.started, System: System.Name,
	})
	c.pitr = pitr.New(pitr.Deps{
		Store: c.store, Log: c.log, Host: pitrHost{c}, Alerts: c.alerting, Claims: c.claims, Jobs: c.jobrun, Runs: c.backupRun,
		Install: c.install, System: System.Name, Kick: c.backupSched.Kick, Ctx: c.ctx, Go: c.goCounted, Safely: c.safely,
	})
	c.vulns = vulns.New(vulns.Deps{Store: c.store, Log: c.log, Alerts: c.alerting})
	c.scans = scans.New(scans.Deps{
		Store: c.store, Log: c.log, Host: scansHost{c}, Config: c.cfg.Scan, Tool: c.cfg.Backup.ResticImage,
		DataDir: c.cfg.DataDir, Install: c.install, Quiet: o.ScanQuiet, Ctx: c.ctx, Go: c.goCounted, Safely: c.safely,
	})
	if err := c.resealSecrets(ctx); err != nil {
		return nil, fmt.Errorf("bind sealed values to where they are stored (ADR 0041): %w", err)
	}
	if err := c.resealSSOSecrets(ctx); err != nil {
		return nil, fmt.Errorf("reseal identity providers' client secrets (ADR 0065): %w", err)
	}
	if err := c.registerLocalServer(ctx); err != nil {
		return nil, err
	}
	c.backupChecks = backupcheck.New(backupcheck.Deps{
		Store: c.store, Log: c.log, Host: backupCheckHost{c}, Alerts: c.alerting, Jobs: c.jobrun,
		LocalID: c.localID, Install: c.install, ResticImage: c.cfg.Backup.ResticImage, Started: c.backups.started,
	})
	c.backupMove = backupmove.New(backupmove.Deps{
		Store: c.store, Log: c.log, Host: backupMoveHost{c}, Claims: c.claims, Jobs: c.jobrun,
		LocalID: c.localID, Install: c.install, ResticImage: c.cfg.Backup.ResticImage,
	})
	if err := c.loadPlatformSecurity(ctx); err != nil {
		return nil, err
	}
	if err := c.loadPublicHost(ctx); err != nil {
		return nil, err
	}
	if err := c.loadCloudflare(ctx); err != nil {
		return nil, fmt.Errorf("load Cloudflare state: %w", err)
	}
	if err := c.loadDNSZones(ctx); err != nil {
		return nil, fmt.Errorf("load DNS zones: %w", err)
	}
	if err := c.loadWildcards(ctx); err != nil {
		return nil, err
	}
	if err := c.certs.Load(ctx); err != nil {
		return nil, err
	}
	if err := c.hostCerts.Load(ctx); err != nil {
		return nil, err
	}

	c.SetReplayer("source", c.replaySource)
	c.SetReplayer("dump", c.replayDump)
	c.SetReplayer("git", c.replayGit)
	c.SetReplayer("image", c.replayImage)
	c.recovery.Store(o.Recovery)
	return c, nil
}

func (c *Core) registerLocalServer(ctx context.Context) error {
	now := time.Now().UTC()
	srv, err := c.store.GetLocalServer(ctx)
	if store.IsNotFound(err) {
		srv, err = c.createLocalServer(ctx, now)
	} else if err == nil {
		srv, err = c.store.TouchLocalServer(ctx, store.TouchLocalServerParams{
			LastSeenAt: &now, Version: version.Version, ID: srv.ID,
		})
	}
	if err == nil {
		srv, err = c.builders.AdoptLocalCaps(ctx, srv)
	}
	if err != nil {
		return fmt.Errorf("register local server: %w", err)
	}
	c.localID = srv.ID
	c.localNow.Store(&srv.Name)
	return nil
}

func (c *Core) localName() string { return *c.localNow.Load() }

// serverNameFor makes a server name (validName) of a host name, with room
// for a "-2" after it: its first label, in lowercase, with a dash for
// anything else a name can't have.
func serverNameFor(host string) string {
	label, _, _ := strings.Cut(strings.ToLower(host), ".")
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, label)
	name = strings.Trim(name, "-")
	name = strings.TrimRight(name[:min(len(name), 30)], "-")
	if name == "" {
		return "local"
	}
	return name
}

// createLocalServer registers this server, named after its host. The
// first server runs every environment until an organization names others.
// A control plane restored next to
// its old server (ADR 0021) can find the name taken by that server, now
// waiting to join as a node: then it is "<host>-2", and so on.
func (c *Core) createLocalServer(ctx context.Context, now time.Time) (store.Server, error) {
	host, _ := os.Hostname()
	name := serverNameFor(host)
	params := store.CreateServerParams{
		Name: name, Builder: c.cfg.BuildKit.Enabled, Local: true, LastSeenAt: &now, Version: version.Version,
	}
	for i := 2; ; i++ {
		srv, err := c.store.CreateServer(ctx, params)
		if !store.IsUnique(err) || i > 9 {
			return srv, err
		}
		params.Name = fmt.Sprintf("%s-%d", name, i)
	}
}

// Start recovers from a crash or restart (failing interrupted deploys),
// reconciles the DB against the runtime, re-applies routes and starts the
// runtime event watcher and the domain checker.
func (c *Core) Start(ctx context.Context) error {
	if c.rt == nil {
		return errors.New("core: no runtime")
	}
	c.clearTempFiles()
	if err := c.maint.Load(ctx, c.store); err != nil {
		c.log.Error("maintenance: read the windows; none is applied until one changes", "err", err)
	}
	if err := c.alerting.Load(ctx); err != nil {
		return err
	}
	if err := c.findCutRestores(ctx); err != nil {
		return fmt.Errorf("find restores that were cut off: %w", err)
	}
	// Before recover, which starts databases again.
	if err := c.pitr.Load(ctx); err != nil {
		return fmt.Errorf("point-in-time restore: %w", err)
	}
	if err := c.recover(ctx); err != nil {
		return fmt.Errorf("recover: %w", err)
	}
	if err := c.recoverRequests(ctx); err != nil {
		return fmt.Errorf("recover access requests: %w", err)
	}
	if err := c.failInterruptedBackups(ctx); err != nil {
		return fmt.Errorf("recover backups: %w", err)
	}
	if err := c.failInterruptedSnapshots(ctx); err != nil {
		return fmt.Errorf("recover snapshots: %w", err)
	}
	if err := c.interruptRuns(ctx); err != nil {
		return fmt.Errorf("recover runs: %w", err)
	}
	// Orgs from before ADR 0080's groups get theirs before anyone acts.
	if err := c.seedAccess(ctx); err != nil {
		return fmt.Errorf("seed groups: %w", err)
	}
	// Org tokens from before org agents get their grants (ADR 0080, 6b).
	if err := c.grantTokens(ctx); err != nil {
		return fmt.Errorf("grant tokens: %w", err)
	}
	// Orgs from before ADR 0115 get their data access policy as grants.
	if err := c.convertDataPolicies(ctx); err != nil {
		return fmt.Errorf("turn the data access policy into grants: %w", err)
	}
	c.loadAccessModel(ctx)
	c.applyRegistryStorage(ctx)
	if err := c.convertBackupRepository(ctx); err != nil {

		c.log.Error("turn the backup repository into a storage connection", "err", err)
	}
	// Subscribed before the containers are read, so no change in between is
	// missed. They wait in the stream until watchRuntime runs, below.
	events, err := c.rt.Events(c.ctx)
	if err != nil {
		return fmt.Errorf("runtime events: %w", err)
	}
	if err := c.reconcileServer(ctx, c.localID, c.rt, !c.Recovering()); err != nil {
		return fmt.Errorf("reconcile: %w", err)
	}
	if err := c.startSleep(ctx); err != nil {
		return fmt.Errorf("sleeping environments: %w", err)
	}

	if hosts, err := c.loadStatusHosts(ctx); err == nil {
		c.statusPages.hosts.Store(&hosts)
		c.syncStatusRecords()
	} else {
		c.log.Error("status pages: read the pages; they aren't served until one changes", "err", err)
	}
	if err := c.applyRoutes(ctx, c.localID); err != nil {

		c.log.Error("apply routes on start", "err", err)
	}
	if err := c.startAlerts(ctx); err != nil {
		return err
	}
	if err := c.loadHostChecks(ctx); err != nil {
		return err
	}
	if err := c.loadHeartbeat(ctx); err != nil {
		c.log.Error("heartbeat: no pings are sent until it is set again (`dock alerts heartbeat set`)", "err", err)
	}

	c.releaseHeld(ctx, time.Now())
	c.signalRecovery(ctx)
	if err := c.startLogDrains(ctx); err != nil {
		return err
	}
	c.updates.LoadLast()
	c.UpdateFinished(ctx)
	if err := c.startAnalytics(ctx); err != nil {

		c.log.Error("start analytics", "err", err)
	} else if cl, _ := c.tracesClient(); cl != nil {
		// The routes went out above, before tracing's key was read: again,
		// with their edge traces (ADR 0075).
		if err := c.applyRoutes(ctx, c.localID); err != nil {
			c.log.Error("apply routes with edge traces on start", "err", err)
		}
	}
	c.wg.Add(11)
	c.goCaught("watching containers", func() { c.watchRuntime(events) })
	c.goLoop("checking domains", c.checkDomains)
	c.goCaught("collecting statistics", func() { c.collectStats() })
	c.goCaught("scheduling backups", func() { c.scheduleBackups() })
	c.goLoop("scheduling uptime checks", func() {
		defer c.wg.Done()
		c.uptime.Run(c.ctx)
	})
	c.goLoop("keeping shared databases up to date", func() {
		defer c.wg.Done()
		c.endOldPasswords(c.ctx)
		c.shared.Run(c.ctx)
	})
	c.putBackCut()
	if moves, err := c.store.ListDatabaseMoves(ctx); err != nil {
		return fmt.Errorf("databases that were moving: %w", err)
	} else if len(moves) > 0 {
		c.goCounted("settling databases that were moving", func() { c.settleMoves(moves) })
	}
	c.goLoop("deleting the data of closed previews", func() {
		defer c.wg.Done()
		c.shared.DropPreviews(c.ctx)
	})

	c.kickJobs()

	c.scans.Start(ctx)

	c.builders.Configure(ctx, c.localID)
	c.builders.Warm(ctx, c.localID)
	c.checkLocalFirewall(ctx)

	c.email.Start()
	c.goCaught("working on Cloudflare", func() { c.runCloudflare() })
	// The control plane's address comes from its config, which may have
	// changed since the last start.
	c.dnsConns.RetryServer(c.ctx, c.localID)
	c.goCaught("working on DNS records", func() {
		defer c.wg.Done()
		c.dnsConns.Run(c.ctx)
	})
	c.goCaught("keeping wildcard certificates", func() { c.runWildcards() })

	c.goCaught("running the control plane's tunnel", func() {
		defer c.wg.Done()
		c.runServerTunnel(c.ctx, c.localID, c.rt)
		if srv, err := c.store.GetServer(c.ctx, c.localID); err == nil {
			c.syncServerRecords(c.ctx, srv)
		}
	})
	if err := c.resumeComposeSyncs(ctx); err != nil {
		return fmt.Errorf("resume queued Compose syncs: %w", err)
	}
	if err := c.resumeGit(ctx); err != nil {
		return fmt.Errorf("resume queued pushes: %w", err)
	}
	if err := c.resumePreviews(ctx); err != nil {
		return fmt.Errorf("archive closed previews: %w", err)
	}
	// Preview copies a restart cut short end empty (ADR 0092); in the
	// background, as they run jobs.
	c.goCounted("ending preview copies cut short", func() {
		if err := c.resumePreviewData(c.ctx); err != nil {
			c.log.Error("end preview copies cut short", "err", err)
		}
	})

	c.resumeMoves(ctx, true)
	// This server's forwards of services that moved away listen again,
	// and drains go on (ADR 0063).
	c.ensureForwards(ctx, c.localID)
	c.resumeServerDrains(ctx)

	if c.nodes != nil {
		servers, err := c.store.ListServers(ctx)
		if err != nil {
			return err
		}
		for _, s := range servers {
			if s.RevokedAt != nil {
				c.setRevoked(s.ID, true)
			}
			if !s.Local && c.online(s.ID) {
				c.kickServer(s.ID)
			}
		}
	}
	return nil
}

func (c *Core) clearTempFiles() {
	for _, pattern := range []string{
		filepath.Join(c.cfg.DataDir, "uploads", "*"),
		filepath.Join(c.cfg.DataDir, "builds", "work", "build-*"),
	} {
		paths, _ := filepath.Glob(pattern)
		for _, p := range paths {
			if err := os.RemoveAll(p); err != nil {
				c.log.Warn("remove temp file", "path", p, "err", err)
			}
		}
	}
}

// Close abandons in-flight deploys and waits for background work to finish.
// It never stops or waits on app containers: the next Start's recovery
// fails abandoned releases and removes their containers. Open `dock
// connect` tunnels and database panel connections are closed.
func (c *Core) Close() {
	c.tunnels.closeAll()
	c.closeStats()

	c.serversMu.Lock()
	c.git.mu.Lock()
	c.sitewatch.Stop(func() {
		c.logDrains.mu.Lock()
		c.cancel()
		c.logDrains.mu.Unlock()
	})
	c.git.mu.Unlock()
	c.serversMu.Unlock()
	c.wg.Wait()
	c.panel.Close()
}

func now() time.Time { return time.Now().UTC() }

func (c *Core) audit(ctx context.Context, a Actor, action string, p *store.Project, e *store.Environment, target, summary string) {
	if a.approval != nil {
		// The call an approved access request runs (ADR 0044).
		summary += fmt.Sprintf(" (access request #%d, approved by %s)", a.approval.id, a.approval.by)
	}
	params := store.AddAuditEventParams{
		Actor: a.Name, ActorKind: a.Kind, Action: action, Target: target, Summary: summary, CreatedAt: now(),
	}
	oid := a.OrgID
	if p != nil {
		oid = p.OrgID
	}
	if oid != 0 {
		params.OrgID = &oid
	}
	if a.UserID != 0 {
		params.UserID = &a.UserID
	}
	if a.TokenID != 0 {
		params.TokenID = &a.TokenID
	}
	var pid, eid int64
	if p != nil {
		pid = p.ID
		params.ProjectID = &pid
	}
	if e != nil {
		eid = e.ID
		params.EnvironmentID = &eid
	}
	row, err := c.store.AddAuditEvent(ctx, params)
	if err != nil {
		c.log.Error("write audit event", "action", action, "err", err)
		return
	}
	ae := apitypes.AuditEvent{
		ID: row.ID, Actor: row.Actor, ActorKind: row.ActorKind, Action: row.Action,
		Target: row.Target, Summary: row.Summary, CreatedAt: row.CreatedAt,
	}
	if p != nil {
		ae.Project = p.Name
	}
	var kind uint8
	if e != nil {
		ae.Environment, kind = e.Name, perms.EnvKind(*e)
	}
	c.bus.publish(busEvent{orgID: oid, projectID: pid, envID: eid, envKind: kind, ev: apitypes.Event{
		Type: apitypes.EventAudit, Project: ae.Project, Environment: ae.Environment, Audit: &ae,
	}})
}
