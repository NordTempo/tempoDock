package docker

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

// Which images a prune removes (ADR 0035 amendment 2). DiskUsage and
// PruneImages share imageRules, so what the console says a prune frees
// is what it removes.

type imageRules struct {
	keep, unneeded, rollbacks map[string]bool
	// pulled are the images a pull handed out within the grace period.
	pulled map[string]bool
	repos  []string

	pinned map[string][]string

	protect map[string]bool
	only    bool

	before int64
}

func (r *Runtime) imageRules(req node.PruneImagesRequest) imageRules {
	set := func(ids []string) map[string]bool {
		m := make(map[string]bool, len(ids))
		for _, id := range ids {
			m[id] = true
		}
		return m
	}
	ru := imageRules{
		keep: set(req.Keep), unneeded: set(req.Unneeded), rollbacks: set(req.Rollbacks),
		repos: req.Repos, pinned: map[string][]string{}, protect: map[string]bool{}, only: req.OnlyRollbacks,
		before: time.Now().Add(-r.pruneGrace()).Unix(),
	}
	ru.pulled = r.pulledLately()
	for _, ref := range req.Protect {
		if key, ok := canonicalRef(ref); ok {
			ru.protect[key] = true
		}
	}
	for _, ref := range req.Pinned {
		named, err := reference.ParseNormalizedNamed(ref)
		if err != nil {
			continue
		}

		if d, ok := named.(reference.Digested); ok {
			name := reference.FamiliarName(named)
			ru.pinned[name] = append(ru.pinned[name], d.Digest().String())
		}
	}
	return ru
}

func (ru imageRules) removable(img image.Summary) bool {
	pinned, current := ru.pinnedVersion(img)
	if ru.keep[img.ID] || ru.pulled[img.ID] || img.Created > ru.before || current || ru.protected(img) {
		return false
	}
	return pinned || ru.unneeded[img.ID] || ownedImage(img.Labels, img.RepoDigests, ru.repos)
}

func (ru imageRules) prunes(img image.Summary) bool {
	if !ru.only {
		return ru.removable(img)
	}
	_, current := ru.pinnedVersion(img)
	return ru.rollbacks[img.ID] && !current && !ru.protected(img)
}

func (ru imageRules) pinnedVersion(img image.Summary) (pinned, current bool) {
	if len(ru.pinned) == 0 {
		return false, false
	}
	for _, name := range imageNames(img) {
		named, err := reference.ParseNormalizedNamed(name)
		if err != nil {
			continue
		}
		digests, ok := ru.pinned[reference.FamiliarName(named)]
		if !ok {
			continue
		}
		pinned = true
		if d, ok := named.(reference.Digested); ok && slices.Contains(digests, d.Digest().String()) {
			return true, true
		}
	}
	return pinned, false
}

func (ru imageRules) protected(img image.Summary) bool {
	if len(ru.protect) == 0 {
		return false
	}
	for _, name := range imageNames(img) {
		if key, ok := canonicalRef(name); ok && ru.protect[key] {
			return true
		}
	}
	return false
}

func canonicalRef(ref string) (string, bool) {
	named, err := reference.ParseDockerRef(ref)
	if err != nil {
		return "", false
	}
	return named.String(), true
}

func imageNames(img image.Summary) []string {
	var names []string
	for _, n := range slices.Concat(img.RepoTags, img.RepoDigests) {
		if !strings.HasPrefix(n, "<none>") {
			names = append(names, n)
		}
	}
	return names
}

func ownedImage(labels map[string]string, repoDigests, repos []string) bool {
	if labels[node.LabelImage] == "true" {
		return true
	}
	for _, d := range repoDigests {
		repo, _, ok := strings.Cut(d, "@")
		if ok && slices.ContainsFunc(repos, func(p string) bool { return p != "" && strings.HasPrefix(repo, p) }) {
			return true
		}
	}
	return false
}

// PruneImages implements node.Containers. Docker's own `image prune`
// can't be told what to keep or whose images are whose, so this lists
// the images and removes those imageRules picks (removeImage).
func (r *Runtime) PruneImages(ctx context.Context, req node.PruneImagesRequest) (node.PruneResult, error) {
	ru := r.imageRules(req)
	res, err := r.cli.ImageList(ctx, client.ImageListOptions{SharedSize: true})
	if err != nil {
		return node.PruneResult{}, fmt.Errorf("list images: %w", err)
	}
	used, err := r.usedImages(ctx)
	if err != nil {
		return node.PruneResult{}, err
	}
	var out node.PruneResult
	for _, img := range res.Items {
		if used[img.ID] || !ru.prunes(img) {
			continue
		}
		gone, err := r.removeUnlessPulled(ctx, img, ownedImage(img.Labels, img.RepoDigests, ru.repos), ru.repos)
		switch {
		case gone:
			out.Removed++
			out.ReclaimedBytes += max(img.Size-max(img.SharedSize, 0), 0)
		case ctx.Err() != nil:
			return out, ctx.Err()
		case err != nil:
			return out, err
		}
	}
	return out, nil
}

func (r *Runtime) usedImages(ctx context.Context) (map[string]bool, error) {
	res, err := r.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	used := make(map[string]bool, len(res.Items))
	for _, c := range res.Items {
		used[c.ImageID] = true
	}
	return used, nil
}

// removeUnlessPulled removes img (removeImage) unless a pull handed it out
// within the grace period (handOut).
func (r *Runtime) removeUnlessPulled(ctx context.Context, img image.Summary, owned bool, repos []string) (bool, error) {
	r.pulledMu.Lock()
	defer r.pulledMu.Unlock()
	if at, ok := r.pulled[img.ID]; ok && time.Since(at) <= r.pruneGrace() {
		return false, nil
	}
	return r.removeImage(ctx, img, owned, repos)
}

// pulledLately returns the images a pull handed out within the grace
// period, by ID.
func (r *Runtime) pulledLately() map[string]bool {
	r.pulledMu.Lock()
	defer r.pulledMu.Unlock()
	ids := map[string]bool{}
	for id, at := range r.pulled {
		if time.Since(at) <= r.pruneGrace() {
			ids[id] = true
		}
	}
	return ids
}

func (r *Runtime) removeImage(ctx context.Context, img image.Summary, owned bool, repos []string) (bool, error) {
	names := []string{img.ID}
	if owned {
		names = slices.DeleteFunc(imageNames(img), func(n string) bool { return !platformName(n, repos) })
		if len(names) == 0 && len(imageNames(img)) == 0 {
			names = []string{img.ID}
		}
	}
	for _, name := range names {
		if name != img.ID {
			cur, err := r.cli.ImageInspect(ctx, name)
			if cerrdefs.IsNotFound(err) || (err == nil && cur.ID != img.ID) {
				continue
			}
			if err != nil {
				return false, fmt.Errorf("inspect image %s: %w", name, err)
			}
		}
		_, err := r.cli.ImageRemove(ctx, name, client.ImageRemoveOptions{PruneChildren: true})
		switch {
		case err == nil, cerrdefs.IsNotFound(err):
		case cerrdefs.IsConflict(err):
			return false, nil
		default:
			return false, fmt.Errorf("remove image %s: %w", name, err)
		}
	}
	switch _, err := r.cli.ImageInspect(ctx, img.ID); {
	case cerrdefs.IsNotFound(err):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("inspect image %s: %w", img.ID, err)
	default:
		return false, nil
	}
}

func platformName(name string, repos []string) bool {
	if platformRepo.MatchString(name) {
		return true
	}
	return slices.ContainsFunc(repos, func(p string) bool {
		host, ok := strings.CutSuffix(p, node.BuildTagPrefix)
		return ok && host != "" && strings.HasPrefix(name, host) && platformRepo.MatchString(name[len(host):])
	})
}

var platformRepo = regexp.MustCompile(`^` + regexp.QuoteMeta(node.BuildTagPrefix) + `\d+_e\d+_s\d+[:@]`)
