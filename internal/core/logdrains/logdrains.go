// Package logdrains sends an environment's app output to its log drains
// (ADR 0046): an HTTP endpoint (JSON lines), a syslog server or Loki.
// Core follows the containers and hands each line to the environment's
// drains (Drain.Enqueue); each drain queues it, bounded and without
// blocking (a full queue drops the line and counts it), and a sender per
// drain with lines queued posts them in batches, retrying with backoff,
// and exits once the queue is empty.
//
// Core authorizes, seals the settings and audits; a Service never sees an
// Actor.
package logdrains

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/egress"
)

// Config is a drain's settings, sealed in the store as JSON.
type Config struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Token   string            `json:"token,omitempty"`
}

const maxHeaders = 16

var headerNameRe = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,128}$")

const (
	// QueueLines is the most lines a drain holds; past it, or past 4 MB,
	// new lines are dropped and counted.
	QueueLines = 10_000
	queueBytes = 4 << 20

	// BatchLines is the most lines a drain sends at once.
	BatchLines = 1000
	batchBytes = 1 << 20

	// SendTimeout bounds one delivery of a batch.
	SendTimeout = 15 * time.Second

	retryMin = time.Second
	retryMax = time.Minute
)

// Deps is what New needs.
type Deps struct {
	Log *slog.Logger
	// Allow is the private addresses drains may reach ([network]
	// allow_private).
	Allow []netip.Prefix
	// BatchWait is how long a sender waits for a batch to fill; zero is a
	// second.
	BatchWait time.Duration
	// Ctx is the daemon's life: every drain stops with it. Go starts a
	// sender or a connection watcher and Safely runs a context's
	// AfterFunc, both recovering a panic.
	Ctx    context.Context
	Go     func(what string, fn func())
	Safely func(what string, fn func())
}

// Service makes and delivers drains. Make one with New.
type Service struct {
	d      Deps
	guard  egress.Guard
	client *http.Client
}

// New returns the log drains' service.
func New(d Deps) *Service {
	if d.BatchWait <= 0 {
		d.BatchWait = time.Second
	}
	s := &Service{d: d}
	s.guard.What, s.guard.Private, s.guard.Allow = "logs", true, d.Allow
	s.client = &http.Client{
		Timeout:       SendTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: SendTimeout, Control: s.guard.Control}).DialContext,
			TLSHandshakeTimeout: SendTimeout,
			MaxIdleConnsPerHost: 1,
			IdleConnTimeout:     90 * time.Second,
			ForceAttemptHTTP2:   true,
		},
	}
	return s
}

// AllowLoopback lets drains deliver to this server's own addresses,
// which they never may in production (egress.Guard.AddrErr). For tests
// whose receivers listen on 127.0.0.1.
func (s *Service) AllowLoopback(allow bool) { s.guard.AllowLoopback(allow) }

// Settings checks a new drain's request and returns its settings and its
// target (scheme://host, safe to show). A Loki URL gets the push path
// when it lacks it; a syslog URL gets the default port.
func (s *Service) Settings(req apitypes.AddLogDrainRequest) (Config, string, error) {
	var cfg Config
	u, err := url.Parse(req.URL)
	if err != nil || u.Host == "" {
		return cfg, "", invalid("%q is not a URL; %s", req.URL, drainURLHint(req.Kind))
	}
	switch req.Kind {
	case apitypes.DrainHTTP, apitypes.DrainLoki:
		if u.Scheme != "http" && u.Scheme != "https" {
			return cfg, "", invalid("a %s log drain needs an http:// or https:// URL", req.Kind)
		}
		if len(req.Headers) > maxHeaders {
			return cfg, "", invalid("a log drain takes at most %d headers", maxHeaders)
		}
		for k, v := range req.Headers {
			if !headerNameRe.MatchString(k) || strings.ContainsAny(v, "\r\n") {
				return cfg, "", invalid("header %q is not a valid HTTP header; pass --header Name=value", k)
			}
			switch http.CanonicalHeaderKey(k) {
			case "Host", "Content-Type", "Content-Length", "Content-Encoding", "Transfer-Encoding":
				return cfg, "", invalid("the %s header is set by dock; leave it out", k)
			}
		}
		if strings.ContainsAny(req.Token, "\r\n") {
			return cfg, "", invalid("the token must be one line")
		}
		cfg.URL, cfg.Headers, cfg.Token = req.URL, req.Headers, req.Token
		if req.Kind == apitypes.DrainLoki && !strings.HasSuffix(u.Path, lokiPushPath) {
			pu := *u
			pu.Path = strings.TrimSuffix(u.Path, "/") + lokiPushPath
			cfg.URL = pu.String()
		}
	case apitypes.DrainSyslog:
		port, ok := syslogPorts[u.Scheme]
		if !ok {
			return cfg, "", invalid("a syslog log drain needs a tcp://, tls:// or udp:// URL")
		}
		if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
			return cfg, "", invalid("a syslog URL is just scheme://host:port, like tcp://logs.example.com:514")
		}
		if len(req.Headers) > 0 || req.Token != "" {
			return cfg, "", invalid("syslog log drains take no headers or token")
		}
		if u.Port() == "" {
			u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(port))
		}
		cfg.URL = u.Scheme + "://" + u.Host
	default:
		return cfg, "", invalid("log drain kind must be http, syslog or loki")
	}
	if err := s.guard.HostErr(u.Hostname()); err != nil {
		return cfg, "", invalid("%v", err)
	}
	return cfg, u.Scheme + "://" + u.Host, nil
}

var syslogPorts = map[string]int{"tcp": 514, "udp": 514, "tls": 6514}

func drainURLHint(kind apitypes.LogDrainKind) string {
	if kind == apitypes.DrainSyslog {
		return "syslog takes tcp://, tls:// or udp:// host:port"
	}
	return "pass an http:// or https:// URL"
}

func invalid(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeValidation, format, args...)
}

func now() time.Time { return time.Now().UTC() }
