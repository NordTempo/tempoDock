//go:build !dockcli

package cli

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
	"slices"
	"strconv"
	"time"

	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/analytics/ingest"
	"github.com/NordTempo/tempoDock/internal/analytics/spool"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/build"
	"github.com/NordTempo/tempoDock/internal/node/caddy"
	"github.com/NordTempo/tempoDock/internal/node/collect"
	"github.com/NordTempo/tempoDock/internal/node/docker"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/node/hostcheck"
	"github.com/NordTempo/tempoDock/internal/node/probe"
	"github.com/NordTempo/tempoDock/internal/node/stats"
	"github.com/NordTempo/tempoDock/internal/node/traffic"
	"github.com/NordTempo/tempoDock/internal/node/uptime"
	"github.com/NordTempo/tempoDock/internal/traces"
)

// newRuntime builds this server's node runtime from Docker, BuildKit and
// Caddy, for `dock serve` and `dock node`. marker is the server's Caddy
// marker (remote.ServerMarker of its key). The proxy is returned too: a node answers Caddy's
// `ask` from it. So is the analytics ingest (ADR 0037), which the caller
// serves on [analytics] ingest_listen. It installs dock-probe under the
// data dir for the containers' health checks. DOCK_FAKE_RUNTIME=1 uses an
// in-memory fake (no Docker, nil proxy and ingest), for local development
// of the API, CLI and UI; DOCK_FAKE_DIAL=host:port sends its database
// connections there (a local Postgres, MySQL or Redis), so the Data panel
// works too.
func newRuntime(ctx context.Context, cfg config.Config, marker string, log *slog.Logger) (node.Runtime, *caddy.Proxy, ingests, error) {
	if os.Getenv("DOCK_FAKE_RUNTIME") == "1" {
		rt := fake.New()
		rt.PassHealthAfter(time.Second)
		rt.AddDemoContainers()
		if addr := os.Getenv("DOCK_FAKE_DIAL"); addr != "" {
			rt.DialTo(addr)
		}
		return rt, nil, ingests{}, nil
	}
	containers, err := docker.New(cfg.Network.Pool)
	if err != nil {
		return nil, nil, ingests{}, err
	}
	containers.DataDir = cfg.DataDir
	containers.PidsLimit = int64(cfg.Defaults.PidsLimit)
	// Without the probe apps run as before, only without ongoing health
	// checks (ADR 0043).
	if containers.Probe, err = probe.Install(cfg.DataDir); err != nil {
		log.Warn("ongoing health checks are off", "err", err)
	}
	// Point-in-time restore runs this binary next to databases (ADR 0093).
	if containers.Self, err = os.Executable(); err != nil {
		log.Warn("point-in-time restore is off on this server", "err", err)
	}

	if containers.Sync, err = probe.InstallSync(cfg.DataDir); err != nil {
		log.Warn("environments can't move to or from this server", "err", err)
	}

	if n, err := containers.UpgradeSwapLimits(ctx); err != nil {
		log.Error("upgrade container swap limits", "err", err)
	} else if n > 0 {
		log.Info("upgraded container swap limits", "containers", n)
	}
	// A daemon that died during a job left its container running (a
	// pre-deploy command, `dock run`), or during a snapshot (ADR 0047) the
	// service it copied paused; Dock never pauses anything beyond a job.
	if n, err := containers.UnpauseStranded(ctx); err != nil {
		log.Error("unpause containers a cut-short job left paused", "err", err)
	} else if n > 0 {
		log.Warn("unpaused containers a cut-short job left paused", "containers", n)
	}
	opts := caddyOptions(cfg, marker)
	var counter node.Traffic = noTraffic{}
	var lines *traffic.Counter
	if opts.TrafficAddr != "" {

		if c, err := traffic.Listen(ctx, opts.TrafficAddr, log); err != nil {
			log.Error("traffic statistics are off", "traffic_listen", opts.TrafficAddr, "err", err)
			opts.TrafficAddr = ""
		} else {
			counter, lines = c, c
		}
	}
	if opts.UpstreamsDir != "" {

		if err := caddy.CheckUpstreamsDir(opts.UpstreamsDir); err != nil {
			log.Warn("traffic switches reload Caddy: the upstreams directory can't be used", "upstreams_dir", opts.UpstreamsDir, "err", err)
			opts.UpstreamsDir = ""
		}
	}
	proxy, err := caddy.New(opts)
	if err != nil {
		return nil, nil, ingests{}, err
	}
	owner, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return nil, nil, ingests{}, err
	}
	var builder node.Builder
	// Every server can build: Dock decides which do (ADR 0113), so
	// [buildkit] enabled is no longer read. BuildKit runs only for builds.
	if !cfg.BuildKit.Enabled {
		log.Warn("[buildkit] enabled = false in the config file is no longer read: Dock decides which servers build (`dock builder add` / `dock builder remove`)")
	}
	{
		cli, err := client.New(client.FromEnv)
		if err != nil {
			return nil, nil, ingests{}, fmt.Errorf("docker client: %w", err)
		}

		if err := containers.EnsureNetwork(ctx, buildkitNetwork, node.Labels{}); err != nil {
			return nil, nil, ingests{}, err
		}
		b := build.New(cli, cfg.BuildKit, filepath.Join(cfg.DataDir, "builds", "work"))
		b.Network = buildkitNetwork

		b.Owner = owner
		// BuildKit pushes to the registry itself through dock-probe's
		// relay; without the probe, Docker pushes (ADR 0089 amendment).
		b.Probe, b.RelayDir = containers.Probe, filepath.Join(owner, "builds", "relay")
		builder = b
		// The vulnerability database downloads on the build network,
		// which the app firewall covers (ADR 0074).
		containers.ScanNetwork = buildkitNetwork
	}
	coll, in, err := newCollector(cfg, docker.NewAnalyticsStore(containers, cfg.Analytics.StorePort, owner), log)
	if err != nil {
		return nil, nil, ingests{}, err
	}
	coll.Traces = docker.NewTraceStore(containers, cfg.Traces.StorePort, owner)
	if lines != nil {

		edge := &traces.Edge{In: in.traces}
		lines.OnEdge(func(e traffic.Edge) {
			if tok := proxy.TraceToken(e.Host, e.Key); tok != "" {
				edge.Request(traces.EdgeRequest{Token: tok, Method: e.Method, Route: e.Route, Status: e.Status,
					End: e.End, Duration: e.Duration, TraceID: e.TraceID, SpanID: e.SpanID})
			}
		})
		lines.OnDownload(func(d traffic.Download) { in.analytics.Download(ingest.Download(d)) })
		lines.OnPage(func(p traffic.Page) { in.analytics.PageServed(p.Host, p.IP, p.End) })
	}
	st := stats.New(stats.Options{Disks: []string{dockerRoot(), cfg.DataDir}, Container: containers.MemoryOwner})
	in.gateways, in.subnets = containers.HostGateways, containers.Subnets
	tunnel := docker.NewCloudflared(containers, cfg.Ingress.CloudflaredImage, owner, proxy.SetTunnelHostname)
	host := hostcheck.Checker{Root: "/", DockPorts: dockPorts(cfg), BridgePort: cfg.ContainerIngestPort(), Containers: containers.HostContainers, FirewallApplied: firewallCheck()}
	return node.Local{Containers: containers, Builder: builder, Proxy: proxy, Stats: st, Traffic: counter, Outgoing: in.traces, Tunnel: tunnel, Analytics: coll, Prober: uptime.New(false), Scanner: containers, HostChecker: host}, proxy, in, nil
}

type ingests struct {
	analytics *ingest.Ingest
	traces    *traces.Ingest

	gateways func(context.Context) ([]netip.Addr, error)
	subnets  func(context.Context) ([]netip.Prefix, error)
}

// serveContainers serves the trace ingest to this server's containers in
// tunnel mode, on the address their dock-otlp name has (Docker's bridge),
// until ctx ends: Caddy, which forwards to it elsewhere, is on loopback
// there. It takes connections from Dock's own networks only, and a bounded
// number of them. Without it apps still run, so a failure is only logged.
// It returns the port containers reach the ingest on in any mode, 0 when
// they can't.
func serveContainers(ctx context.Context, cfg config.Config, in ingests, log *slog.Logger) int {
	port := cfg.OTLPPort()
	if cfg.ContainerIngestPort() == 0 || in.gateways == nil {
		return port
	}
	failed := func(err error) { log.Error("apps on this server can't send traces", "err", err) }
	addrs, err := in.gateways(ctx)
	if err != nil {
		failed(err)
		return 0
	}
	from, err := in.subnets(ctx)
	if err != nil {
		failed(err)
		return 0
	}
	from = append(from, cfg.Network.Pool)
	served := 0
	for _, a := range addrs {
		ln, err := new(net.ListenConfig).Listen(ctx, "tcp", net.JoinHostPort(a.String(), strconv.Itoa(port)))
		if err != nil {
			failed(err)
			continue
		}
		served = port
		srv := tracesServer(ln.Addr().String(), in.traces)
		srv.IdleTimeout = 30 * time.Second
		context.AfterFunc(ctx, func() { _ = srv.Close() })
		go func() {
			peers := &httpkit.PeerListener{Listener: ln, From: from, Total: 2048, Each: 128}
			if err := srv.Serve(peers); !errors.Is(err, http.ErrServerClosed) {
				failed(err)
			}
		}()
	}
	return served
}

func tracesServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr: addr, Handler: h,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: httpkit.IdleTimeout,
		MaxHeaderBytes: 16 << 10,
	}
}

func ingestServers(cfg config.Config, in ingests) []*http.Server {
	var out []*http.Server
	if in.analytics != nil && cfg.Analytics.IngestListen != "" {
		out = append(out, &http.Server{
			Addr: cfg.Analytics.IngestListen, Handler: in.analytics,
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: httpkit.IdleTimeout,
			MaxHeaderBytes: 16 << 10,
		})
	}
	if in.traces != nil && cfg.Traces.IngestListen != "" {
		out = append(out, tracesServer(cfg.Traces.IngestListen, in.traces))
	}
	return out
}

// newCollector opens this server's analytics spools and salts (ADR 0037)
// and its spans spool under the data dir, for the runtime and the ingests
// that fill them.
func newCollector(cfg config.Config, store collect.Store, log *slog.Logger) (*collect.Collector, ingests, error) {
	dir := filepath.Join(cfg.DataDir, "analytics")
	sp, err := spool.Open(filepath.Join(dir, "spool"), spool.Options{MaxBytes: int64(cfg.Analytics.SpoolMaxMB) << 20})
	if err != nil {
		return nil, ingests{}, fmt.Errorf("analytics spool: %w", err)
	}

	replay, err := spool.Open(filepath.Join(dir, "replay"), spool.Options{MaxBytes: int64(cfg.Analytics.SpoolMaxMB) << 20 / 4, MaxLine: analytics.MaxReplayLine})
	if err != nil {
		return nil, ingests{}, fmt.Errorf("analytics replay spool: %w", err)
	}
	salts, err := ingest.OpenSalts(filepath.Join(dir, "salts.json"))
	if err != nil {
		return nil, ingests{}, fmt.Errorf("analytics salts: %w", err)
	}
	rules, err := ingest.OpenRules(filepath.Join(dir, "rules.json"))
	if err != nil {
		return nil, ingests{}, fmt.Errorf("analytics site rules: %w", err)
	}

	spans, err := spool.Open(filepath.Join(cfg.DataDir, "traces", "spool"), spool.Options{MaxBytes: int64(cfg.Traces.SpoolMaxMB) << 20, MaxLine: analytics.MaxSpanBytes})
	if err != nil {
		return nil, ingests{}, fmt.Errorf("spans spool: %w", err)
	}

	metrics, err := spool.Open(filepath.Join(cfg.DataDir, "traces", "metrics"), spool.Options{MaxBytes: int64(cfg.Traces.MetricsSpoolMaxMB) << 20, MaxLine: analytics.MaxMetricLine})
	if err != nil {
		return nil, ingests{}, fmt.Errorf("metrics spool: %w", err)
	}
	key := &traces.Key{}
	return &collect.Collector{Spool: sp, Replay: replay, Spans: spans, Metrics: metrics, TraceKey: key, Salts: salts, Rules: rules, Store: store},
		ingests{
			analytics: &ingest.Ingest{Spool: sp, Replay: replay, Salts: salts, Rules: rules, Log: log.With("component", "analytics")},
			traces:    &traces.Ingest{Spool: spans, Metrics: metrics, Key: key, Log: log.With("component", "traces")},
		}, nil
}

func dockerRoot() string {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return "/var/lib/docker"
	}
	defer func() { _ = cli.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	info, err := cli.Info(ctx, client.InfoOptions{})
	if err != nil || info.Info.DockerRootDir == "" {
		return "/var/lib/docker"
	}
	return info.Info.DockerRootDir
}

const buildkitNetwork = "dock_buildkit"

const askPath = "/internal/caddy/ask"

// accessPath is where the access check for login-protected routes
// (caddy.AccessHandler, ADR 0030) is served on the internal listener, on
// the control plane and on nodes alike.
const accessPath = "/internal/caddy/access"

// wakePath is where the wake check of asleep environments' routes
// (caddy.WakeHandler, ADR 0070) is served on the internal listener, on
// the control plane and on nodes alike.
const wakePath = "/internal/caddy/wake"

const unjoinedMarker = "dock-unjoined"

func caddyOptions(cfg config.Config, marker string) caddy.Options {
	if marker == "" && cfg.Ingress.Mode == config.IngressCloudflareTunnel {
		marker = unjoinedMarker
	}
	return caddy.Options{
		AdminSocket:    cfg.Caddy.AdminSocket,
		Ingress:        caddy.Ingress(cfg.Ingress.Mode),
		HTTPPort:       cfg.Caddy.HTTPPort,
		HTTPSPort:      cfg.Caddy.HTTPSPort,
		TunnelPort:     cfg.Caddy.TunnelPort,
		ACMEEmail:      cfg.Caddy.ACMEEmail,
		DisableTLS:     cfg.Caddy.DisableTLS,
		AskURL:         "http://" + cfg.InternalListen + askPath,
		AccessURL:      "http://" + cfg.InternalListen + accessPath,
		WakeURL:        "http://" + cfg.InternalListen + wakePath,
		PublicIPs:      publicIPs(cfg),
		ServerMarker:   marker,
		TunnelHostname: cfg.Ingress.TunnelHostname,
		TrafficAddr:    cfg.Caddy.TrafficListen,
		AnalyticsAddr:  cfg.Analytics.IngestListen,

		TraceIngestAddr: cfg.Traces.IngestListen,
		UpstreamsDir:    cfg.Caddy.UpstreamsDir,
	}
}

type noTraffic struct{}

func (noTraffic) DrainTraffic(context.Context) ([]node.HostTraffic, error) { return nil, nil }

func publicIPs(cfg config.Config) []string {
	if cfg.PublicIP == "" || cfg.Ingress.Mode == config.IngressCloudflareTunnel {
		return nil
	}
	return []string{cfg.PublicIP}
}

// dockPorts are the TCP ports Dock listens on, or has Caddy listen on,
// by this server's config: open on purpose, so the host checks' open
// port check leaves them out (ADR 0109). A setting a node doesn't use
// (the API on a node) only leaves out a port nothing else should hold.
func dockPorts(cfg config.Config) []int {
	ports := []int{cfg.Caddy.HTTPPort, cfg.Caddy.HTTPSPort, cfg.Caddy.TunnelPort}
	for _, addr := range []string{cfg.Listen, cfg.InternalListen, cfg.PublicListen, cfg.Node.Listen, cfg.Registry.Listen} {
		if _, p, err := net.SplitHostPort(addr); err == nil {
			if n, err := strconv.Atoi(p); err == nil {
				ports = append(ports, n)
			}
		}
	}
	return slices.DeleteFunc(ports, func(p int) bool { return p <= 0 })
}
