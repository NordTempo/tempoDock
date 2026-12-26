package images

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// TagPrefix starts the name of every image Dock builds.
const TagPrefix = node.BuildTagPrefix

// RepoOf is the repository in ref on the registry host, without its tag or
// digest.
func RepoOf(ref, host string) string {
	ref = strings.TrimPrefix(ref, host+"/")
	if i := strings.IndexByte(ref, '@'); i >= 0 {
		return ref[:i]
	}
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		return ref[:i]
	}
	return ref
}

// PullAllowed reports whether a project may pull repo from the platform
// registry: only the images built for it, or for a service that moved to it.
func (s *Service) PullAllowed(ctx context.Context, projectID int64, repo string) bool {
	project, ok := TagProject(repo)
	if !ok || project == projectID {
		return ok
	}
	id, err := strconv.ParseInt(tagRef.FindStringSubmatch(repo)[2], 10, 64)
	if err != nil {
		return false
	}
	svc, err := s.d.Store.GetService(ctx, id)
	if err != nil {
		return false
	}
	env, err := s.d.Store.GetEnvironment(ctx, svc.EnvironmentID)
	return err == nil && env.ProjectID == projectID
}

// Registry is the platform registry's host, or "" without one.
func (s *Service) Registry() string { return s.d.Registry }

// RegistryRef is the build ref with digest as the platform registry has it.
func (s *Service) RegistryRef(ref, digest string) string {
	return s.d.Registry + "/" + RepoOf(ref, s.d.Registry) + "@" + digest
}

// InRegistry is the repository of an image in the platform registry; ok is
// false for an image anywhere else.
func (s *Service) InRegistry(ref string) (repo string, ok bool) {
	if s.d.Registry == "" || !strings.HasPrefix(ref, s.d.Registry+"/") {
		return "", false
	}
	return RepoOf(ref, s.d.Registry), true
}

var tagRef = regexp.MustCompile(`^(?i:(?:(?:index\.|registry-1\.)?docker\.io/)?)dock/p([0-9]+)_e[0-9]+_s([0-9]+)(?:[:@].*)?$`)

// TagProject is the project whose build ref names; ok is false for an image
// Dock did not build.
func TagProject(ref string) (project int64, ok bool) {
	m := tagRef.FindStringSubmatch(ref)
	if m == nil {
		return 0, false
	}
	project, err := strconv.ParseInt(m[1], 10, 64)
	return project, err == nil
}

// DockNamed reports whether ref is a name Dock gives images: a build tag, or
// anything in the platform registry.
func (s *Service) DockNamed(ref string) bool {
	_, inReg := s.InRegistry(ref)
	_, tag := TagProject(ref)
	return inReg || tag
}

// Own reports whether ref is an image Dock built for the project or for a
// service that moved to it, so a name written into another project's release
// doesn't count.
func (s *Service) Own(ctx context.Context, projectID int64, ref string) bool {
	if repo, ok := s.InRegistry(ref); ok {
		ref = repo
	}
	return s.PullAllowed(ctx, projectID, ref)
}

func (s *Service) names(r store.Release) []string {
	names := []string{r.ImageRef}
	if r.ImageDigest != "" && s.d.Registry != "" {
		if rr := s.RegistryRef(r.ImageRef, r.ImageDigest); rr != r.ImageRef {
			names = append(names, rr)
		}
	}
	return names
}
