// Package backupmove moves the backups to another storage connection
// (ADR 0039). A move copies every source repository into the target with
// restic, checks the copy, points each backup at its copied snapshot
// (new IDs; restic records the original), switches the setting and
// empties the sources. No backup or restore starts while it runs.
//
// Core authorizes, resolves storage connections and audits what people
// ask for; a Service never sees an Actor.
package backupmove

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/backup"
	"github.com/NordTempo/tempoDock/internal/core/claims"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/s3"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Runtime is a connected server's runtime, or nil when it is offline.
	Runtime(serverID int64) node.Runtime
	// Audit records a system event about the backups.
	Audit(ctx context.Context, action, summary string)
	// Switch points the backup settings at path in storage connection
	// connID, inside the transaction that repoints the backups.
	Switch(ctx context.Context, q *store.Queries, connID int64, path string) error
}

// Deps is what New needs.
type Deps struct {
	Store       *store.Store
	Log         *slog.Logger
	Host        Host
	Claims      *claims.Set
	Jobs        *jobrun.Runner
	LocalID     int64
	Install     string
	ResticImage string
}

// Source is one repository a move copies from.
type Source struct {
	// Label is the repository's URL as the backups record it, "" for a
	// server's local repository.
	Label    string
	ServerID int64
	Server   string
	From     backup.Repo
	// Bucket is set when the source is a bucket folder, Prefix, that
	// Dock empties with S3 calls rather than restic.
	Bucket *s3.Bucket
	Prefix string
}

// Target is where a move copies to: Path in storage connection ConnID,
// named Name.
type Target struct {
	Repo   backup.Repo
	ConnID int64
	Name   string
	Path   string
}

// Service runs one move at a time and reports it. Build it with New.
type Service struct {
	d Deps

	mu      sync.Mutex
	move    *apitypes.BackupMove
	target  Target
	sources []Source
}

// New returns a Service with no move.
func New(d Deps) *Service { return &Service{d: d} }

// Start claims the backups for a move of sources to t, refused while a
// move, backup or restore runs, and publishes the move as waiting. Run
// runs it.
func (s *Service) Start(t Target, sources []Source) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.d.Claims.StartMove() {
		if s.d.Claims.Moving() {
			return datapanel.Errorf(apitypes.CodeConflict, "backups are moving already; wait for that to finish")
		}
		return datapanel.Errorf(apitypes.CodeConflict, "backups or restores are running; move once they finish")
	}
	m := &apitypes.BackupMove{To: t.Name, Path: t.Path, Running: true, StartedAt: now().Truncate(time.Second), Sources: []apitypes.BackupMoveSource{}}
	for _, src := range sources {
		server := src.Server
		if src.Label != "" {
			server = ""
		}
		m.Sources = append(m.Sources, apitypes.BackupMoveSource{Repository: backup.Label(src.Label), Server: server, Status: "waiting"})
	}
	s.move, s.target, s.sources = m, t, sources
	return nil
}

// Run moves the backups Start claimed, releases the claim, and audits
// backup.moved or backup.move_failed. A failure before the switch
// changes nothing but a partial copy in the target, which a new move
// continues; the error says what failed.
func (s *Service) Run(ctx context.Context) error {
	s.mu.Lock()
	t, sources := s.target, s.sources
	s.mu.Unlock()
	moved, gone, cleanup, err := s.run(ctx, t, sources)
	s.mu.Lock()
	m := s.move
	m.Running, m.Moved, m.Gone = false, moved, gone
	finished := now().Truncate(time.Second)
	m.FinishedAt = &finished
	if err != nil {
		m.Error = err.Error()
	}
	s.d.Claims.EndMove()
	s.mu.Unlock()
	if err != nil {
		s.d.Log.Warn("backups: move failed", "to", t.Repo.URL, "err", err)
		s.d.Host.Audit(ctx, "backup.move_failed", fmt.Sprintf("moving the backups to %s failed, they stay where they were: %v", t.Repo.URL, err))
		return err
	}
	summary := fmt.Sprintf("moved %d backups to %s", moved, t.Repo.URL)
	if gone > 0 {
		summary += fmt.Sprintf("; %d were gone from their repository already and are marked pruned", gone)
	}
	if cleanup != nil {
		summary += fmt.Sprintf("; %v", cleanup)
	}
	s.d.Log.Info("backups: moved", "to", t.Repo.URL, "backups", moved)
	s.d.Host.Audit(ctx, "backup.moved", summary)
	return nil
}

// Status is a copy of the latest move since the daemon started, or nil.
func (s *Service) Status() *apitypes.BackupMove {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.move == nil {
		return nil
	}
	cp := *s.move
	cp.Sources = slices.Clone(s.move.Sources)
	return &cp
}

// MovingTo reports whether a running move copies to or from storage
// connection connID.
func (s *Service) MovingTo(ctx context.Context, connID int64) bool {
	s.mu.Lock()
	moving, to := s.d.Claims.Moving(), s.target.ConnID
	s.mu.Unlock()
	if !moving {
		return false
	}
	if to == connID {
		return true
	}
	set, err := s.d.Store.GetBackupSettings(ctx)
	return err == nil && set.StorageID != nil && *set.StorageID == connID
}

func (s *Service) run(ctx context.Context, t Target, sources []Source) (moved, gone int, cleanup, err error) {
	origins := map[string]map[string]string{}
	for i, src := range sources {
		s.status(i, "copying", "")
		rt := s.d.Host.Runtime(src.ServerID)
		if rt == nil {
			err := fmt.Errorf("server %s went offline", src.Server)
			s.status(i, "failed", err.Error())
			return 0, 0, nil, err
		}
		out, err := s.d.Jobs.Restic(ctx, src.ServerID, rt, src.From, s.job("dock_backup_move", backup.CopyScript, backup.CopyEnv(src.From, t.Repo)))
		var listed map[string]string
		if err == nil {
			listed, err = backup.ParseMoved(out)
		}
		if err != nil {
			err = fmt.Errorf("copy from %s on %s: %w", backup.Label(src.Label), src.Server, err)
			s.status(i, "failed", err.Error())
			return 0, 0, nil, err
		}
		if origins[src.Label] == nil {
			origins[src.Label] = map[string]string{}
		}
		maps.Copy(origins[src.Label], listed)
		s.status(i, "copied", "")
		s.d.Host.Audit(ctx, "backup.move_copied", fmt.Sprintf("copied %s on %s to %s", backup.Label(src.Label), src.Server, t.Repo.URL))
	}

	copies := map[string]string{}
	if len(sources) > 0 {
		out, err := s.d.Jobs.Restic(ctx, s.d.LocalID, s.d.Host.Runtime(s.d.LocalID), t.Repo, s.job("dock_backup_move_check", backup.CheckScript, t.Repo.Env()))
		var listed map[string]string
		if err == nil {
			listed, err = backup.ParseMoved(out)
		}
		if err != nil {
			return 0, 0, nil, fmt.Errorf("check %s: %w", t.Repo.URL, err)
		}
		for id, orig := range listed {
			copies[orig] = id
		}
	}

	type repoint struct{ from, oldID, newID string }
	var points, lost []repoint
	var missing []string
	find := func(label, id string) (newID string, held, ok bool) {
		orig, held := origins[label][id]
		if !held {
			return "", false, false
		}
		newID, ok = copies[orig]
		return newID, true, ok
	}
	for label := range origins {
		ids, err := s.d.Store.ListRepositorySnapshots(ctx, label)
		if err != nil {
			return 0, 0, nil, err
		}
		for _, id := range ids {
			switch n, held, ok := find(label, id); {
			case ok:
				points = append(points, repoint{label, id, n})
			case held:
				missing = append(missing, id[:min(8, len(id))])
			default:
				lost = append(lost, repoint{from: label, oldID: id})
			}
		}
	}
	cp, err := s.d.Store.GetControlPlaneBackup(ctx)
	if err != nil && !store.IsNotFound(err) {
		return 0, 0, nil, err
	}
	cpCopy, cpMoves := "", false
	if err == nil && origins[cp.Repository] != nil && cp.SnapshotID != "" {
		var held bool
		cpCopy, held, cpMoves = find(cp.Repository, cp.SnapshotID)
		if held && !cpMoves {
			missing = append(missing, cp.SnapshotID[:min(8, len(cp.SnapshotID))]+" (control plane)")
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return 0, 0, nil, fmt.Errorf("%d backups have no copy in %s (%s); nothing was switched", len(missing), t.Repo.URL, strings.Join(missing[:min(5, len(missing))], ", "))
	}

	err = s.d.Store.Tx(ctx, func(q *store.Queries) error {
		for _, p := range points {
			if err := q.MoveBackupSnapshot(ctx, store.MoveBackupSnapshotParams{Repository: t.Repo.URL, SnapshotID: p.newID, Repository_2: p.from, SnapshotID_2: p.oldID}); err != nil {
				return err
			}
		}
		for _, p := range lost {
			if err := q.PruneBackupSnapshot(ctx, store.PruneBackupSnapshotParams{Repository: p.from, SnapshotID: p.oldID}); err != nil {
				return err
			}
		}
		if cpMoves {
			if err := q.MoveControlPlaneSnapshot(ctx, store.MoveControlPlaneSnapshotParams{Repository: t.Repo.URL, SnapshotID: cpCopy, Repository_2: cp.Repository, SnapshotID_2: cp.SnapshotID}); err != nil {
				return err
			}
		}
		return s.d.Host.Switch(ctx, q, t.ConnID, t.Path)
	})
	if err != nil {
		return 0, 0, nil, fmt.Errorf("point the backups at their copies: %w", err)
	}
	moved, gone = len(points), len(lost)
	if cpMoves {
		moved++
	}

	var failed []error
	for i, src := range sources {
		if err := s.empty(ctx, src); err != nil {
			s.status(i, "copied", "not emptied: "+err.Error())
			failed = append(failed, fmt.Errorf("%s on %s wasn't emptied (%w); delete it by hand", backup.Label(src.Label), src.Server, err))
			continue
		}
		s.status(i, "emptied", "")
	}
	return moved, gone, errors.Join(failed...), nil
}

func (s *Service) empty(ctx context.Context, src Source) error {
	if src.From.Remote != nil {
		_, err := s.d.Jobs.Restic(ctx, s.d.LocalID, s.d.Host.Runtime(s.d.LocalID), src.From, s.job("dock_backup_move_empty", backup.PurgeScript, src.From.Env()))
		return err
	}
	if src.Bucket != nil {
		if src.Prefix == "" {
			return errors.New("it is the bucket's root; Dock only deletes a folder")
		}
		cl := &s3.Client{Bucket: *src.Bucket}
		return cl.List(ctx, src.Prefix+"/", func(page []s3.Object) error {
			keys := make([]string, len(page))
			for i, o := range page {
				keys[i] = o.Key
			}
			return cl.Delete(ctx, keys)
		})
	}
	rt := s.d.Host.Runtime(src.ServerID)
	if rt == nil {
		return fmt.Errorf("server %s went offline", src.Server)
	}
	_, err := s.d.Jobs.Restic(ctx, src.ServerID, rt, src.From, s.job("dock_backup_move_empty", backup.ClearLocalScript, nil))
	return err
}

func (s *Service) job(name, script string, env map[string]string) node.JobSpec {
	return node.JobSpec{
		Name: fmt.Sprintf("%s_%d", name, now().UnixNano()), Image: s.d.ResticImage,
		Labels: node.Labels{ControlPlane: s.d.Install}, Script: script, Env: env,
	}
}

func (s *Service) status(i int, status, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.move != nil && i < len(s.move.Sources) {
		s.move.Sources[i].Status, s.move.Sources[i].Error = status, msg
	}
}

func now() time.Time { return time.Now().UTC() }
