// Command dock-demo runs Dock's public demo (ADR 0100), the entrypoint of
// its image (deploy/demo): it empties the data dir, creates the first
// user, starts `dock serve` on the fake runtime, seeds it through the API
// with a small company's projects, and creates the demo's shared user
// last, which makes the demo ready (GET /api/v1/auth/demo). Every -reset
// it stops the daemon and does it all again, so whatever visitors
// changed is gone; sooner when the data dir grows past -max-disk-mb,
// since it lives on the disk the server's real apps use. It passes SIGTERM and SIGINT on, and exits when the
// daemon exits on its own (Dock then starts the container again).
//
//	dock-demo -config /demo/config.toml -dock /usr/local/bin/dock
//
// With -reviewer it runs a server for the app stores' reviewers instead:
// the same seed on a config without [demo], so sign-in is ordinary (the
// phone app's browser approval works), and the reviewer, an admin of
// Acme, signs in with $DOCK_REVIEWER_PASSWORD. -reset 0 keeps it until
// the container restarts or the data dir grows too large.
//
//	DOCK_REVIEWER_PASSWORD=... dock-demo -config /demo/review.toml \
//		-reviewer reviewer@acme.example -reset 0
//
// With -seed it only seeds a daemon someone else started, as the seed
// user with that password, and exits: web/scripts/shots.ts runs it so
// screenshots show the demo's projects. No demo user is created, so the
// daemon stays an ordinary one.
//
//	DOCK_DEMO_PASSWORD=... dock-demo -seed http://127.0.0.1:7070 -spool /tmp/spool.jsonl
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/NordTempo/tempoDock/internal/config"
)

func main() {
	configPath := flag.String("config", "/demo/config.toml", "the demo daemon's config file; it must have [demo] user, unless -reviewer")
	dock := flag.String("dock", "dock", "the dock binary")
	content := flag.String("content", "/demo", "directory with the demo's logs.txt and findings.jsonl")
	reset := flag.Duration("reset", time.Hour, "how often the demo starts again from its seed; 0 never")
	reviewer := flag.String("reviewer", "", "seed an ordinary server whose last user is this admin, with $DOCK_REVIEWER_PASSWORD, for app review")
	maxDisk := flag.Int64("max-disk-mb", 1024, "start again early when the data dir grows past this")
	seedURL := flag.String("seed", "", "only seed the running daemon at this URL as "+seedUser+", then exit")
	password := flag.String("password", "", "with -seed: "+seedUser+"'s password, from `dock admin bootstrap` (default $DOCK_DEMO_PASSWORD, which keeps it out of ps)")
	spool := flag.String("spool", "", "with -seed: the daemon's DOCK_FAKE_SPOOL, for the shop's visits")
	flag.Parse()
	if *password == "" {
		*password = os.Getenv("DOCK_DEMO_PASSWORD")
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if *seedURL != "" {
		if err := seed(ctx, log, seedConfig{URL: *seedURL, Password: *password, Spool: *spool}); err != nil {
			log.Error("seed", "err", err)
			os.Exit(1)
		}
		return
	}
	d := demo{log: log, configPath: *configPath, dock: *dock, content: *content, maxDisk: *maxDisk << 20}
	if *reviewer != "" {
		d.reviewer, d.reviewerPassword = *reviewer, os.Getenv("DOCK_REVIEWER_PASSWORD")
		if d.reviewerPassword == "" {
			log.Error("-reviewer needs DOCK_REVIEWER_PASSWORD")
			os.Exit(2)
		}
	}
	if err := d.loop(ctx, *reset); err != nil {
		log.Error("demo", "err", err)
		os.Exit(1)
	}
}

type demo struct {
	log                        *slog.Logger
	configPath, dock, content  string
	reviewer, reviewerPassword string

	maxDisk int64
}

var errReset = errors.New("reset")

func (d demo) loop(ctx context.Context, every time.Duration) error {
	for {
		runCtx, cancel := ctx, context.CancelFunc(func() {})
		if every > 0 {
			runCtx, cancel = context.WithTimeoutCause(ctx, every, errReset)
		}
		err := d.run(runCtx)
		cancel()
		if err != nil || ctx.Err() != nil {
			return err
		}
		d.log.Info("resetting the demo")
	}
}

func (d demo) run(ctx context.Context) error {
	cfg, err := config.Load(d.configPath)
	if err != nil {
		return err
	}
	switch {
	case d.reviewer != "" && cfg.Demo.Enabled():
		return fmt.Errorf("%s has a [demo] user: -reviewer signs in as usual, so it needs a config without one", d.configPath)
	case d.reviewer == "" && !cfg.Demo.Enabled():
		return fmt.Errorf("%s has no [demo] user: dock-demo empties the data dir, so it only runs a demo's", d.configPath)
	}
	if err := os.RemoveAll(cfg.DataDir); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	password, err := bootstrap(ctx, d.dock, d.configPath)
	if err != nil {
		return err
	}
	spool := filepath.Join(cfg.DataDir, "demo-spool.jsonl")
	serve := exec.Command(d.dock, "serve", "--config", d.configPath)
	serve.Stdout, serve.Stderr = os.Stdout, os.Stderr
	serve.Env = append(os.Environ(),
		"DOCK_FAKE_RUNTIME=1",
		"DOCK_FAKE_LOGS="+filepath.Join(d.content, "logs.txt"),
		"DOCK_FAKE_FINDINGS="+filepath.Join(d.content, "findings.jsonl"),
		"DOCK_FAKE_SPOOL="+spool,
		"DOCK_FAKE_PENDING_DOMAINS="+pendingDomain,
	)
	if err := serve.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- serve.Wait() }()

	seeded := make(chan error, 1)
	go func() {
		seeded <- seed(ctx, d.log, seedConfig{
			URL:              "http://" + dialable(cfg.Listen),
			Password:         password,
			DemoUser:         cfg.Demo.User,
			Reviewer:         d.reviewer,
			ReviewerPassword: d.reviewerPassword,
			Spool:            spool,
		})
	}()

	stop := func() error {
		_ = serve.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-exited:
			return err
		case <-time.After(20 * time.Second):
			_ = serve.Process.Kill()
			return <-exited
		}
	}

	disk := time.NewTicker(time.Minute)
	defer disk.Stop()
	for {
		select {
		case <-disk.C:
			size, err := dirSize(cfg.DataDir)
			if err != nil {
				d.log.Warn("measure the data dir", "err", err)
			} else if size > d.maxDisk {
				d.log.Warn("the data dir is too large; starting the demo again", "bytes", size)
				_ = stop()
				return nil
			}
		case err := <-exited:
			return fmt.Errorf("dock serve exited: %w", err)
		case err := <-seeded:
			seeded = nil
			if err != nil && ctx.Err() == nil {
				_ = stop()
				return fmt.Errorf("seed the demo: %w", err)
			}
			if err == nil {
				d.log.Info("the demo is ready")
			}
		case <-ctx.Done():
			_ = stop()
			return nil
		}
	}
}

var bootstrapPassword = regexp.MustCompile(`with password (\S+) \(shown once\)`)

func bootstrap(ctx context.Context, dock, configPath string) (string, error) {
	cmd := exec.CommandContext(ctx, dock, "admin", "bootstrap", "--config", configPath, "--email", seedUser)
	cmd.Env = append(os.Environ(), "DOCK_FAKE_RUNTIME=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("dock admin bootstrap: %w: %s", err, stderr.String())
	}
	m := bootstrapPassword.FindStringSubmatch(stderr.String())
	if m == nil {
		return "", errors.New("dock admin bootstrap printed no password: " + stderr.String())
	}
	return m[1], nil
}

func dirSize(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || e.IsDir() {
			return err
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}

func dialable(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}
