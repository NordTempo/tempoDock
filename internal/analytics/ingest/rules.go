package ingest

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"net/netip"
	"net/url"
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

type siteRules struct {
	paths         []string
	nets          []netip.Prefix
	errorsOff     bool
	replayPercent int
	maskAllText   bool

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

func (r *Rules) load(sites map[int64]node.SiteRules) {
	m := make(map[int64]siteRules, len(sites))
	for id, s := range sites {
		sr := siteRules{errorsOff: s.ErrorsOff, replayPercent: min(max(s.ReplayPercent, 0), 100), maskAllText: s.MaskAllText,
			remember: s.Remember}
		for _, p := range s.ExcludedPaths {
			sr.paths = append(sr.paths, p, readable(p))
		}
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

// readable is a path as people read and write it, without the escapes a
// browser puts in.
func readable(path string) string {
	if p, err := url.PathUnescape(path); err == nil {
		return p
	}
	return path
}

func (r *Rules) skip(site int64, path, ip string) bool {
	sr, ok := r.site(site)
	if !ok {
		return false
	}
	plain := path
	if i := strings.LastIndexByte(path, '%'); i >= 0 && len(path)-i < 3 {
		plain = path[:i] // an escape cut in two by maxPath
	}
	plain = readable(plain)
	for _, p := range sr.paths {
		if globMatch(p, path) || globMatch(p, plain) {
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

func (r *Rules) collectsErrors(site int64) bool {
	sr, _ := r.site(site)
	return !sr.errorsOff
}

func (r *Rules) replay(site int64) (percent int, maskAllText bool) {
	sr, _ := r.site(site)
	return sr.replayPercent, sr.maskAllText
}

func (r *Rules) consent(site int64) uint8 {
	sr, _ := r.site(site)
	return sr.consent
}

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

func (r *Rules) remembers(site int64) bool {
	sr, _ := r.site(site)
	return sr.remember
}
