package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// copyStep is one service of an image copy. Its release waits for the
// one before it and fails without starting when that one failed, so
// services deploy one at a time and stop at the first failure.
type copyStep struct {
	service string

	from              store.Release
	imageRef, imageID string
	prev              *copyStep

	// ownCommand starts the release with its service's start command, not
	// the one in the copied release's dock.toml.
	ownCommand bool

	done     chan struct{}
	ok       bool
	canceled bool
}

func (p *copyStep) stopper() *copyStep {
	if p.prev != nil && !p.prev.ok {
		return p.prev.stopper()
	}
	return p
}

func (c *Core) copyImages(ctx context.Context, a Actor, src, dst envScope, names []string) (apitypes.CopyResult, error) {
	out, _, err := c.copyImageSteps(ctx, a, src, dst, names)
	return out, err
}

// copyImageSteps deploys the images serving in src to the services of
// the same name in dst, for clones and previews: per service, a release
// in dst with the same image (by registry digest when it has one, else
// by local image ID or reference) and dst's own
// variables, settings and staged changes, deployed through the normal
// health-checked path, one at a time in name order. Nothing is rebuilt.
// Services missing in dst, without an active release in src, whose image
// can't reach dst's server, or already deploying in dst are skipped and
// listed. A release that can't be created stops the copy: once earlier
// ones started, it and the services after it are skipped as failed;
// before that, its error is returned. It also returns the last release's
// step (nil when none started): its done closes once every release of the
// copy finished, since each waits for the one before. Preview copies
// (ADR 0092) wait on it before loading a database.
func (c *Core) copyImageSteps(ctx context.Context, a Actor, src, dst envScope, names []string) (apitypes.CopyResult, *copyStep, error) {
	out := apitypes.CopyResult{From: src.env.Name, To: dst.env.Name, Copied: []apitypes.CopiedService{}, Skipped: []apitypes.SkippedService{}}
	if _, err := c.runtimeFor(dst.env.ServerID); err != nil {
		return out, nil, err
	}
	srcSvcs, err := c.store.ListServices(ctx, src.env.ID)
	if err != nil {
		return out, nil, err
	}
	dstSvcs, err := c.store.ListServices(ctx, dst.env.ID)
	if err != nil {
		return out, nil, err
	}
	actives, err := c.store.ListCopyableReleases(ctx, src.env.ID)
	if err != nil {
		return out, nil, err
	}
	live := func(svcs []store.Service, name string) (store.Service, bool) {
		i := slices.IndexFunc(svcs, func(s store.Service) bool { return s.Name == name && s.ArchivedAt == nil })
		if i < 0 {
			return store.Service{}, false
		}
		return svcs[i], true
	}
	for _, name := range names {
		if _, ok := live(srcSvcs, name); !ok {
			return out, nil, notFound("service %s not found in %s", name, src)
		}
	}
	if len(names) == 0 {
		for _, s := range srcSvcs {
			if s.ArchivedAt == nil {
				names = append(names, s.Name)
			}
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)

	skip := func(name string, reason apitypes.SkipReason, format string, args ...any) {
		out.Skipped = append(out.Skipped, apitypes.SkippedService{Service: name, Reason: reason, Message: fmt.Sprintf(format, args...)})
	}
	sameServer := src.env.ServerID == dst.env.ServerID
	var prev *copyStep

	var failed error
	for n, name := range names {
		i := slices.IndexFunc(actives, func(r store.ListCopyableReleasesRow) bool { return r.ServiceName == name })
		if i < 0 {
			skip(name, apitypes.SkipNoActiveRelease, "%s has no active release in %s", name, src.env.Name)
			continue
		}
		from := actives[i].Release
		target, ok := live(dstSvcs, name)
		if !ok {
			skip(name, apitypes.SkipMissingInTarget, "%s doesn't exist in %s", name, dst.env.Name)
			continue
		}
		ref, id, ok := c.copiedImage(from, sameServer)
		if !ok {
			skip(name, apitypes.SkipNoDigest, "release %d of %s in %s isn't in the registry, and %s runs on another server; deploy it to %s again with the registry enabled",
				from.Number, name, src.env.Name, dst.env.Name, src.env.Name)
			continue
		}

		step := &copyStep{service: name, from: from, imageRef: ref, imageID: id, prev: prev, done: make(chan struct{})}
		ss := svcScope{dst, target}
		rel, err := c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourcePromote, copied: step, applyStaged: true})
		if CodeOf(err) == apitypes.CodeDeployInProgress {
			skip(name, apitypes.SkipDeployInProgress, "%s is deploying in %s already", name, dst.env.Name)
			continue
		}
		if err != nil && prev == nil {
			return out, nil, err
		}
		if err != nil {

			skip(name, apitypes.SkipFailed, "%s couldn't start in %s: %s", name, dst.env.Name, c.errorLine(err))
			for _, rest := range names[n+1:] {
				skip(rest, apitypes.SkipFailed, "not deployed: %s failed first", name)
			}
			break
		}
		prev = step
		c.releaseEvent(ctx, ss, rel, fmt.Sprintf("Deploying the image of release %d in %s (%s)", from.Number, src.env.Name, ref))
		r, err := c.toRelease(ctx, ss, rel, false)
		if err != nil {
			failed = err
			break
		}
		out.Copied = append(out.Copied, apitypes.CopiedService{Service: name, FromRelease: from.Number, Release: r})
	}
	c.audit(ctx, a, "release.deploy", &dst.project, &dst.env, dst.String(), copySummary(out))
	return out, prev, failed
}

func (c *Core) copiedImage(from store.Release, sameServer bool) (ref, id string, ok bool) {
	switch {
	case from.ImageDigest != "" && c.reg != nil:
		return c.images.RegistryRef(from.ImageRef, from.ImageDigest), "", true
	case sameServer:
		return from.ImageRef, from.ImageID, true
	case !c.images.DockNamed(from.ImageRef):
		return from.ImageRef, "", true
	}
	return "", "", false
}

func copySummary(r apitypes.CopyResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "images of %s:", r.From)
	if len(r.Copied) == 0 {
		b.WriteString(" nothing")
	}
	for i, p := range r.Copied {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, " %s (release %d as %d)", p.Service, p.FromRelease, p.Release.Number)
	}
	for _, s := range r.Skipped {
		fmt.Fprintf(&b, "; skipped %s (%s)", s.Service, s.Reason)
	}
	return b.String()
}
