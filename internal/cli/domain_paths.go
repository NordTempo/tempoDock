package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// cutPath splits what `domain add` and `domain remove` take into its
// hostname and path: "shop.example.com/api" has one, "shop.example.com"
// and "shop.example.com/" don't.
func cutPath(arg string) (host, path string, ok bool) {
	host, rest, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "https://"), "http://"), "/")
	if rest == "" {
		return arg, "", false
	}
	return host, "/" + rest, true
}

// pathsTo lists the paths of other services' domains that go to a
// service; none on a server that has no paths yet.
func pathsTo(ctx context.Context, s *session, t target) ([]apitypes.DomainPath, error) {
	paths, err := get[[]apitypes.DomainPath](ctx, s, t.servicePath()+"/paths")
	if e, ok := errors.AsType[*output.Error](err); ok && e.Exit == output.ExitNotFound {
		return nil, nil
	}
	return paths, err
}

// addPath sends a path of a domain to the service, following the redeploy
// that publishes its port when there is one.
func (g *globals) addPath(ctx context.Context, f domainFlags, req apitypes.SetPathRequest) error {
	s, t, err := g.open(f.targetFlags, needService)
	if err != nil {
		return err
	}
	var w *watcher
	if !f.detach {
		if w, err = g.watch(ctx, s, t); err != nil {
			return err
		}
		defer w.close()
	}
	pc, err := send[apitypes.PathChange](ctx, s, http.MethodPut, t.servicePath()+"/paths", req)
	if err != nil {
		return err
	}
	p := pc.Path
	if !g.io.JSON {
		_, _ = fmt.Fprintf(g.io.Out, "%s%s and everything under it → %s; the rest of %s stays with %s\n", p.Hostname, p.Path, p.Service, p.Hostname, p.Of())
	}
	if pc.Release != nil {
		if err := g.followPublish(ctx, s, w, p.Service, *pc.Release); err != nil {
			return err
		}
		p.Running = w != nil
		pc.Path = p
	}
	return g.io.Print(pc, func() error {
		switch {
		case !p.Running && pc.Release != nil:
			g.io.Progressf("%s answers once that release is live.", p.URL)
		case !p.Running:
			g.io.Warnf("%s isn't running, so %s answers 503 until it is.", p.Service, p.URL)
		case p.DomainStatus != apitypes.DomainActive:
			where := p.DomainService
			if p.OtherProject {
				where += " -p " + p.DomainProject + " -e " + p.DomainEnvironment
			}
			g.io.Warnf("%s isn't live yet (%s). See `dock domain list -s %s`.", p.Hostname, strings.ReplaceAll(string(p.DomainStatus), "_", " "), where)
		default:
			_, err := fmt.Fprintf(g.io.Out, "%s is live.\n", p.URL)
			return err
		}
		return nil
	})
}

// pathWords is what a path does, for `domain list`: "goes to api".
func pathWords(words string, p apitypes.DomainPath) string {
	if !p.Running {
		words += " (not running)"
	}
	return words
}

// followPublish waits for the release that publishes a service's port,
// and fails when it does. Without a watcher it only names the release.
func (g *globals) followPublish(ctx context.Context, s *session, w *watcher, service string, rel apitypes.Release) error {
	if !g.io.JSON {
		g.io.Progressf("Redeploying %s to publish its port (release %d)", service, rel.Number)
	}
	if w == nil {
		return nil
	}
	rels, err := w.follow(ctx, []apitypes.Release{rel})
	if err != nil {
		return interrupted(err, rels)
	}
	if st := rels[0].Status; st == apitypes.ReleaseFailed || st == apitypes.ReleaseCanceled {
		if !g.io.JSON {
			g.printLastOutput(g.viewRelease(ctx, s, rels[0], defaultLogLines))
		}
		return releaseFailure(ctx, s, rels[0])
	}
	return nil
}

func (g *globals) removePath(ctx context.Context, f targetFlags, host, path string, yes bool) error {
	s, t, err := g.open(f, needService)
	if err != nil {
		return err
	}
	if !yes {
		if err := g.io.Confirm(fmt.Sprintf("Remove the path %s%s from %s? A shorter path's service gets it immediately, or the domain's own.", host, path, t), "yes"); err != nil {
			return err
		}
	}
	q := url.Values{"hostname": {host}, "path": {path}}
	if err := del(ctx, s, t.servicePath()+"/paths?"+q.Encode()); err != nil {
		return err
	}
	v := struct {
		Hostname string `json:"hostname"`
		Path     string `json:"path"`
		Removed  bool   `json:"removed"`
	}{host, path, true}
	return g.io.Print(v, func() error {
		g.io.Successf("Removed the path %s%s", host, path)
		return nil
	})
}
