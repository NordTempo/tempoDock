//go:build !dockcli

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/api"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/core"
	"github.com/NordTempo/tempoDock/internal/cpbackup"
	"github.com/NordTempo/tempoDock/internal/data/demo"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/node/caddy"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/registry"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/version"
)

func newServeCmd() *cobra.Command {
	configPath := config.DefaultPath
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the control plane daemon (API, UI and local node runtime)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(configPath)
			if err != nil {
				return err
			}
			return serve(cmd.Context(), cfg, configPath, cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&configPath, "config", configPath, "path to the daemon config file")
	return cmd
}

func openState(ctx context.Context, cfg config.Config) (*store.Store, *secrets.Box, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, nil, err
	}
	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return nil, nil, err
	}
	box, err := secrets.LoadOrCreate(cfg.KeyPath())
	if err != nil {
		_ = st.Close()
		return nil, nil, err
	}
	return st, box, nil
}

func serve(ctx context.Context, cfg config.Config, configPath string, logTo io.Writer) error {
	log := slog.New(slog.NewTextHandler(logTo, nil))
	if msg := trustUpdateKeys(cfg, false); msg != "" {
		log.Warn(msg)
	}
	if err := checkLoopback("internal_listen", cfg.InternalListen); err != nil {
		return err
	}
	if err := checkLoopback("public_listen", cfg.PublicListen); err != nil {
		return err
	}
	// The demo signs anyone in as an operator (ADR 0100): never with real
	// containers behind it.
	if cfg.Demo.Enabled() && os.Getenv("DOCK_FAKE_RUNTIME") != "1" {
		return fmt.Errorf("[demo] signs every visitor in as %s, so it runs only on the fake runtime: set DOCK_FAKE_RUNTIME=1, or remove [demo] from %s", cfg.Demo.User, configPath)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	if err := cpbackup.CheckMoved(cfg.DataDir); err != nil {
		return &output.Error{Exit: output.ExitMoved, Err: err}
	}
	unlock, err := cpbackup.Lock(cfg.DataDir)
	if errors.Is(err, cpbackup.ErrLocked) {
		return fmt.Errorf("another dock serve is running with data dir %s", cfg.DataDir)
	}
	if err != nil {
		return err
	}
	defer unlock()
	st, box, err := openState(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	linkID, err := remote.LoadOrCreateIdentity(cfg.LinkKeyPath())
	if err != nil {
		return err
	}
	rt, _, in, err := newRuntime(ctx, cfg, remote.ServerMarker(linkID.Fingerprint()), log)
	if err != nil {
		return err
	}
	// Restored from the bucket and not recovered yet (ADR 0098).
	recovery, err := cpbackup.ReadRecovery(cfg.DataDir)
	if err != nil {
		return err
	}
	if recovery != nil {
		log.Warn("recovery mode: scheduled backups are held back until `dock admin recover --done`", "since", recovery.At)
	}
	opts := core.Options{Config: cfg, Store: st, Secrets: box, Runtime: rt, Logger: log, ConfigPath: configPath, FirewallApplied: firewallCheck(), Recovery: recovery}
	if os.Getenv("DOCK_FAKE_RUNTIME") == "1" && os.Getenv("DOCK_FAKE_DIAL") == "" {
		opts.DataEngines = core.DataEngines(demo.New())
	}
	var signer *registry.Signer
	var reg *registry.Platform

	var coreRef atomic.Pointer[core.Core]
	if cfg.Registry.Enabled {
		if err := checkLoopback("[registry] gateway_listen", cfg.Registry.GatewayListen); err != nil {
			return err
		}
		if signer, err = registrySigner(cfg); err != nil {
			return err
		}
		onBucket := func(b *apitypes.RegistryBucket) {
			if c := coreRef.Load(); c != nil {
				c.RegistryBucketChanged(context.WithoutCancel(ctx), b)
			}
		}
		if reg, err = platformRegistry(cfg, signer, log, onBucket); err != nil {
			return err
		}
		defer reg.Gateway.Close()

		if err := reg.Recover(ctx); err != nil {
			log.Error("registry: recover from an interrupted garbage collection", "err", err)
		}
		opts.Registry = reg
	}

	held := map[string]net.Listener{}
	for _, addr := range heldAddrs(cfg) {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listen on %s: %w", addr, err)
		}
		defer func() { _ = ln.Close() }()
		held[addr] = ln
	}
	opts.OTLPPort = new(serveContainers(ctx, cfg, in, log))
	c, hub, err := startCore(ctx, opts, linkID)
	if err != nil {
		return err
	}
	defer c.Close()
	coreRef.Store(c)
	if reg != nil {

		if st := reg.Gateway.Status(); st.Reported {
			c.RegistryBucketChanged(ctx, registry.BucketStatus(st))
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var registryToken http.Handler
	if signer != nil {
		registryToken = signer.Handler()
	}
	handler := api.New(c, api.Options{MaxUploadBytes: int64(cfg.MaxUploadMB) << 20, Logger: log, Stopping: ctx})
	hooks := api.Hooks(c, log)
	servers := []*http.Server{
		{Addr: cfg.Listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: httpkit.IdleTimeout},
		// Dock's public address, through Caddy (ADR 0029), with GitHub's
		// webhooks (ADR 0031). Served whether or not one is set, so
		// setting one needs no restart.
		{Addr: cfg.PublicListen, Handler: api.Public(handler, hooks), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: httpkit.IdleTimeout},
		{
			Addr:              cfg.InternalListen,
			Handler:           api.Internal(c, log, registryToken, caddy.AccessHandler(), caddy.WakeHandler(c.RequestWaker()), cfg.Pprof),
			ReadHeaderTimeout: 5 * time.Second,
			IdleTimeout:       httpkit.IdleTimeout,
		},
	}
	servers = append(servers, ingestServers(cfg, in)...)
	if reg != nil {
		// The registry's storage gateway (ADR 0084): only the registry,
		// signing with keys derived for it, gets an answer. No timeouts
		// past the header: layers stream for as long as they take.
		servers = append(servers, &http.Server{Addr: cfg.Registry.GatewayListen, Handler: reg.Gateway, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: httpkit.IdleTimeout})
	}
	if cfg.Analytics.StatsListen != "" {
		// Sites' public dashboards, through Caddy (ADR 0037): nothing but
		// them on this listener.
		servers = append(servers, &http.Server{
			Addr: cfg.Analytics.StatsListen, Handler: api.PublicStats(c, log.With("component", "public-stats")),
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: httpkit.IdleTimeout,
		})
	}
	if cfg.Status.Listen != "" {
		// Published status pages, through Caddy (ADR 0073): nothing but
		// them on this listener.
		servers = append(servers, &http.Server{
			Addr: cfg.Status.Listen, Handler: api.StatusPages(c, log.With("component", "status-pages")),
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: httpkit.IdleTimeout,
		})
	}
	if cfg.Hooks.PublicHost != "" {
		// GitHub webhooks, the only thing Caddy exposes publicly (ADR 0018).
		servers = append(servers, &http.Server{
			Addr: cfg.Hooks.Listen, Handler: hooks,
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: httpkit.IdleTimeout,
		})
	}
	errc := make(chan error, len(servers)+1)
	for _, srv := range servers {
		if ln := held[srv.Addr]; ln != nil {

			delete(held, srv.Addr)
			go func() { errc <- srv.Serve(ln) }()
			continue
		}
		go func() { errc <- srv.ListenAndServe() }()
	}
	if hub != nil {
		ln, err := net.Listen("tcp", cfg.Node.Listen)
		if err != nil {
			return fmt.Errorf("[node] listen: %w", err)
		}
		go func() { errc <- hub.Serve(ctx, ln) }()
		if addrs := remote.ListenAddrs(cfg.Node.Listen, cfg.PublicIP, cfg.Node.Addrs)(); len(addrs) > 0 {
			log.Info("nodes dial this control plane", "addrs", addrs)
		} else {
			log.Warn("[node] listen is on every interface, but there is no address to give nodes (no Tailscale, no public_ip): adding a server fails until you set [node] addrs")
		}
	}
	log.Info("dock daemon listening", "version", version.Version, "api", cfg.Listen, "internal", cfg.InternalListen, "public", cfg.PublicListen,
		"nodes", cfg.Node.Listen, "link_key", linkID.Fingerprint(), "data", cfg.DataDir)

	select {
	case err = <-errc:
	case <-ctx.Done():
		log.Info("shutting down")
	}
	cancel()
	shutdownCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	for _, srv := range servers {
		if serr := srv.Shutdown(shutdownCtx); serr != nil && !errors.Is(serr, http.ErrServerClosed) && err == nil {
			err = serr
		}
	}
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

func heldAddrs(cfg config.Config) []string {
	addrs := []string{cfg.PublicListen, cfg.Analytics.StatsListen, cfg.Status.Listen}
	if cfg.Hooks.PublicHost != "" {
		addrs = append(addrs, cfg.Hooks.Listen)
	}
	return slices.DeleteFunc(addrs, func(a string) bool { return a == "" })
}

func startCore(ctx context.Context, opts core.Options, linkID remote.Identity) (*core.Core, *remote.Hub, error) {
	c, err := core.New(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	var hub *remote.Hub
	if cfg := opts.Config; cfg.Node.Listen != "" {
		var reg string
		if cfg.Registry.Enabled {
			reg = cfg.Registry.Listen
		}
		hub = remote.NewHub(remote.HubOptions{
			Identity: linkID,
			Store:    c.NodeStore(),
			Addrs:    remote.ListenAddrs(cfg.Node.Listen, cfg.PublicIP, cfg.Node.Addrs),
			Registry: reg,
			OnStatus: c.NodeStatus,
			Logger:   opts.Logger.With("component", "hub"),
		})
		c.SetNodes(core.NodesOf(hub))
	}
	if err := c.Start(ctx); err != nil {
		return nil, nil, err
	}
	return c, hub, nil
}

func checkLoopback(key, addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s %q: %w", key, addr, err)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s %q must be a loopback address (127.0.0.1 or ::1)", key, addr)
	}
	return nil
}
