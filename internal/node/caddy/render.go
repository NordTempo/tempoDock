package caddy

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/NordTempo/tempoDock/internal/access"
	"github.com/NordTempo/tempoDock/internal/analytics/bots"
	"github.com/NordTempo/tempoDock/internal/analytics/ingest"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/sorted"
)

type caddyConfig struct {
	Admin   admin    `json:"admin"`
	Logging *logging `json:"logging,omitempty"`
	Apps    apps     `json:"apps"`
}

type logging struct {
	Logs map[string]logConfig `json:"logs"`
}

type logConfig struct {
	Writer  *logWriter  `json:"writer,omitempty"`
	Encoder *logEncoder `json:"encoder,omitempty"`
	Include []string    `json:"include,omitempty"`
	Exclude []string    `json:"exclude,omitempty"`
}

type logWriter struct {
	Output  string `json:"output"`
	Address string `json:"address"`

	SoftStart bool `json:"soft_start"`
}

type logEncoder struct {
	Format string                 `json:"format"`
	Wrap   map[string]string      `json:"wrap"`
	Fields map[string]fieldFilter `json:"fields"`
}

type fieldFilter struct {
	Filter string `json:"filter"`
}

type serverLogs struct {
	LoggerNames       map[string][]string `json:"logger_names"`
	SkipUnmappedHosts bool                `json:"skip_unmapped_hosts"`
}

type admin struct {
	Listen string      `json:"listen"`
	Config adminConfig `json:"config"`
}

type adminConfig struct {
	Persist bool `json:"persist"`
}

type apps struct {
	HTTP httpApp `json:"http"`
	TLS  *tlsApp `json:"tls,omitempty"`
	PKI  *pkiApp `json:"pki,omitempty"`
}

type httpApp struct {
	HTTPPort  int `json:"http_port"`
	HTTPSPort int `json:"https_port,omitempty"`

	GracePeriod string            `json:"grace_period"`
	Servers     map[string]server `json:"servers"`
}

type server struct {
	Listen []string `json:"listen"`
	Routes []route  `json:"routes"`

	TLSConnectionPolicies []connectionPolicy `json:"tls_connection_policies,omitempty"`
	AutomaticHTTPS        automaticHTTPS     `json:"automatic_https"`

	TrustedProxies *ipRanges `json:"trusted_proxies,omitempty"`

	ClientIPHeaders []string `json:"client_ip_headers,omitempty"`
	// Logs logs the requests of counted routes (ADR 0033).
	Logs *serverLogs `json:"logs,omitempty"`
}

type ipRanges struct {
	Source string   `json:"source"`
	Ranges []string `json:"ranges"`
}

var loopback = []string{"127.0.0.1/32", "::1/128"}

type automaticHTTPS struct {
	Disable bool `json:"disable"`
}

type route struct {
	Match    []match   `json:"match,omitempty"`
	Handle   []handler `json:"handle"`
	Terminal bool      `json:"terminal,omitempty"`
}

type match struct {
	Host     []string            `json:"host,omitempty"`
	Path     []string            `json:"path,omitempty"`
	Header   map[string][]string `json:"header,omitempty"`
	RemoteIP *remoteIP           `json:"remote_ip,omitempty"`

	PathRegexp *pathRegexp `json:"path_regexp,omitempty"`

	Not []match `json:"not,omitempty"`
}

type pathRegexp struct {
	Pattern string `json:"pattern"`
}

type remoteIP struct {
	Ranges []string `json:"ranges"`
}

type handler struct {
	Handler    string              `json:"handler"`
	Upstreams  []upstream          `json:"upstreams,omitempty"`
	StatusCode int                 `json:"status_code,omitempty"`
	Headers    map[string][]string `json:"headers,omitempty"`
	Body       string              `json:"body,omitempty"`

	Request  *headerOps `json:"request,omitempty"`
	Response *headerOps `json:"response,omitempty"`

	StreamCloseDelay string `json:"stream_close_delay,omitempty"`

	Rewrite *rewrite `json:"rewrite,omitempty"`
	// StripPathPrefix is the rewrite handler's.
	StripPathPrefix string            `json:"strip_path_prefix,omitempty"`
	HandleResponse  []responseHandler `json:"handle_response,omitempty"`

	Providers *authProviders `json:"providers,omitempty"`

	LogSkip bool `json:"log_skip,omitempty"`

	LoadBalancing *loadBalancing `json:"load_balancing,omitempty"`

	Span string `json:"span,omitempty"`

	Routes []route `json:"routes,omitempty"`

	Hosts []string `json:"hosts,omitempty"`
	Src   string   `json:"src,omitempty"`

	Key   string `json:"key,omitempty"`
	Value string `json:"value,omitempty"`

	Bots      []crawlBot `json:"bots,omitempty"`
	PerMinute int        `json:"per_minute,omitempty"`
}

type crawlBot struct {
	Token  string      `json:"token"`
	ID     string      `json:"id"`
	Name   string      `json:"name"`
	Action bots.Action `json:"action"`
}

type loadBalancing struct {
	TryDuration string `json:"try_duration"`
	TryInterval string `json:"try_interval"`
}

const holdInterval = 250 * time.Millisecond

type rewrite struct {
	Method string `json:"method"`
	URI    string `json:"uri"`
}

type responseHandler struct {
	Match  responseMatch `json:"match"`
	Routes []route       `json:"routes"`
}

type responseMatch struct {
	StatusCode []int `json:"status_code"`
}

type authProviders struct {
	HTTPBasic httpBasic `json:"http_basic"`
}

type httpBasic struct {
	Accounts []account `json:"accounts"`
	Hash     hashAlg   `json:"hash"`

	HashCache *struct{} `json:"hash_cache,omitempty"`
	Realm     string    `json:"realm"`
}

type account struct {
	Username string `json:"username"`

	Password string `json:"password"`
}

type hashAlg struct {
	Algorithm string `json:"algorithm"`
}

type upstream struct {
	Dial string `json:"dial"`
}

type headerOps struct {
	Set    map[string][]string `json:"set,omitempty"`
	Delete []string            `json:"delete,omitempty"`
	// Replace are regular expression replacements in a header's values.
	Replace map[string][]replacement `json:"replace,omitempty"`

	Deferred bool `json:"deferred,omitempty"`

	Require *responseMatcher `json:"require,omitempty"`
}

type replacement struct {
	SearchRegexp string `json:"search_regexp"`
	Replace      string `json:"replace"`
}

type responseMatcher struct {
	Headers map[string][]string `json:"headers"`
}

type tlsApp struct {
	Certificates *tlsCertificates `json:"certificates,omitempty"`
	Automation   automation       `json:"automation"`
}

// tlsCertificates are certificates Caddy loads instead of managing them:
// the wildcards of base domains (ADR 0090).
type tlsCertificates struct {
	LoadPEM []loadedPEM `json:"load_pem"`
}

type loadedPEM struct {
	Certificate string   `json:"certificate"`
	Key         string   `json:"key"`
	Tags        []string `json:"tags"`
}

type connectionPolicy struct {
	Match                *handshakeMatch `json:"match,omitempty"`
	CertificateSelection *certSelection  `json:"certificate_selection,omitempty"`
}

type handshakeMatch struct {
	SNI []string `json:"sni"`
}

type certSelection struct {
	AnyTag []string `json:"any_tag"`
}

type automation struct {
	Policies []automationPolicy `json:"policies"`
	OnDemand onDemand           `json:"on_demand"`
}

type automationPolicy struct {
	Issuers  []issuer `json:"issuers"`
	OnDemand bool     `json:"on_demand"`
}

type issuer struct {
	Module string `json:"module"`
	Email  string `json:"email,omitempty"`
}

type onDemand struct {
	Permission permission `json:"permission"`
}

type permission struct {
	Module   string `json:"module"`
	Endpoint string `json:"endpoint"`
}

type pkiApp struct {
	CertificateAuthorities map[string]pkiCA `json:"certificate_authorities"`
}

type pkiCA struct {
	InstallTrust bool `json:"install_trust"`
}

const defaultGracePeriod = 10 * time.Second

const streamCloseDelay = time.Hour

const notFoundPage = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>404</title>
<style>
html,body{margin:0;height:100%;background:#000;color:#fff;font:14px/1.5 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
body{display:flex;align-items:center;justify-content:center}
</style>
</head>
<body>
<p>404. Nothing is deployed at this address.</p>
</body>
</html>
`

// pathDownPage is served for a path whose service doesn't run
// (node.Route.Path with Stopped); %s is the service's name.
var pathDownPage = strings.Replace(stoppedPage, "%s is stopped.", "%s isn't running.", 1)

// stoppedPage is served for the hostnames of a stopped service (ADR 0050);
// %s is the service's name.
const stoppedPage = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>503</title>
<style>
html,body{margin:0;height:100%%;background:#000;color:#fff;font:14px/1.5 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
body{display:flex;align-items:center;justify-content:center}
</style>
</head>
<body>
<p>503. %s is stopped.</p>
</body>
</html>
`

// BootstrapConfig is the config the install script writes before the daemon
// has ever run: admin on the Unix socket and the 404 page for every host.
func BootstrapConfig(opts Options) ([]byte, error) {
	return Render(opts, nil, nil)
}

// Render builds the complete Caddy JSON config for routes. It is a pure
// function; the same input always gives the same output.
//
// In direct mode with TLS there are two servers: "https" serves routes with
// on-demand certificates, and "http" redirects every hostname to HTTPS.
// With TLS disabled a single "http" server serves routes. In tunnel mode a
// single "http" server on 127.0.0.1 serves routes, trusts forwarding
// headers from loopback only, and redirects to https:// because the public
// side is Cloudflare's edge. Every server starts by setting the marker
// header (when there is one) and ends with a catch-all 404 page, but
// direct mode's "http", whose catch-all is the redirect.
//
// certs are loaded on the "https" server, each served for its names
// (ADR 0090); they are left out where Caddy serves plain HTTP.
//
// Hostnames must be lower-case ASCII (punycode for IDNs) and unique across
// routes, but for routes with a Path, which are unique with it. Those come
// first, the longest path before the shorter ones.
func Render(opts Options, routes []node.Route, certs []node.Certificate) ([]byte, error) {
	if err := opts.validate(); err != nil {
		return nil, err
	}
	if err := validateRoutes(opts, routes); err != nil {
		return nil, err
	}
	if err := validateCerts(certs); err != nil {
		return nil, err
	}

	scheme, port := "https", opts.HTTPSPort
	switch {
	case opts.tunnel():
		port = 443
	case opts.DisableTLS:
		scheme, port = "http", opts.HTTPPort
	}

	tunnelListener := !opts.tunnel() && opts.TunnelPort > 0 &&
		slices.ContainsFunc(routes, func(r node.Route) bool { return r.TunnelOnly })
	var main, viaTunnel []route
	if opts.ServerMarker != "" {
		main = append(main, markerRoute(opts.ServerMarker))
		viaTunnel = append(viaTunnel, markerRoute(opts.ServerMarker))
	}
	var counted map[string][]string

	if slices.ContainsFunc(routes, func(r node.Route) bool { return slices.ContainsFunc(r.Hostnames, node.WildcardHost) }) {
		var exact, wild []node.Route
		for _, r := range routes {
			e, w := r.SplitWildcards()
			if len(e.Hostnames) > 0 {
				exact = append(exact, e)
			}
			if len(w.Hostnames) > 0 {
				wild = append(wild, w)
			}
		}
		routes = append(exact, wild...)
	}
	routes, shared := pathsFirst(routes)
	passwords := passwordHosts(routes, shared)
	for _, r := range routes {
		public := !r.TunnelOnly || opts.tunnel()
		h := handler{
			Handler:          "reverse_proxy",
			Upstreams:        []upstream{{Dial: r.Upstream}},
			StreamCloseDelay: streamCloseDelay.String(),
		}
		isKeyed := keyed(opts, r)
		switch {
		case isKeyed:
			// The upstream comes from its file, and refused connections
			// are tried again in every state, a hold's too: nothing about
			// it changes with a release (ADR 0091).
			h.Upstreams[0].Dial = keyedDial(opts.UpstreamsDir, r.Key)
			h.LoadBalancing = keyedRetry
		case r.Hold:
			// A refused connection is tried again, every request held
			// until the upstream answers or HoldFor passes (ADR 0063).
			h.LoadBalancing = &loadBalancing{TryDuration: node.HoldFor.String(), TryInterval: holdInterval.String()}
		}

		ht := h
		switch {
		case r.RedirectTo != "":
			h = redirect(scheme + "://" + r.RedirectTo + portSuffix(scheme, port) + "{http.request.uri}")
			ht = redirect("https://" + r.RedirectTo + "{http.request.uri}")
		case r.Stopped != "":
			page := stoppedPage
			if r.Path != "" {
				page = pathDownPage
			}
			h = stoppedResponse(page, r.Stopped)
			ht = h
		}
		m := match{Host: r.Hostnames}
		if r.PathPrefix != "" {
			m.Path = []string{r.PathPrefix + "*"}
		}
		if r.Path != "" {
			m.Path = []string{r.Path, r.Path + "/*"}
		}

		var headers, headersVia []handler
		if r.SecurityHeaders && r.RedirectTo == "" {
			headers, headersVia = headersHTTP, headersHTTPS
			if scheme == "https" {
				headers = headersHTTPS
			}
		}
		var handle []handler
		if r.Traffic && r.RedirectTo == "" && opts.TrafficAddr != "" {
			if counted == nil {
				counted = map[string][]string{}
			}
			for _, h := range r.Hostnames {
				counted[h] = []string{trafficLogger}
			}
			// The user agent, for the traffic counter's bot counts (ADR
			// 0116), and what the browser loads the response as and why,
			// for its page loads (ADR 0119; a prefetch says so in
			// Sec-Purpose): first, so refused requests carry them. A
			// value is one placeholder: log_append doesn't expand one
			// inside other text.
			handle = append(handle, handler{Handler: "log_append", Key: "ua", Value: "{http.request.header.User-Agent}"},
				handler{Handler: "log_append", Key: "dest", Value: "{http.request.header.Sec-Fetch-Dest}"},
				handler{Handler: "log_append", Key: "purpose", Value: "{http.request.header.Sec-Purpose}"})
			if len(r.Analytics) > 0 {
				// The client's address, for downloads and for the
				// ingest's record of the pages each address loaded.
				handle = append(handle, handler{Handler: "log_append", Key: "ip", Value: "{http.vars.client_ip}"})
			}
			if dl := downloadLog(r); dl != nil {
				handle = append(handle, *dl)
			}
			if r.Path != "" {
				handle = append(handle, handler{Handler: "log_append", Key: "svc", Value: r.Key})
			}
		}
		if r.ClientIPHeader != "" && r.RedirectTo == "" {

			set := &headerOps{Set: map[string][]string{r.ClientIPHeader: {"{http.vars.client_ip}"}}}
			handle = append(handle, handler{Handler: "headers", Request: set})
		}
		if crawl := crawlRules(opts, r); crawl != nil {

			handle = append(handle, *crawl)
		}
		if r.Access != nil && r.RedirectTo == "" {
			if r.Access.Login() {
				handle = append(handle, loginAccess(opts.accessCheck, r.Access, r.Path)...)
			} else {
				handle = append(handle, passwordAccess(opts.accessCheck, r.Access, headers)...)
			}
		}
		if r.Stopped != "" {
			// Out of the access log also under a counted wildcard, whose
			// logger name matches this route's hostnames too.
			handle = append(handle, handler{Handler: "vars", LogSkip: true})
		}
		if r.Wake != "" && r.RedirectTo == "" && r.Stopped == "" {

			handle = append(handle, wakeCheck(opts.wakeCheck, r.Wake)...)
		}
		if r.Trace != "" && r.RedirectTo == "" && r.Stopped == "" {

			handle = append(handle, edgeTrace()...)
		}
		if inject := scriptInject(opts, r); inject != nil {

			handle = append(handle, *inject)
		}
		if r.QuietProbes && r.RedirectTo == "" {

			q := route{Match: []match{{Host: r.Hostnames, Path: m.Path, Header: map[string][]string{"User-Agent": {uptimeAgent}}}}, Handle: []handler{{Handler: "vars", LogSkip: true}}}
			if public {
				main = append(main, q)
			}
			if tunnelListener {
				viaTunnel = append(viaTunnel, q)
			}
		}

		if r.RedirectTo == "" && r.Stopped == "" && slices.ContainsFunc(r.Hostnames, func(h string) bool { return shared[h] }) {
			handle = append(handle, dropSessions)
			if r.Access.Login() && overlap(r.Hostnames, passwords) {
				handle = append(handle, dropPassword)
			}
		}
		if r.StripPath {
			handle = append(handle,
				handler{Handler: "headers", Request: &headerOps{Set: map[string][]string{"X-Forwarded-Prefix": {r.Path}}}},
				handler{Handler: "rewrite", StripPathPrefix: r.Path})
		}

		// A path's pages send their events to its hostname's own route.
		if r.RedirectTo == "" && r.Path == "" && opts.AnalyticsAddr != "" {
			for _, an := range r.Analytics {
				if isKeyed {
					an.Tag = keyedTag(opts.UpstreamsDir, r.Key, an.Tag)
				}
				if public {
					main = append(main, analyticsRoute(an, opts.AnalyticsAddr))
				}
				if tunnelListener {
					viaTunnel = append(viaTunnel, analyticsRoute(an, opts.AnalyticsAddr))
				}
			}
		}
		if public {
			main = append(main, route{Match: []match{m}, Handle: slices.Concat(headers, handle, []handler{h}), Terminal: true})
		}
		if tunnelListener {
			viaTunnel = append(viaTunnel, route{Match: []match{m}, Handle: slices.Concat(headersVia, handle, []handler{ht}), Terminal: true})
		}
	}

	otlp := opts.TraceIngestAddr != "" && !opts.tunnel()
	if otlp && opts.plainHTTP() {
		main = append(main, otlpRoute(opts.TraceIngestAddr))
	}
	main = append(main, notFoundRoute())
	viaTunnel = append(viaTunnel, notFoundRoute())

	cfg := caddyConfig{
		Admin: admin{

			Listen: "unix/" + opts.AdminSocket + "|0660",
			Config: adminConfig{Persist: true},
		},
		Apps: apps{HTTP: httpApp{
			HTTPPort:    opts.HTTPPort,
			HTTPSPort:   opts.HTTPSPort,
			GracePeriod: cmp.Or(opts.gracePeriod, defaultGracePeriod).String(),
		}},
	}

	var logs *serverLogs
	if counted != nil {
		cfg.Logging = trafficLogging(opts.TrafficAddr)
		logs = &serverLogs{LoggerNames: counted, SkipUnmappedHosts: true}
	}

	if opts.plainHTTP() {
		srv := server{
			Listen:         []string{listenAddr(opts.HTTPPort)},
			Routes:         main,
			AutomaticHTTPS: automaticHTTPS{Disable: true},
			Logs:           logs,
		}
		if opts.tunnel() {

			srv.Listen = []string{net.JoinHostPort(cmp.Or(opts.tunnelListenHost, "127.0.0.1"), strconv.Itoa(opts.HTTPPort))}
			srv.TrustedProxies = &ipRanges{Source: "static", Ranges: loopback}
			srv.ClientIPHeaders = []string{"CF-Connecting-IP", "X-Forwarded-For"}
		}
		cfg.Apps.HTTP.Servers = map[string]server{"http": srv}
		addTunnelServer(cfg.Apps.HTTP.Servers, opts, tunnelListener, viaTunnel, logs)
		return json.Marshal(cfg)
	}

	var plain []route
	if opts.ServerMarker != "" {
		plain = append(plain, markerRoute(opts.ServerMarker))
	}
	if otlp {
		plain = append(plain, otlpRoute(opts.TraceIngestAddr))
	}
	// Every host is sent to HTTPS, known or not, so plain HTTP doesn't
	// tell which hostnames exist (ADR 0087). ACME HTTP-01 challenges
	// never reach these routes: Caddy answers them in Server.ServeHTTP
	// before any route runs.
	plain = append(plain, route{
		Handle:   []handler{redirect("https://{http.request.host}" + portSuffix("https", opts.HTTPSPort) + "{http.request.uri}")},
		Terminal: true,
	})

	cfg.Apps.HTTP.Servers = map[string]server{
		"https": {
			Listen:                []string{listenAddr(opts.HTTPSPort)},
			Routes:                main,
			TLSConnectionPolicies: connectionPolicies(certs),
			AutomaticHTTPS:        automaticHTTPS{Disable: true},
			Logs:                  logs,
		},
		"http": {
			Listen:         []string{listenAddr(opts.HTTPPort)},
			Routes:         plain,
			AutomaticHTTPS: automaticHTTPS{Disable: true},
		},
	}

	addTunnelServer(cfg.Apps.HTTP.Servers, opts, tunnelListener, viaTunnel, logs)

	iss := issuer{Module: "acme", Email: opts.ACMEEmail}
	if opts.internalCA {
		iss = issuer{Module: "internal"}
		cfg.Apps.PKI = &pkiApp{CertificateAuthorities: map[string]pkiCA{"local": {InstallTrust: false}}}
	}
	cfg.Apps.TLS = &tlsApp{Automation: automation{
		Policies: []automationPolicy{{Issuers: []issuer{iss}, OnDemand: true}},
		OnDemand: onDemand{Permission: permission{Module: "http", Endpoint: opts.AskURL}},
	}}
	if len(certs) > 0 {
		cfg.Apps.TLS.Certificates = &tlsCertificates{}
		for _, c := range certs {
			cfg.Apps.TLS.Certificates.LoadPEM = append(cfg.Apps.TLS.Certificates.LoadPEM,
				loadedPEM{Certificate: string(c.ChainPEM), Key: string(c.KeyPEM), Tags: []string{certTag(c)}})
		}
	}
	return json.Marshal(cfg)
}

// pathsFirst orders routes so the first that matches is the one that
// serves: those with a Path, the longest first, then the rest. shared are
// the hostnames that have a route with a Path, and the wildcards of one.
func pathsFirst(routes []node.Route) (ordered []node.Route, shared map[string]bool) {
	shared = map[string]bool{}
	for _, r := range routes {
		if r.Path != "" {
			for _, h := range r.Hostnames {
				shared[h] = true
			}
		}
	}
	if len(shared) == 0 {
		return routes, shared
	}
	for _, r := range routes {
		for _, h := range r.Hostnames {
			if node.WildcardHost(h) && overlap([]string{h}, slices.Collect(maps.Keys(shared))) {
				shared[h] = true
			}
		}
	}
	ordered = slices.Clone(routes)
	sorted.StableBy(ordered, func(a, b node.Route) int { return cmp.Compare(len(b.Path), len(a.Path)) })
	return ordered, shared
}

// passwordHosts are the shared hostnames with a route behind a password.
func passwordHosts(routes []node.Route, shared map[string]bool) []string {
	var out []string
	for _, r := range routes {
		if r.Access != nil && !r.Access.Login() {
			out = append(out, slices.DeleteFunc(slices.Clone(r.Hostnames), func(h string) bool { return !shared[h] })...)
		}
	}
	return out
}

// overlap reports whether a hostname is in both lists, or a wildcard in
// one covers it in the other.
func overlap(as, bs []string) bool {
	return slices.ContainsFunc(as, func(a string) bool {
		return slices.ContainsFunc(bs, func(b string) bool { return covers(a, b) || covers(b, a) })
	})
}

// dropPassword keeps a password from the app of a route with a login on
// the same hostname: a browser sends it along with every path under the
// one that asked.
var dropPassword = handler{Handler: "subroute", Routes: []route{{
	Match:  []match{{Header: map[string][]string{"Authorization": {"Basic *"}}}},
	Handle: []handler{{Handler: "headers", Request: &headerOps{Delete: []string{"Authorization"}}}},
}}}

// dropSessions keeps the session cookies of Dock logins from the apps of
// a hostname several services share: one service's app would get what
// opens another's.
var dropSessions = handler{Handler: "headers", Request: &headerOps{Replace: map[string][]replacement{"Cookie": {
	{SearchRegexp: `(^|;\s*)` + regexp.QuoteMeta(accessCookie) + `(\.[0-9a-f]+)?=[^;]*`},
	{SearchRegexp: `^;\s*`},
}}}}

func connectionPolicies(certs []node.Certificate) []connectionPolicy {
	ps := make([]connectionPolicy, 0, len(certs)+1)
	for _, c := range certs {
		ps = append(ps, connectionPolicy{Match: &handshakeMatch{SNI: c.Names}, CertificateSelection: &certSelection{AnyTag: []string{certTag(c)}}})
	}
	return append(ps, connectionPolicy{})
}

func certTag(c node.Certificate) string { return "dock:" + c.Names[0] }

func validateCerts(certs []node.Certificate) error {
	seen := map[string]bool{}
	for i, c := range certs {
		if len(c.Names) == 0 || len(c.ChainPEM) == 0 || len(c.KeyPEM) == 0 {
			return fmt.Errorf("certificate %d needs names, a chain and a key", i)
		}
		for _, n := range c.Names {
			if !validHostname(strings.TrimPrefix(n, "*.")) {
				return fmt.Errorf("certificate name %q is not a valid hostname or *.<hostname>", n)
			}
			if seen[n] {
				return fmt.Errorf("%s is covered by more than one certificate", n)
			}
			seen[n] = true
		}
	}
	return nil
}

func covers(name, host string) bool {
	if base, ok := strings.CutPrefix(name, "*."); ok {
		label, rest, found := strings.Cut(host, ".")
		return found && label != "" && rest == base
	}
	return name == host
}

const tunnelServer = "tunnel"

func addTunnelServer(servers map[string]server, opts Options, on bool, routes []route, logs *serverLogs) {
	if !on {
		return
	}
	servers[tunnelServer] = server{
		Listen:          []string{net.JoinHostPort(cmp.Or(opts.tunnelListenHost, "127.0.0.1"), strconv.Itoa(opts.TunnelPort))},
		Routes:          routes,
		AutomaticHTTPS:  automaticHTTPS{Disable: true},
		Logs:            logs,
		TrustedProxies:  &ipRanges{Source: "static", Ranges: loopback},
		ClientIPHeaders: []string{"CF-Connecting-IP", "X-Forwarded-For"},
	}
}

const trafficLogger = "dock"

func trafficLogging(addr string) *logging {
	const access = "http.log.access." + trafficLogger
	drop := fieldFilter{Filter: "delete"}
	return &logging{Logs: map[string]logConfig{
		"default": {Exclude: []string{access}},
		trafficLogger: {
			Writer: &logWriter{Output: "net", Address: "udp/" + addr, SoftStart: true},
			Encoder: &logEncoder{Format: "filter", Wrap: map[string]string{"format": "json"}, Fields: map[string]fieldFilter{
				"request>headers": drop, "request>tls": drop, "request>remote_ip": drop, "request>remote_port": drop,
				"request>client_ip": drop, "request>proto": drop,
				"resp_headers": drop, "user_id": drop, "bytes_read": drop,
			}},
			Include: []string{access},
		},
	}}
}

const (
	analyticsTagHeader = "X-Dock-Analytics"
	analyticsIPHeader  = "X-Dock-Client-Ip"
)

// analyticsRoute sends /_dock/a/* on a group's hostnames to the ingest
// (ADR 0037), ahead of the service's own route. The requests stay out of
// the access log, so traffic statistics don't count them, and carry the
// group's tag and the client's address as this server determined it.
func analyticsRoute(a node.AnalyticsHosts, addr string) route {
	return route{
		Match: []match{{Host: a.Hostnames, Path: []string{"/_dock/a/*"}}},
		Handle: []handler{
			{Handler: "vars", LogSkip: true},
			{Handler: "headers", Request: &headerOps{Set: map[string][]string{
				analyticsTagHeader: {a.Tag},
				analyticsIPHeader:  {"{http.vars.client_ip}"},
			}}},
			{Handler: "reverse_proxy", Upstreams: []upstream{{Dial: addr}}},
		},
		Terminal: true,
	}
}

// downloadLog marks the access log lines of requests for r's groups'
// Downloads with the group's site and service ("3.40"), which the
// traffic counter hands the analytics ingest as download events; nil
// when no group counts downloads.
func downloadLog(r node.Route) *handler {
	var routes []route
	for _, a := range r.Analytics {
		if len(a.Downloads) == 0 {
			continue
		}
		routes = append(routes, route{
			Match: []match{{Host: a.Hostnames, PathRegexp: &pathRegexp{Pattern: downloadPattern(a.Downloads)}}},
			Handle: []handler{
				{Handler: "log_append", Key: "dl", Value: a.Tag[:strings.LastIndexByte(a.Tag, '.')]},
			},
		})
	}
	if routes == nil {
		return nil
	}
	return &handler{Handler: "subroute", Routes: routes}
}

// downloadPattern is the regular expression for download paths, where *
// matches any run of characters, slashes included, as in excluded paths.
func downloadPattern(paths []string) string {
	alts := make([]string, len(paths))
	for i, p := range paths {
		parts := strings.Split(p, "*")
		for j, part := range parts {
			parts[j] = regexp.QuoteMeta(part)
		}
		alts[i] = strings.Join(parts, ".*")
	}
	return "^(?:" + strings.Join(alts, "|") + ")$"
}

// scriptInject is the dock_inject handler (cmd/dock-caddy, ADR 0106) that
// adds the analytics script to the HTML pages of r's hostnames whose
// groups have Script set, or nil for none, for a route that redirects or
// is stopped, and on a Caddy without the handler (Options.noInject).
func scriptInject(opts Options, r node.Route) *handler {
	if opts.noInject || opts.AnalyticsAddr == "" || r.RedirectTo != "" || r.Stopped != "" {
		return nil
	}
	var hosts []string
	for _, a := range r.Analytics {
		if a.Script {
			hosts = append(hosts, a.Hostnames...)
		}
	}
	if len(hosts) == 0 {
		return nil
	}
	return &handler{Handler: "dock_inject", Hosts: hosts, Src: ingest.ScriptPath}
}

// crawlRules is the dock_crawl handler (cmd/dock-caddy/crawl, ADR 0123)
// that blocks and slows the bots r's crawler rules name, or nil when they
// name none, for a route that redirects or is stopped, and on a Caddy
// without the handler (Options.noCrawl).
func crawlRules(opts Options, r node.Route) *handler {
	if opts.noCrawl || r.RedirectTo != "" || r.Stopped != "" {
		return nil
	}
	tokens := r.Crawlers.Tokens()
	if len(tokens) == 0 {
		return nil
	}
	h := &handler{Handler: "dock_crawl", Key: r.Key, PerMinute: bots.SlowPerMinute, Bots: make([]crawlBot, len(tokens))}
	for i, t := range tokens {
		h.Bots[i] = crawlBot(t)
	}
	return h
}

var headersHTTPS, headersHTTP = securityHeaders(true), securityHeaders(false)

func securityHeaders(https bool) []handler {
	out := make([]handler, 0, len(node.SecurityHeaders))
	for _, h := range node.SecurityHeaders {
		if h.Name == "Strict-Transport-Security" && !https {
			continue
		}
		out = append(out, handler{Handler: "headers", Response: &headerOps{
			Set:      map[string][]string{h.Name: {h.Value}},
			Deferred: true,
			Require:  &responseMatcher{Headers: map[string][]string{h.Name: nil}},
		}})
	}
	return out
}

var privateRanges = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7"}

func otlpRoute(addr string) route {
	return route{
		Match: []match{{Host: []string{node.TraceIngestHost}, RemoteIP: &remoteIP{Ranges: privateRanges}}},
		Handle: []handler{
			{Handler: "vars", LogSkip: true},
			{Handler: "reverse_proxy", Upstreams: []upstream{{Dial: addr}}},
		},
		Terminal: true,
	}
}

const (
	accessKeyHeader   = "X-Dock-Access-Key"
	accessLoginHeader = "X-Dock-Access-Login"
	// accessPathHeader is the route's Path.
	accessPathHeader = "X-Dock-Access-Path"

	accessProbeHeader = "X-Dock-Access-Probe"
	forwardedMethod   = "X-Forwarded-Method"
	forwardedURI      = "X-Forwarded-Uri"
)

const userHeaderAlias = "X_Dock_User"

func passwordAccess(check accessCheck, a *node.Access, headers []handler) []handler {
	basic := basicAuth(a, headers)
	if len(a.ProbeKey) == 0 || check.dial == "" {
		return basic
	}
	probe := match{Header: map[string][]string{"User-Agent": {uptimeAgent}, "Cookie": {"*" + accessCookie + "=*"}}}
	return []handler{{Handler: "subroute", Routes: []route{
		{Match: []match{probe}, Handle: probeAccess(check, a)},
		{Match: []match{{Not: []match{probe}}}, Handle: basic},
	}}}
}

// probeAccess lets Dock's uptime probe through a password-protected
// route (ADR 0030, "Uptime probes"): like loginAccess, but the check
// passes only a session naming access.ProbeUser, signed with the route's
// probe key, and answers anything else with a 401.
func probeAccess(check accessCheck, a *node.Access) []handler {
	return []handler{
		{Handler: "headers", Request: &headerOps{Set: map[string][]string{
			accessKeyHeader:   {base64.RawURLEncoding.EncodeToString(a.ProbeKey)},
			accessProbeHeader: {"1"},
			forwardedMethod:   {"{http.request.method}"},
			forwardedURI:      {"{http.request.uri}"},
		}}},
		{
			Handler:   "reverse_proxy",
			Upstreams: []upstream{{Dial: check.dial}},
			Rewrite:   &rewrite{Method: http.MethodGet, URI: check.path},
			HandleResponse: []responseHandler{{
				Match: responseMatch{StatusCode: []int{2}},
				Routes: []route{{Handle: []handler{{Handler: "headers", Request: &headerOps{
					Delete: []string{accessKeyHeader, accessProbeHeader, forwardedMethod, forwardedURI, userHeaderAlias},
					Set:    map[string][]string{access.UserHeader: {"{http.reverse_proxy.header." + access.UserHeader + "}"}},
				}}}}},
			}},
		},
	}
}

func basicAuth(a *node.Access, headers []handler) []handler {
	auth := []handler{
		{Handler: "authentication", Providers: &authProviders{HTTPBasic: httpBasic{
			Accounts:  []account{{Username: a.Username, Password: a.PasswordHash}},
			Hash:      hashAlg{Algorithm: "bcrypt"},
			HashCache: &struct{}{},
			Realm:     cmp.Or(a.Realm, "restricted"),
		}}},
		{Handler: "headers", Request: &headerOps{Delete: []string{userHeaderAlias}, Set: map[string][]string{access.UserHeader: {"{http.auth.user.id}"}}}},
	}
	if len(headers) == 0 {
		return auth
	}
	set, unset := &headerOps{Set: map[string][]string{}}, &headerOps{}
	for _, h := range headers {
		for name, v := range h.Response.Set {
			set.Set[name] = v
			unset.Delete = append(unset.Delete, name)
		}
	}
	return slices.Concat([]handler{{Handler: "headers", Response: set}}, auth[:1], []handler{{Handler: "headers", Response: unset}}, auth[1:])
}

func loginAccess(check accessCheck, a *node.Access, path string) []handler {
	ask := &headerOps{Delete: []string{accessProbeHeader}, Set: map[string][]string{
		accessKeyHeader:   {base64.RawURLEncoding.EncodeToString(a.Key)},
		accessLoginHeader: {a.LoginURL},
		forwardedMethod:   {"{http.request.method}"},
		forwardedURI:      {"{http.request.uri}"},
	}}
	if path == "" {
		ask.Delete = append(ask.Delete, accessPathHeader)
	} else {
		ask.Set[accessPathHeader] = []string{path}
	}
	return []handler{
		{Handler: "headers", Request: ask},
		{
			Handler:   "reverse_proxy",
			Upstreams: []upstream{{Dial: check.dial}},
			Rewrite:   &rewrite{Method: http.MethodGet, URI: check.path},
			HandleResponse: []responseHandler{{
				Match: responseMatch{StatusCode: []int{2}},
				Routes: []route{{Handle: []handler{{Handler: "headers", Request: &headerOps{
					Delete: []string{accessKeyHeader, accessLoginHeader, accessPathHeader, forwardedMethod, forwardedURI, userHeaderAlias},
					Set:    map[string][]string{access.UserHeader: {"{http.reverse_proxy.header." + access.UserHeader + "}"}},
				}}}}},
			}},
		},
	}
}

const wakeKeyHeader = "X-Dock-Wake"

const uptimeAgent = "dock-uptime/*"

// wakeCheck asks the wake check before an asleep environment's route
// proxies (ADR 0070). Its own 503 (waking) goes to the client as it is,
// but out of the access log: it is Dock's answer, not the app's 5xx.
func wakeCheck(check accessCheck, key string) []handler {
	return []handler{
		{Handler: "headers", Request: &headerOps{Set: map[string][]string{
			wakeKeyHeader:   {key},
			forwardedMethod: {"{http.request.method}"},
			forwardedURI:    {"{http.request.uri}"},
		}}},
		{
			Handler:   "reverse_proxy",
			Upstreams: []upstream{{Dial: check.dial}},
			Rewrite:   &rewrite{Method: http.MethodGet, URI: check.path},
			HandleResponse: []responseHandler{{
				Match: responseMatch{StatusCode: []int{2}},
				Routes: []route{{Handle: []handler{{Handler: "headers", Request: &headerOps{
					Delete: []string{wakeKeyHeader, forwardedMethod, forwardedURI},
				}}}}},
			}, {
				Match: responseMatch{StatusCode: []int{5}},
				Routes: []route{{Handle: []handler{
					{Handler: "vars", LogSkip: true},
					{Handler: "copy_response"},
				}}},
			}},
		},
	}
}

func redirect(location string) handler {
	return handler{
		Handler:    "static_response",
		StatusCode: 308,
		Headers:    map[string][]string{"Location": {location}},
	}
}

var traceHeaders = []string{
	"traceparent", "tracestate", "baggage",
	"b3", "X-B3-TraceId", "X-B3-SpanId", "X-B3-ParentSpanId", "X-B3-Sampled", "X-B3-Flags",
	"uber-trace-id", "x-datadog-trace-id", "x-datadog-parent-id", "x-datadog-sampling-priority", "x-datadog-origin",
	"sw8", "X-Amzn-Trace-Id",
}

// edgeTrace starts a trace at the edge (ADR 0075): the visitor's trace
// headers are dropped, so the internet can't pick trace IDs or force
// sampling, then Caddy's tracing handler starts a span, passes its
// traceparent to the app and puts the trace and span IDs in the request's
// access log line, from which the server's trace ingest makes the edge
// span. Caddy exports nothing itself: dock-caddy.service sets
// OTEL_TRACES_EXPORTER=none.
func edgeTrace() []handler {
	return []handler{
		{Handler: "headers", Request: &headerOps{Delete: traceHeaders}},
		{Handler: "tracing", Span: "edge"},
	}
}

func markerRoute(marker string) route {
	return route{Handle: []handler{{
		Handler:  "headers",
		Response: &headerOps{Set: map[string][]string{MarkerHeader: {marker}}, Deferred: true},
	}}}
}

func stoppedResponse(page, service string) handler {
	return handler{
		Handler:    "static_response",
		StatusCode: 503,
		Headers:    map[string][]string{"Content-Type": {"text/html; charset=utf-8"}, "Cache-Control": {"no-store"}},
		Body:       fmt.Sprintf(page, service),
	}
}

func notFoundRoute() route {
	return route{Handle: []handler{{
		Handler:    "static_response",
		StatusCode: 404,
		Headers:    map[string][]string{"Content-Type": {"text/html; charset=utf-8"}},
		Body:       notFoundPage,
	}}}
}

func listenAddr(port int) string { return ":" + strconv.Itoa(port) }

func portSuffix(scheme string, port int) string {
	if (scheme == "https" && port == 443) || (scheme == "http" && port == 80) {
		return ""
	}
	return ":" + strconv.Itoa(port)
}

func validateRoutes(opts Options, routes []node.Route) error {
	seen := map[string]bool{}
	for i, r := range routes {
		if len(r.Hostnames) == 0 {
			return fmt.Errorf("route %d has no hostnames", i)
		}
		if err := validateAccess(opts, r.Access); err != nil {
			return fmt.Errorf("route for %s: %w", r.Hostnames[0], err)
		}
		for _, a := range r.Analytics {
			if !validTag(a.Tag) {
				return fmt.Errorf("route for %s: analytics tag %q must be three numbers like 3.40.981", r.Hostnames[0], a.Tag)
			}
			for _, h := range a.Hostnames {
				if !slices.Contains(r.Hostnames, h) {
					return fmt.Errorf("route for %s: analytics hostname %s isn't one of the route's", r.Hostnames[0], h)
				}
			}
			for _, p := range a.Downloads {
				if !validDownload(p) {
					return fmt.Errorf("route for %s: download path %q must start with / and hold no placeholder, query or space", r.Hostnames[0], p)
				}
			}
		}
		if r.Key != "" && !validKey(r.Key) {
			return fmt.Errorf("route for %s: key %q must be lower-case letters and digits", r.Hostnames[0], r.Key)
		}
		if r.Upstream == "" && r.RedirectTo == "" && r.Stopped == "" {
			return fmt.Errorf("route for %s needs an upstream or a redirect target", r.Hostnames[0])
		}
		if r.Wake != "" && (opts.wakeCheck.dial == "" || !validWakeKey(r.Wake)) {
			return fmt.Errorf("route for %s: a wake key needs the wake check URL (Options.WakeURL) and must be digits, not %q", r.Hostnames[0], r.Wake)
		}
		if r.Stopped != "" && !validHostname(r.Stopped) {

			return fmt.Errorf("route for %s: stopped service name %q is not valid", r.Hostnames[0], r.Stopped)
		}
		if r.RedirectTo != "" && !validHostname(r.RedirectTo) {
			return fmt.Errorf("redirect target %q is not a valid hostname", r.RedirectTo)
		}
		if r.PathPrefix != "" && !validPathPrefix(r.PathPrefix) {
			return fmt.Errorf("path prefix %q must look like /a/b/", r.PathPrefix)
		}
		if err := validatePath(r); err != nil {
			return fmt.Errorf("route for %s: %w", r.Hostnames[0], err)
		}
		for _, h := range r.Hostnames {
			if !validHostname(strings.TrimPrefix(h, "*.")) {
				return fmt.Errorf("%q is not a valid hostname", h)
			}
			if r.Path != "" && node.WildcardHost(h) {
				return fmt.Errorf("route for %s%s: a wildcard hostname has no paths", h, r.Path)
			}
			if seen[h+r.Path] {
				return fmt.Errorf("%s is used by more than one route", h+r.Path)
			}
			seen[h+r.Path] = true
		}
	}
	return nil
}

func validatePath(r node.Route) error {
	if r.Path == "" {
		if r.StripPath {
			return errors.New("only a route with a path can strip it")
		}
		return nil
	}
	if p, err := node.NormalizePath(r.Path); err != nil || p != r.Path {
		return fmt.Errorf("path %q must look like /api or /api/v1", r.Path)
	}
	switch {
	case r.RedirectTo != "" || r.PathPrefix != "":
		return fmt.Errorf("path %s: a redirect or a path prefix takes none", r.Path)
	case r.Key == "":
		return fmt.Errorf("path %s needs a key, which its traffic is counted by", r.Path)
	}
	return nil
}

func validWakeKey(key string) bool {
	if key == "" || len(key) > 20 {
		return false
	}
	for _, c := range key {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func validateAccess(opts Options, a *node.Access) error {
	switch {
	case a == nil:
		return nil
	case a.Login() && a.PasswordHash != "":
		return errors.New("access needs a password or a login, not both")
	case a.Login() && opts.accessCheck.dial == "":
		return errors.New("login access needs the access check URL (Options.AccessURL)")
	case a.Login() && (a.LoginURL == "" || strings.ContainsAny(a.LoginURL, "{} \n")):
		return fmt.Errorf("login URL %q is not valid", a.LoginURL)
	case a.Login():
		return nil
	case !strings.HasPrefix(a.PasswordHash, "$2") || strings.ContainsAny(a.PasswordHash, "{}"):
		return errors.New("access needs a bcrypt password hash or a login key")
	case a.Username == "" || strings.ContainsAny(a.Username, "{}:") || strings.ContainsFunc(a.Username, unicode.IsControl):
		return fmt.Errorf("username %q is not valid", a.Username)
	}
	return nil
}

func validTag(t string) bool {
	parts := strings.Split(t, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" || len(p) > 19 || strings.Trim(p, "0123456789") != "" {
			return false
		}
	}
	return true
}

func validDownload(p string) bool {
	return strings.HasPrefix(p, "/") && len(p) <= 200 && !strings.ContainsFunc(p, func(r rune) bool {
		return r <= ' ' || r == 0x7f || strings.ContainsRune("{}?#", r)
	})
}

func validPathPrefix(p string) bool {
	if len(p) < 2 || p[0] != '/' || p[len(p)-1] != '/' || strings.Contains(p, "//") {
		return false
	}
	for _, c := range p {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '/' {
			return false
		}
	}
	return true
}

func validHostname(h string) bool {
	if h == "" || len(h) > 253 || h[0] == '.' || h[0] == '-' || h[len(h)-1] == '.' {
		return false
	}
	for _, c := range h {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '.' {
			return false
		}
	}
	return true
}
