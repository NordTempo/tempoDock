package core

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Retention and disk pruning (ADR 0020). Both ride on the statistics tick,
// so they add no timer of their own: the tick runs a retention pass at
// most once per retentionEvery, and starts a server's prune when its
// sample shows Docker's disk past [retention] prune_disk_percent, at most
// once per pruneEvery per server.
//
// A pass trims, in batches of short transactions:
//   - release history (build log, saved container output, progress
//     events) of failed and superseded releases out of their service's
//     rollback window and older than build_log_days. Releases a rollback
//     can use keep all of it;
//   - audit events older than audit_days, or past audit_max_events;
//   - resolved alerts older than alert_days;
//   - error issues (ADR 0062): open ones without an occurrence for 7
//     days resolve by themselves, resolved ones not seen for 30 days go,
//     and hourly counts older than 7 days;
//   - deploy diagnoses older than build_log_days (ADR 0071);
//   - on every online server, log archives past [logs] limits and those
//     of services that no longer exist (pruneLogs, ADR 0046).
//
// Statistics prune themselves on the tick (stats.go), and release images
// out of the rollback window go after each deploy (images.go). What a
// server's prune removes is in prune.go.

const (
	retentionEvery = time.Hour

	pruneEvery = time.Hour

	retentionBatch   = 200
	retentionBatches = 10
)

type retention struct {
	mu      sync.Mutex
	last    time.Time
	pruned  map[int64]time.Time
	pruning map[int64]bool
	// full are the servers whose last sample showed Docker's disk past
	// [retention] prune_disk_percent: no new preview goes there (ADR 0056).
	full map[int64]bool
}

func newRetention() *retention {
	return &retention{pruned: map[int64]time.Time{}, pruning: map[int64]bool{}, full: map[int64]bool{}}
}

func (c *Core) retentionTick(ctx context.Context, now time.Time, servers []store.Server, hosts map[int64]apitypes.ServerUsage) {
	if p := c.cfg.Retention.PruneDiskPercent; p > 0 {
		for _, srv := range servers {
			u, ok := hosts[srv.ID]
			if !ok || len(u.Disks) == 0 || u.Disks[0].TotalBytes <= 0 {
				continue
			}

			full := 100*float64(u.Disks[0].UsedBytes)/float64(u.Disks[0].TotalBytes) >= float64(p)
			c.retention.mu.Lock()
			c.retention.full[srv.ID] = full
			c.retention.mu.Unlock()
			if full {
				c.maybePrune(srv, now)
			}
		}
	}
	r := c.retention
	r.mu.Lock()
	due := now.Sub(r.last) >= retentionEvery
	if due {
		r.last = now
	}
	r.mu.Unlock()
	if due {
		c.retain(ctx, now)

		remote := slices.Clone(servers)
		if i := slices.IndexFunc(servers, func(s store.Server) bool { return s.ID == c.localID }); i >= 0 {
			c.pruneLogs(ctx, servers[i:i+1])
			remote = slices.Delete(remote, i, i+1)
		}
		if len(remote) > 0 {
			c.goCounted("pruning log archives", func() { c.pruneLogs(c.ctx, remote) })
		}
	}
}

func (c *Core) diskFull(serverID int64) bool {
	c.retention.mu.Lock()
	defer c.retention.mu.Unlock()
	return c.retention.full[serverID]
}

func (c *Core) maybePrune(srv store.Server, now time.Time) {
	r := c.retention
	r.mu.Lock()
	due := !r.pruning[srv.ID] && now.Sub(r.pruned[srv.ID]) >= pruneEvery
	if due {
		r.pruning[srv.ID] = true
	}
	r.mu.Unlock()
	if !due {
		return
	}
	c.wg.Add(1)
	c.goCaught("pruning a full disk", func() {
		defer c.wg.Done()

		defer c.releasePrune(srv.ID, true)
		started := time.Now()
		res, err := c.pruneServer(c.ctx, srv, nil)
		if err != nil {
			c.log.Warn("prune a full disk", "server", srv.Name, "err", err)
		}
		c.log.Info("pruned a full disk", "server", srv.Name, "images", res.ImagesRemoved, "image_bytes", res.ImageBytes,
			"cache_bytes", res.CacheBytes, "freed", freedBytes(res), "took", time.Since(started).Round(time.Millisecond))
	})
}

func (c *Core) buildCacheKeep() int64 { return int64(c.cfg.Retention.BuildCacheKeepMB) << 20 }

type retained struct {
	releases, audit int
	alerts          int64
	requests        int64

	quietErrors, errors int64
	diagnoses           int64
	scans               int
	emails              int64
}

func (c *Core) retain(ctx context.Context, now time.Time) retained {
	started := time.Now()
	var out retained
	var err error
	if out.releases, err = c.trimReleaseHistory(ctx, now); err != nil {
		c.log.Warn("retention: release history", "err", err)
	}
	if out.audit, err = c.trimAudit(ctx, now); err != nil {
		c.log.Warn("retention: audit log", "err", err)
	}
	if err := c.expireRequests(ctx, now); err != nil {
		c.log.Warn("retention: access requests", "err", err)
	}
	c.expireOperatorMembers(ctx)
	if out.requests, err = c.store.PruneAccessRequests(ctx, now.Add(-days(c.cfg.Retention.AuditDays)).UTC()); err != nil {
		c.log.Warn("retention: access requests", "err", err)
	}
	if out.alerts, err = c.store.PruneResolvedAlerts(ctx, new(now.Add(-days(c.cfg.Retention.AlertDays)).UTC())); err != nil {
		c.log.Warn("retention: alerts", "err", err)
	}
	if out.quietErrors, out.errors, err = c.errorIssues.Retain(ctx, now); err != nil {
		c.log.Warn("retention: error issues", "err", err)
	}
	if out.diagnoses, err = c.pruneDiagnoses(ctx, now); err != nil {
		c.log.Warn("retention: diagnoses", "err", err)
	}
	if out.scans, err = c.scans.Trim(ctx, retentionBatch); err != nil {
		c.log.Warn("retention: image scans", "err", err)
	}
	if out.emails, err = c.email.Prune(ctx, now); err != nil {
		c.log.Warn("retention: email", "err", err)
	}
	if _, err = c.prunePasswordResets(ctx, now); err != nil {
		c.log.Warn("retention: password reset links", "err", err)
	}
	c.scans.KickIfDue()
	took := time.Since(started).Round(time.Microsecond)
	if out != (retained{}) {
		c.log.Info("retention", "release_histories", out.releases, "audit_events", out.audit, "alerts", out.alerts, "access_requests", out.requests,
			"errors_resolved", out.quietErrors, "errors_deleted", out.errors, "diagnoses", out.diagnoses, "image_scans", out.scans, "emails", out.emails, "took", took)
	} else {
		c.log.Debug("retention: nothing to trim", "took", took)
	}
	return out
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

func (c *Core) trimReleaseHistory(ctx context.Context, now time.Time) (int, error) {
	cutoff := now.Add(-days(c.cfg.Retention.BuildLogDays)).UTC()
	keep := int64(c.keepReleases())
	n := 0
	for range retentionBatches {
		ids, err := c.store.ListExpiredReleaseHistory(ctx, store.ListExpiredReleaseHistoryParams{Cutoff: cutoff, Keep: keep, MaxRows: retentionBatch})
		if err != nil || len(ids) == 0 {
			return n, err
		}
		for _, id := range ids {
			for _, path := range []string{c.buildLogPath(id), c.containerLogPath(id)} {
				if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return n, err
				}
			}
		}
		err = c.store.Tx(ctx, func(q *store.Queries) error {
			for _, id := range ids {
				if err := q.DeleteReleaseEvents(ctx, id); err != nil {
					return err
				}
				if err := q.MarkReleaseHistoryTrimmed(ctx, id); err != nil {
					return err
				}
				// Its image's scan goes once no other release keeps it
				// (scans.Service.Trim, ADR 0074).
				if err := q.ClearTrimmedReleaseScan(ctx, id); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return n, err
		}
		n += len(ids)
		if len(ids) < retentionBatch {
			return n, nil
		}
	}
	return n, nil
}

func (c *Core) trimAudit(ctx context.Context, now time.Time) (int, error) {
	cfg := c.cfg.Retention
	cutoff := now.Add(-days(cfg.AuditDays))
	var capID int64
	if cfg.AuditMaxEvents > 0 {
		maxID, err := c.store.MaxAuditEventID(ctx)
		if err != nil {
			return 0, err
		}
		capID = maxID - int64(cfg.AuditMaxEvents)
	}
	expired := func(r store.ListOldestAuditEventsRow) bool { return r.CreatedAt.Before(cutoff) || r.ID <= capID }
	if first, err := c.store.ListOldestAuditEvents(ctx, 1); err != nil || len(first) == 0 || !expired(first[0]) {
		return 0, err
	}
	n := 0
	for range retentionBatches {
		rows, err := c.store.ListOldestAuditEvents(ctx, retentionBatch)
		if err != nil {
			return n, err
		}
		var through, details int64
		count := 0
		for _, r := range rows {
			if !expired(r) {
				break
			}
			through, count = r.ID, count+1
			if r.DetailID != nil {
				details = max(details, *r.DetailID)
			}
		}
		if count == 0 {
			return n, nil
		}
		err = c.store.Tx(ctx, func(q *store.Queries) error {
			if err := q.DeleteAuditEventsThrough(ctx, through); err != nil {
				return err
			}
			if details > 0 {
				return q.DeleteAuditDetailsThrough(ctx, details)
			}
			return nil
		})
		if err != nil {
			return n, err
		}
		n += count
		if count < len(rows) || len(rows) < retentionBatch {
			return n, nil
		}
	}
	return n, nil
}
