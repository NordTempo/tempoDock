package scans

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Base image hints (ADR 0074, phase 3). A Dockerfile build reports the
// image its final stage was built on and the digest that resolved to
// (node.Built); the release keeps both and its image's scan takes them.
// Once a day the scanner asks each live base image's registry what its
// tag points at now, one manifest request per base image whatever the
// number of images built on it. When the tag moved, a rebuild picks up
// the newer base image, which is what the image's page says next to the
// system packages' fixes.
//
// An image deployed by tag (postgres:17-alpine@sha256:..., as the
// database templates are) is its own base: the same check follows its
// tag, and when it moved the service offers to update to the newer
// image, deployed by digest, or updates on its own (Host.AutoUpdate).
//
// The check is a scan step of its own (amendment 2026-11-26), due a day
// after the last one finished, its automatic updates started
// (platform_settings.tags_checked_at): a build, deploy or restart that
// cuts it short leaves it due, so it runs again after the next quiet
// minute instead of a day later.

const (
	maxBaseChecks = 200
	tagCheckEvery = 24 * time.Hour
)

func (s *Service) tagCheckDue(at time.Time) bool {
	if s.d.Config.Offline {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.tagsChecked.Add(tagCheckEvery)
	if !next.After(at) {
		return true
	}
	if s.refreshAt.IsZero() || next.Before(s.refreshAt) {
		s.refreshAt = next
	}
	return false
}

// CheckTagsNow makes the daily tag check due and kicks the scanner, as
// the hourly pass would a day after the last check.
func (s *Service) CheckTagsNow() {
	s.mu.Lock()
	s.tagsChecked = time.Time{}
	s.refreshAt = now().Add(-time.Minute)
	s.mu.Unlock()
	s.KickIfDue()
}

// TagsChecked is when the last daily tag check finished, zero for none
// since CheckTagsNow.
func (s *Service) TagsChecked() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tagsChecked
}

func (s *Service) checkTags(ctx context.Context, srv store.Server) {
	if rt := s.d.Host.Runtime(srv.ID); rt != nil {
		s.checkBaseImages(ctx, srv, rt)
	}
	if s.preempted(ctx) || s.d.Ctx.Err() != nil {
		return
	}
	s.d.Host.AutoUpdate(s.d.Ctx)
	if s.d.Ctx.Err() != nil {
		return
	}
	at := now()
	if err := s.d.Store.SetTagsChecked(s.d.Ctx, store.SetTagsCheckedParams{TagsCheckedAt: at.Unix(), UpdatedAt: at}); err != nil {
		s.d.Log.Error("record the tag check", "err", err)
	}
	s.mu.Lock()
	s.tagsChecked = at
	s.mu.Unlock()
}

func (s *Service) checkBaseImages(ctx context.Context, srv store.Server, rt node.Runtime) {
	bases, err := s.d.Store.ListLiveBaseImages(ctx, maxBaseChecks)
	if err != nil {
		if ctx.Err() == nil {
			s.d.Log.Warn("list base images", "err", err)
		}
		return
	}
	for _, b := range bases {
		if ctx.Err() != nil {
			return
		}
		if _, err := s.CheckTag(ctx, srv, rt, b.OrgID, b.BaseImage); err != nil && ctx.Err() == nil {
			s.d.Log.Info("check a base image", "image", b.BaseImage, "err", err)
		}
	}
}

// CheckTag asks tag's registry, from srv, what the tag points at now,
// records it on the scans of images built on it or deployed by it, and
// returns those scans.
func (s *Service) CheckTag(ctx context.Context, srv store.Server, rt node.Runtime, orgID int64, tag string) ([]store.ImageScan, error) {
	opts, err := s.d.Host.PullOptions(ctx, orgID, tag, srv)
	if err != nil {
		return nil, err
	}
	digest, err := rt.RemoteDigest(ctx, tag, opts)
	if err != nil {
		return nil, err
	}
	rows, err := s.d.Store.SetBaseImageDigest(context.WithoutCancel(ctx), store.SetBaseImageDigestParams{
		Digest: digest, CheckedAt: new(now().Unix()), BaseImage: tag,
	})
	if err != nil {
		return nil, fmt.Errorf("record %s's digest: %w", tag, err)
	}
	s.d.Host.PublishScans(ctx, rows)
	return rows, nil
}

// ImageTag is ref's name with its tag, without a digest; "" when ref has
// no tag.
func ImageTag(ref string) string {
	name, _, _ := strings.Cut(ref, "@")
	if strings.LastIndexByte(name, ':') <= strings.LastIndexByte(name, '/') {
		return ""
	}
	return name
}
