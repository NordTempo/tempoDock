package pitr

import (
	"context"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/walarchive"
)

// Row is the database's point-in-time restore row as the window and
// restores see it: not enabled while a turn-off finishes. A finishing
// turn-off writes the row off before it stops leaving, so leaving is read
// first.
func (s *Service) Row(ctx context.Context, serviceID int64) (store.Pitr, error) {
	leaving := s.Leaving(serviceID)
	row, err := s.d.Store.GetPITR(ctx, serviceID)
	row.Enabled = row.Enabled && !leaving
	return row, err
}

// Info is svc's point-in-time restore for its backups page; nil when it
// isn't a Postgres template database.
func (s *Service) Info(ctx context.Context, svc scope.Service, set store.BackupSetting) (*apitypes.PITR, error) {
	if t, ok := dbtemplates.Of(svc.Svc); !ok || t.Database != apitypes.DatabasePostgres {
		return nil, nil
	}
	out := &apitypes.PITR{Days: DefaultDays}
	row, err := s.Row(ctx, svc.Svc.ID)
	switch {
	case err == nil:

		out.Enabled, out.Days = row.Enabled, int(row.Days)
	case !store.IsNotFound(err):
		return nil, err
	}
	if !out.Enabled {
		out.Unavailable = unavailable(svc, set)
	}
	bases, err := s.d.Store.ListPITRBases(ctx, svc.Svc.ID)
	if err != nil {
		return nil, err
	}
	gens := Generations(bases, set.Repository)
	for _, g := range gens {
		out.BaseBackups += g.Bases
	}
	if len(gens) > 0 {
		out.From = gens[0].First.ConsistentAt
	}
	out.WALBytes = row.WalBytes
	out.UsedBy, out.Deploys = []string{}, []apitypes.PITRDeploy{}
	if out.From != nil {
		if out.UsedBy, out.Deploys, err = s.d.Host.Users(ctx, svc, *out.From); err != nil {
			return nil, err
		}
	}
	var live *walarchive.Status
	live, out.Archiver = s.archiverLive(ctx, svc, out.Enabled)
	out.Ranges = s.ranges(ctx, svc, row, gens, live)
	if n := len(out.Ranges); n > 0 {
		out.Through = &out.Ranges[n-1].Through
	}
	return out, nil
}

func (s *Service) archiverLive(ctx context.Context, svc scope.Service, enabled bool) (live *walarchive.Status, archiver *apitypes.PITRArchiver) {
	if !enabled {
		return nil, nil
	}
	st, err := s.archiverStatus(ctx, svc)
	switch {
	case err == nil:
		return &st, &apitypes.PITRArchiver{
			Healthy: st.Healthy, Problem: st.Problem, Waiting: st.Waiting, WaitingBytes: st.WaitingBytes, OldestWaiting: st.OldestWaiting,
			DiskBytes: st.DiskBytes, DiskFree: st.DiskFree, LastError: st.LastError, LastErrorAt: st.LastErrorAt,
		}
	case svc.Svc.StoppedAt != nil:
		return nil, nil
	}
	return &walarchive.Status{}, &apitypes.PITRArchiver{Problem: err.Error()}
}

func (s *Service) ranges(ctx context.Context, svc scope.Service, row store.Pitr, gens []Generation, live *walarchive.Status) []apitypes.PITRRange {
	out := []apitypes.PITRRange{}
	ended := map[string]time.Time{}
	known := s.Ended(svc.Svc.ID)
	for _, g := range gens {
		var through *time.Time
		over := g.Name != row.Generation || (!row.Enabled && row.ServerID == nil)
		switch t, ok := known[g.Name]; {
		case over && ok:
			through, ended[g.Name] = &t, t
		case over:
			if through = s.archivedThrough(ctx, svc, &g.Last); through != nil {
				ended[g.Name] = *through
			}
		case live != nil:
			through = live.Through
		default:
			through = s.archivedThrough(ctx, svc, &g.Last)
		}
		if through != nil && through.After(*g.First.ConsistentAt) {
			out = append(out, apitypes.PITRRange{From: g.First.ConsistentAt.UTC(), Through: through.UTC()})
		}
	}

	s.SetEnded(svc.Svc.ID, ended)
	return out
}

func (s *Service) archivedThrough(ctx context.Context, svc scope.Service, base *store.Backup) *time.Time {
	if base == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cfg, err := s.Config(ctx, svc.Svc.ID, base.WalGeneration)
	if err != nil {
		return nil
	}
	ix, err := walarchive.List(ctx, cfg)
	if err != nil {
		s.d.Log.Warn("list the WAL archive", "service", svc.String(), "err", err)
		return nil
	}
	cov, err := ix.Cover(base.WalStart, base.WalSegmentBytes)
	if err != nil || cov.Last == "" || !cov.Through.After(*base.ConsistentAt) {
		return nil
	}
	return &cov.Through
}

// Plan is how to restore a database to Target: from Base, replaying the WAL
// that Archive names.
type Plan struct {
	Base    store.Backup
	Archive walarchive.Config
	Target  time.Time
}

// PlanFor plans restoring svc to target, or says why it can't and what it
// can.
func (s *Service) PlanFor(ctx context.Context, svc scope.Service, target time.Time) (Plan, error) {
	if target.After(now()) {
		return Plan{}, datapanel.Errorf(apitypes.CodeValidation, "%s is in the future", target.UTC().Format(time.RFC3339))
	}
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return Plan{}, err
	}
	bases, err := s.d.Store.ListPITRBases(ctx, svc.Svc.ID)
	if err != nil {
		return Plan{}, err
	}
	var base *store.Backup
	var earliest, next *time.Time
	for i, b := range bases {
		if b.ConsistentAt == nil || b.WalStart == "" || b.Repository != set.Repository {
			continue
		}
		if earliest == nil {
			earliest = b.ConsistentAt
		}
		switch {
		case !b.ConsistentAt.After(target):
			base = &bases[i]
		case next == nil:
			next = b.ConsistentAt
		}
	}
	switch {
	case base == nil && earliest == nil:
		return Plan{}, datapanel.Errorf(apitypes.CodeValidation, "%s has no base backup to restore to a time from; point-in-time restore takes one when it is turned on (`dock backup pitr on`)", svc)
	case base == nil:
		return Plan{}, datapanel.Errorf(apitypes.CodeValidation, "the earliest time %s restores to is %s", svc, earliest.UTC().Format(time.RFC3339))
	}
	cfg, err := s.Config(ctx, svc.Svc.ID, base.WalGeneration)
	if err != nil {
		return Plan{}, err
	}
	ix, err := walarchive.List(ctx, cfg)
	if err != nil {
		return Plan{}, s.unreadable(svc, err)
	}
	if err := ix.Reaches(base.WalStart, base.WalSegmentBytes, target); err != nil {

		if cov, cerr := ix.Cover(base.WalStart, base.WalSegmentBytes); cerr == nil && cov.Last != "" && next != nil {
			return Plan{}, datapanel.Errorf(apitypes.CodeValidation, "%s can't be restored to %s: it wasn't archived from %s to %s (point-in-time restore was off or started over); %s",
				svc, target.UTC().Format(time.RFC3339), cov.Through.UTC().Format(time.RFC3339), next.UTC().Format(time.RFC3339), s.restorableText(ctx, svc, set, bases))
		}

		if cov, cerr := ix.Cover(base.WalStart, base.WalSegmentBytes); cerr == nil && cov.Last != "" {
			if row, rerr := s.Row(ctx, svc.Svc.ID); rerr == nil && row.Enabled && row.Generation != base.WalGeneration {
				return Plan{}, datapanel.Errorf(apitypes.CodeValidation, "%s can't be restored to %s: its archive started over after %s (an in-place restore, or point-in-time restore off and on) and the base backup that opens the new one hasn't succeeded yet (`dock backup list` shows it); until it has, %s",
					svc, target.UTC().Format(time.RFC3339), cov.Through.UTC().Format(time.RFC3339), s.restorableText(ctx, svc, set, bases))
			}
		}
		return Plan{}, datapanel.Errorf(apitypes.CodeValidation, "%s can't be restored to %s: %v", svc, target.UTC().Format(time.RFC3339), err)
	}
	return Plan{Base: *base, Archive: cfg, Target: target}, nil
}

func (s *Service) restorableText(ctx context.Context, svc scope.Service, set store.BackupSetting, bases []store.Backup) string {
	row, _ := s.Row(ctx, svc.Svc.ID)
	live, _ := s.archiverLive(ctx, svc, row.Enabled)
	ranges := s.ranges(ctx, svc, row, Generations(bases, set.Repository), live)
	if len(ranges) == 0 {
		return "pick a time before or after that"
	}
	parts := make([]string, len(ranges))
	for i, r := range ranges {
		parts[i] = "from " + r.From.UTC().Format(time.RFC3339) + " to " + r.Through.UTC().Format(time.RFC3339)
	}
	return "it restores " + strings.Join(parts, " and ")
}

// Latest is the newest time svc can be restored to.
func (s *Service) Latest(ctx context.Context, svc scope.Service) (time.Time, error) {
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return time.Time{}, err
	}
	bases, err := s.d.Store.ListPITRBases(ctx, svc.Svc.ID)
	if err != nil {
		return time.Time{}, err
	}
	gens := Generations(bases, set.Repository)
	if len(gens) == 0 {
		return time.Time{}, datapanel.Errorf(apitypes.CodeValidation, "%s has no base backup to restore to a time from; point-in-time restore takes one when it is turned on (`dock backup pitr on`)", svc)
	}
	base := gens[len(gens)-1].Last
	cfg, err := s.Config(ctx, svc.Svc.ID, base.WalGeneration)
	if err != nil {
		return time.Time{}, err
	}
	ix, err := walarchive.List(ctx, cfg)
	if err != nil {
		return time.Time{}, s.unreadable(svc, err)
	}
	cov, err := ix.Cover(base.WalStart, base.WalSegmentBytes)
	if err != nil {
		return time.Time{}, err
	}
	if cov.Last == "" || !cov.Through.After(*base.ConsistentAt) {
		return time.Time{}, datapanel.Errorf(apitypes.CodeValidation, "nothing of %s is archived past its newest base backup (%s) yet; try again in a minute, or restore to a time before it",
			svc, base.ConsistentAt.UTC().Format(time.RFC3339))
	}
	return cov.Through.UTC(), nil
}

func (s *Service) unreadable(svc scope.Service, err error) error {
	why := httpkit.NetErrorText(err, 0)
	if why == "" {
		s.d.Log.Error("list the WAL archive", "service", svc.String(), "err", err)
		why = "the storage's answer is in the daemon log"
	}
	return datapanel.Errorf(apitypes.CodeConflict, "%s can't be restored to a time right now: its WAL archive on the backup storage can't be read (%s); check the storage (`dock backup status`) and try again", svc, why)
}
