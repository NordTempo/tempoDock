package sites

import (
	"context"
	"encoding/json/v2"
	"net/netip"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

func builtinDefaults() apitypes.SiteSettings {
	f, t := false, true
	sample, events, replays, errs := 20, 396, 30, 90
	paths, ips, downloads, domain, consent, crawlers := []string{}, []string{}, []string{}, "", apitypes.ConsentReplay, map[string]string{}
	return apitypes.SiteSettings{
		Consent: &consent, Replay: &f, ReplaySampleRate: &sample, MaskAllText: &f, ErrorsAndVitals: &t, AutoScript: &t, RememberVisitors: &f,
		EventRetentionDays: &events, ReplayRetentionDays: &replays, ErrorRetentionDays: &errs,
		ExcludedPaths: &paths, IgnoredIPs: &ips, Downloads: &downloads, Public: &f, PublicDomain: &domain, PublicErrors: &f, Crawlers: &crawlers,
	}
}

func over[T any](base, o *T) *T {
	if o != nil {
		return o
	}
	return base
}

// Merge is base with every setting o sets over it.
func Merge(base, o apitypes.SiteSettings) apitypes.SiteSettings {
	return apitypes.SiteSettings{
		Consent: over(base.Consent, o.Consent),
		Replay:  over(base.Replay, o.Replay), ReplaySampleRate: over(base.ReplaySampleRate, o.ReplaySampleRate),
		MaskAllText: over(base.MaskAllText, o.MaskAllText), ErrorsAndVitals: over(base.ErrorsAndVitals, o.ErrorsAndVitals),
		AutoScript:          over(base.AutoScript, o.AutoScript),
		RememberVisitors:    over(base.RememberVisitors, o.RememberVisitors),
		EventRetentionDays:  over(base.EventRetentionDays, o.EventRetentionDays),
		ReplayRetentionDays: over(base.ReplayRetentionDays, o.ReplayRetentionDays),
		ErrorRetentionDays:  over(base.ErrorRetentionDays, o.ErrorRetentionDays),
		ExcludedPaths:       over(base.ExcludedPaths, o.ExcludedPaths), IgnoredIPs: over(base.IgnoredIPs, o.IgnoredIPs),
		Downloads: over(base.Downloads, o.Downloads),
		Public:    over(base.Public, o.Public), PublicDomain: over(base.PublicDomain, o.PublicDomain),
		PublicErrors: over(base.PublicErrors, o.PublicErrors),
		Crawlers:     over(base.Crawlers, o.Crawlers),
	}
}

// Reset clears the settings named (as the API spells them) in s, so
// the defaults apply again.
func Reset(s *apitypes.SiteSettings, names []string) error {
	for _, n := range names {
		switch n {
		case "consent":
			s.Consent = nil
		case "replay":
			s.Replay = nil
		case "replay_sample_rate":
			s.ReplaySampleRate = nil
		case "mask_all_text":
			s.MaskAllText = nil
		case "errors_and_vitals":
			s.ErrorsAndVitals = nil
		case "auto_script":
			s.AutoScript = nil
		case "remember_visitors":
			s.RememberVisitors = nil
		case "event_retention_days":
			s.EventRetentionDays = nil
		case "replay_retention_days":
			s.ReplayRetentionDays = nil
		case "error_retention_days":
			s.ErrorRetentionDays = nil
		case "excluded_paths":
			s.ExcludedPaths = nil
		case "ignored_ips":
			s.IgnoredIPs = nil
		case "downloads":
			s.Downloads = nil
		case "public":
			s.Public = nil
		case "public_domain":
			s.PublicDomain = nil
		case "public_errors":
			s.PublicErrors = nil
		case "crawlers":
			s.Crawlers = nil
		default:
			return invalid("%q is not a site setting; see `dock analytics site set --help`", n)
		}
	}
	return nil
}

// AddsScript reports whether Caddy adds the script to a site's pages
// (ADR 0106): auto_script on, and never for consent none, whose pages load
// the script only once the visitor consents.
func AddsScript(s apitypes.SiteSettings) bool {
	return *s.AutoScript && *s.Consent != apitypes.ConsentNone
}

// TouchesRoutes reports whether changing set, or resetting reset,
// changes how the proxy serves a site.
func TouchesRoutes(set apitypes.SiteSettings, reset []string) bool {
	return set.AutoScript != nil || set.Consent != nil || set.Crawlers != nil || set.Downloads != nil ||
		slices.ContainsFunc(reset, func(n string) bool {
			return n == "auto_script" || n == "consent" || n == "crawlers" || n == "downloads"
		})
}

// Check refuses settings out of range.
func Check(s apitypes.SiteSettings) error {
	if c := s.Consent; c != nil && *c != apitypes.ConsentNone && *c != apitypes.ConsentReplay && *c != apitypes.ConsentAll {
		return invalid("consent is none, replay or all, not %q", *c)
	}
	if r := s.ReplaySampleRate; r != nil && (*r < 1 || *r > 100) {
		return invalid("the replay sample rate is a percentage from 1 to 100")
	}
	for _, d := range []*int{s.EventRetentionDays, s.ReplayRetentionDays, s.ErrorRetentionDays} {
		if d != nil && (*d < 1 || *d > 3650) {
			return invalid("retention is 1 to 3650 days")
		}
	}
	if p := s.ExcludedPaths; p != nil {
		if len(*p) > 50 {
			return invalid("at most 50 excluded paths")
		}
		for _, path := range *p {
			if !strings.HasPrefix(path, "/") || len(path) > 200 {
				return invalid("excluded path %q must start with / (and * matches anything), at most 200 characters", path)
			}
		}
	}
	if p := s.Downloads; p != nil {
		if len(*p) > 20 {
			return invalid("at most 20 download paths")
		}
		for _, path := range *p {
			if !strings.HasPrefix(path, "/") || len(path) > 200 || strings.ContainsFunc(path, func(r rune) bool {
				return r <= ' ' || r == 0x7f || strings.ContainsRune("{}?#", r)
			}) {
				return invalid("download path %q must start with / (and * matches anything), with no query, spaces or control characters, at most 200 characters", path)
			}
		}
	}
	if s.Crawlers != nil {
		if len(*s.Crawlers) > 100 {
			return invalid("at most 100 crawler rules")
		}
		if err := CrawlerRules(s).Check(); err != nil {
			return invalid("crawler rule %v", err)
		}
	}
	if ips := s.IgnoredIPs; ips != nil {
		if len(*ips) > 50 {
			return invalid("at most 50 ignored addresses")
		}
		for _, ip := range *ips {
			if _, err := parseIPRange(ip); err != nil {
				return invalid("ignored address %q must be an IP address or a CIDR range like 203.0.113.0/24", ip)
			}
		}
	}
	return nil
}

func parseIPRange(s string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

// Defaults are the settings every site starts from: Dock's own with the
// operator's site defaults over them.
func (s *Service) Defaults(ctx context.Context) (apitypes.SiteSettings, error) {
	defaults := builtinDefaults()
	st, err := s.d.Store.GetAnalyticsSettings(ctx)
	if store.IsNotFound(err) {
		return defaults, nil
	}
	if err != nil {
		return defaults, err
	}
	var set apitypes.SiteSettings
	if err := json.Unmarshal([]byte(st.SiteDefaults), &set); err != nil {
		return defaults, err
	}
	return Merge(defaults, set), nil
}

// Overrides are a site's own settings, the ones it sets over the
// defaults.
func Overrides(s store.Site) apitypes.SiteSettings {
	var o apitypes.SiteSettings
	_ = json.Unmarshal([]byte(s.Settings), &o)
	return o
}

// Settings is a site's settings in force: the defaults with its own
// over them.
func (s *Service) Settings(ctx context.Context, site store.Site) (apitypes.SiteSettings, error) {
	defaults, err := s.Defaults(ctx)
	if err != nil {
		return apitypes.SiteSettings{}, err
	}
	return Merge(defaults, Overrides(site)), nil
}
