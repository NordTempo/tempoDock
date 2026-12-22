package core

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/perms"
	"github.com/NordTempo/tempoDock/internal/store"
)

const secretMask = "*****"

const minSecretLen = 6

// revealsAt reports whether a may see secret values in an environment
// (ADR 0080: variables.read_secret where they are). envID 0 asks for every
// environment of the project, projectID 0 for every one of the org (the
// org's variables reach them all); a grant somewhere else doesn't count.
// Actors grants don't decide reveal as admins did before, inside their
// token's limit.
func (a Actor) revealsAt(projectID, envID int64, kind uint8) bool {
	if !a.hasGrants {
		return a.require(apitypes.ScopeAdmin, "revealing secret values") == nil && a.limitCovers(projectID, envID)
	}
	for _, g := range a.grants {
		if !g.perms.Has(perms.VariablesReadSecret) {
			continue
		}
		every := g.kinds == uint8(perms.AllKinds)
		switch {
		case projectID == 0:
			if g.project == 0 && g.env == 0 && every {
				return true
			}
		case envID == 0:
			if (g.project == 0 || g.project == projectID) && g.env == 0 && every {
				return true
			}
		case modelAllows(g, perms.VariablesReadSecret, projectID, envID, kind):
			return true
		}
	}
	return false
}

func (a Actor) revealsIn(es envScope) bool {
	return a.revealsAt(es.project.ID, es.env.ID, perms.EnvKind(es.env))
}

// requireReveal checks a may reveal secret values at a place (revealsAt;
// es zero for the whole org) after a recent sign-in (ADR 0057).
func (a Actor) requireReveal(es envScope) error {
	if err := a.mayReveal(es, "revealing secret values"); err != nil {
		return err
	}
	return a.requireRecent("revealing secret values")
}

func (a Actor) mayReveal(es envScope, action string) error {
	ok := a.revealsAt(0, 0, 0)
	if es.env.ID != 0 {
		ok = a.revealsIn(es)
	}
	switch {
	case ok:
		return nil
	case !a.hasGrants && es.env.ID != 0:
		return a.require(apitypes.ScopeAdmin, action)
	case !a.hasGrants && a.limited():

		return a.refuseLimit(apitypes.ScopeAdmin, action, "", fmt.Sprintf("%s is limited to %s; %s of the organization requires an unlimited admin token", a, a.limitName(), action))
	case !a.hasGrants:
		return a.require(apitypes.ScopeAdmin, action)
	case es.env.ID != 0:
		return a.refuseGrant(apitypes.ScopeAdmin, "revealing secret values", es.String())
	}
	return a.refuseGrant(apitypes.ScopeAdmin, "revealing secret values", a.orgName())
}

func (c *Core) logRedactor(a Actor, es envScope, rel store.Release) (*redactor, error) {
	if a.revealsIn(es) {
		return nil, nil
	}
	return c.releaseRedactor(rel)
}

func (c *Core) releaseRedactor(rel store.Release) (*redactor, error) {
	cfg, err := c.openConfig(rel)
	if err != nil {
		return nil, err
	}
	return newRedactor(cfg.Env), nil
}

func (c *Core) shownCommand(rel store.Release, cmd string, limit int) string {
	red, err := c.releaseRedactor(rel)
	if err != nil {
		c.log.Warn("mask a command", "release", rel.ID, "err", err)
		return "(command not shown)"
	}
	if masked, ok := red.line(cmd); ok {
		cmd = masked
	}
	return cleanLine(cmd, limit)
}

type redactor struct {
	longest int

	starts *matcher

	prefixes func() *matcher
}

// newRedactor masks the values of a service's variables, not those the
// platform sets (validKey).
func newRedactor(env map[string]string) *redactor {
	values := make([]string, 0, len(env))
	for k, v := range env {
		if validKey(k) == nil {
			values = append(values, v)
		}
	}
	return maskValues(values)
}

// maskValues masks each line of values that is long enough to be a
// secret; nil when none is.
func maskValues(values []string) *redactor {
	var secrets []string
	for _, v := range values {
		for line := range strings.Lines(v) {
			if line = strings.TrimRight(line, "\r\n"); len(line) >= minSecretLen {
				secrets = append(secrets, line)
			}
		}
	}
	if len(secrets) == 0 {
		return nil
	}
	slices.Sort(secrets)
	secrets = slices.Compact(secrets)
	r := &redactor{}

	var all []byte
	for _, s := range secrets {
		r.longest = max(r.longest, len(s))
		all = append(all, s...)
		slices.Reverse(all[len(all)-len(s):])
	}
	reversed, rest := make([]string, len(secrets)), string(all)
	for i, s := range secrets {
		reversed[i], rest = rest[:len(s)], rest[len(s):]
	}
	r.starts = newMatcher(reversed)

	r.prefixes = sync.OnceValue(func() *matcher { return newMatcher(secrets) })
	return r
}

func (r *redactor) line(s string) (string, bool) {
	if r == nil {
		return s, false
	}
	var few [4]found
	at := findBackwards(r.starts, s, few[:0])
	if len(at) == 0 {
		return s, false
	}
	out, _ := maskFound(make([]byte, 0, len(s)), s, len(s), at)
	return string(out), true
}

func (r *redactor) appendMasked(dst, src []byte, final bool) ([]byte, int) {
	hold := len(src)
	if !final {
		hold = max(0, len(src)-(r.longest-1))
	}
	var at []found
	return r.appendMaskedTo(dst, src, hold, &at)
}

func (r *redactor) appendMaskedTo(dst, src []byte, hold int, at *[]found) ([]byte, int) {
	*at = findBackwards(r.starts, src, (*at)[:0])
	return maskFound(dst, src, hold, *at)
}

func maskFound[T string | []byte](dst []byte, src T, hold int, at []found) ([]byte, int) {
	pos := 0
	for _, f := range slices.Backward(at) {
		if f.at < pos {
			continue
		}
		if f.at >= hold {
			break
		}
		dst = append(append(dst, src[pos:f.at]...), secretMask...)
		pos = f.at + f.n
	}
	end := max(pos, hold)
	return append(dst, src[pos:end]...), end
}

const redactChunk = 32 << 10

func (r *redactor) reader(rc io.ReadCloser) io.ReadCloser {
	if r == nil {
		return rc
	}

	size := redactChunk + r.longest
	rr := &redactReader{src: rc, red: r, in: make([]byte, 0, size), out: make([]byte, 0, size)}
	rr.at = rr.few[:0]
	return rr
}

type redactReader struct {
	src io.ReadCloser
	red *redactor
	in  []byte
	out []byte
	off int
	err error
	at  []found
	few [16]found
}

// Read implements io.Reader.
func (rr *redactReader) Read(p []byte) (int, error) {
	for rr.off == len(rr.out) {
		if rr.err != nil {
			return 0, rr.err
		}
		n, err := rr.src.Read(rr.in[len(rr.in):cap(rr.in)])
		rr.in = rr.in[:len(rr.in)+n]
		rr.err = err
		var used int
		hold := len(rr.in)
		if err == nil {
			hold = max(0, hold-(rr.red.longest-1))
		}
		rr.out, used = rr.red.appendMaskedTo(rr.out[:0], rr.in, hold, &rr.at)
		rr.off = 0
		rr.in = rr.in[:copy(rr.in, rr.in[used:])]
	}
	n := copy(p, rr.out[rr.off:])
	rr.off += n
	return n, nil
}

// Close implements io.Closer.
func (rr *redactReader) Close() error { return rr.src.Close() }

func (r *redactor) writer(w io.Writer) (io.Writer, func() error) {
	if r == nil {
		return w, func() error { return nil }
	}
	rw := &redactWriter{dst: w, red: r}
	return rw, rw.flush
}

type redactWriter struct {
	dst     io.Writer
	red     *redactor
	pending []byte
	out     []byte
	at      []found
}

// Write implements io.Writer: it masks what can't be part of a secret
// still being written, and keeps the rest for the next write.
func (rw *redactWriter) Write(p []byte) (int, error) {
	rw.pending = append(rw.pending, p...)
	hold := len(rw.pending) - rw.red.secretPrefixAt(rw.pending)
	var used int
	rw.out, used = rw.red.appendMaskedTo(rw.out[:0], rw.pending, hold, &rw.at)
	rw.pending = rw.pending[:copy(rw.pending, rw.pending[used:])]
	if len(rw.out) > 0 {
		if _, err := rw.dst.Write(rw.out); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (rw *redactWriter) flush() error {
	if len(rw.pending) == 0 {
		return nil
	}
	out, _ := rw.red.appendMaskedTo(rw.out[:0], rw.pending, len(rw.pending), &rw.at)
	rw.pending = rw.pending[:0]
	_, err := rw.dst.Write(out)
	return err
}

func (r *redactor) secretPrefixAt(b []byte) int {
	return r.prefixes().tail(b[max(0, len(b)-(r.longest-1)):])
}

func (c *Core) publishBuildLog(ss svcScope, red *redactor, l apitypes.BuildLogLine) {
	masked, ok := red.line(l.Text)
	if !ok {
		c.publish(ss, apitypes.Event{Type: apitypes.EventBuildLog, BuildLog: &l})
		return
	}
	raw := l
	c.publishTo(ss, apitypes.Event{Type: apitypes.EventBuildLog, BuildLog: &raw}, secretsRevealed)
	l.Text = masked
	c.publishTo(ss, apitypes.Event{Type: apitypes.EventBuildLog, BuildLog: &l}, secretsMasked)
}
