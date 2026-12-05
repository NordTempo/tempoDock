package ingest

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/NordTempo/tempoDock/internal/node"
)

// Rules are what each site's ingest leaves out (ADR 0037): excluded paths
// and ignored client addresses, set by the control plane with the salts
// and kept in a file, so a restarted server applies them at once.
type Rules struct {
	path  string
	sites atomic.Pointer[map[int64]siteRules]
}

// siteRules are one site's rules, ready to match.
type siteRules struct {
	paths         []string
	nets          []netip.Prefix
	errorsOff     bool
	replayPercent int
	maskAllText   bool
	// consent is what the script holds back until dock.consent(true):
	// 0 nothing, consentReplay or consentAll.
	consent uint8
	// remember hashes a person ID with the yearly salt too (ADR 0122).
	remember bool
}

// What a site's script holds back until the page calls dock.consent(true)
// (ADR 0085), as the script's config says it (c.c).
const (
	consentReplay = 1
	consentAll    = 2
)

// OpenRules reads the rules kept at path (none if it doesn't exist).
func OpenRules(path string) (*Rules, error) {
	r := &Rules{path: path}
	empty := map[int64]siteRules{}
	r.sites.Store(&empty)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	var stored map[int64]node.SiteRules
	if err := json.Unmarshal(b, &stored); err != nil {
		return nil, err
	}
	r.load(stored)
	return r, nil
}

// Set replaces every site's rules and keeps them.
func (r *Rules) Set(sites map[int64]node.SiteRules) error {
	b, err := json.Marshal(sites)
	if err != nil {
		return err
	}
	if r.path != "" {
		if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
			return err
		}
		tmp := r.path + ".tmp"
		if err := os.WriteFile(tmp, b, 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, r.path); err != nil {
			return err
		}
	}
	r.load(sites)
	return nil
}

// load compiles rules for matching.
func (r *Rules) load(sites map[int64]node.SiteRules) {
	m := make(map[int64]siteRules, len(sites))
	for id, s := range sites {
		sr := siteRules{paths: s.ExcludedPaths, errorsOff: s.ErrorsOff, replayPercent: min(max(s.ReplayPercent, 0), 100), maskAllText: s.MaskAllText,
			remember: s.Remember}
		switch s.Consent {
		case "replay":
			sr.consent = consentReplay
		case "all":
			sr.consent = consentAll
		}
		for _, ip := range s.IgnoredIPs {
			if p, err := netip.ParsePrefix(ip); err == nil {
				sr.nets = append(sr.nets, p.Masked())
			} else if a, err := netip.ParseAddr(ip); err == nil {
				sr.nets = append(sr.nets, netip.PrefixFrom(a, a.BitLen()))
			}
		}
		m[id] = sr
	}
	r.sites.Store(&m)
}

// skip reports whether a site's rules leave out an event on path from ip.
// No rules is a map lookup.
func (r *Rules) skip(site int64, path, ip string) bool {
	sr, ok := r.site(site)
	if !ok {
		return false
	}
	for _, p := range sr.paths {
		if globMatch(p, path) {
			return true
		}
	}
	if len(sr.nets) > 0 {
		if a, err := netip.ParseAddr(ip); err == nil {
			a = a.Unmap()
			for _, n := range sr.nets {
				if n.Contains(a) {
					return true
				}
			}
		}
	}
	return false
}

// site is a site's rules: none for nil or empty Rules.
func (r *Rules) site(id int64) (siteRules, bool) {
	if r == nil {
		return siteRules{}, false
	}
	m := r.sites.Load()
	if m == nil {
		return siteRules{}, false
	}
	sr, ok := (*m)[id]
	return sr, ok
}

// collectsErrors reports whether a site collects errors and Web Vitals:
// on unless its rules turn them off.
func (r *Rules) collectsErrors(site int64) bool {
	sr, _ := r.site(site)
	return !sr.errorsOff
}

// replay is a site's share of page loads to record (0: none) and whether
// its replays mask all text.
func (r *Rules) replay(site int64) (percent int, maskAllText bool) {
	sr, _ := r.site(site)
	return sr.replayPercent, sr.maskAllText
}

// consent is what a site's script holds back until dock.consent(true):
// 0 nothing, consentReplay or consentAll.
func (r *Rules) consent(site int64) uint8 {
	sr, _ := r.site(site)
	return sr.consent
}

// globMatch matches s against pattern, where * matches any run of
// characters (slashes included) and everything else itself.
func globMatch(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return strings.HasSuffix(s, last)
}

// remembers reports whether a site remembers visitors across days.
func (r *Rules) remembers(site int64) bool {
	sr, _ := r.site(site)
	return sr.remember
}
