// Package pitr is point-in-time restore for Postgres template databases
// (ADR 0093): which databases archive and the locks that keep turning it
// on and off in order (State), the Postgres settings a database archives
// with, and which base backups and WAL files a window keeps. A Service runs
// the archivers, the base backups and the job that restores to a time; core
// authorizes and restarts the databases.
package pitr

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/walarchive"
)

// DefaultDays and MaxDays bound a database's restore window, in days.
const (
	DefaultDays = 7
	MaxDays     = 35
)

const archiveTimeout = 60

// State is the daemon's view of point-in-time restore, per database. The
// zero value is ready to use.
type State struct {
	mu      sync.Mutex
	on      map[int64]bool
	first   map[int64]bool
	leaving map[int64]bool
	// unrecorded: leaving, with nothing archiving any more, but the row
	// couldn't be written off.
	unrecorded map[int64]bool
	// arriving: on, with no container that archives live since the
	// turn-on.
	arriving map[int64]bool
	ended    map[int64]map[string]time.Time

	archivers map[int64]*sync.Mutex
	turns     map[int64]*sync.Mutex
}

// HoldArchiver serializes starting and removing a database's archiver.
// Call the returned func to release it.
func (s *State) HoldArchiver(serviceID int64) (release func()) {
	return s.hold(&s.archivers, serviceID)
}

// HoldTurn serializes what turns a database's point-in-time restore on or
// off: its row's enabled and the on and leaving marks change together, so
// a turn-off that finishes never undoes a turn-on that came meanwhile.
// Call the returned func to release it.
func (s *State) HoldTurn(serviceID int64) (release func()) {
	return s.hold(&s.turns, serviceID)
}

func (s *State) hold(locks *map[int64]*sync.Mutex, serviceID int64) func() {
	s.mu.Lock()
	if *locks == nil {
		*locks = map[int64]*sync.Mutex{}
	}
	mu := (*locks)[serviceID]
	if mu == nil {
		mu = &sync.Mutex{}
		(*locks)[serviceID] = mu
	}
	s.mu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// HoldFirstBase claims taking a database's first base backups. When
// another caller holds it, it asks that one to look again once it is
// done (ReleaseFirstBase) and returns false.
func (s *State) HoldFirstBase(serviceID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, held := s.first[serviceID]; held {
		s.first[serviceID] = true
		return false
	}
	if s.first == nil {
		s.first = map[int64]bool{}
	}
	s.first[serviceID] = false
	return true
}

// ReleaseFirstBase gives up HoldFirstBase's claim, unless another caller
// asked to look again meanwhile: then the caller keeps it, and again is
// true.
func (s *State) ReleaseFirstBase(serviceID int64) (again bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.first[serviceID] {
		s.first[serviceID] = false
		return true
	}
	delete(s.first, serviceID)
	return false
}

// On reports whether a database archives: its containers start with
// ArchiveFlags.
func (s *State) On(serviceID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.on[serviceID]
}

// SetOn marks whether a database archives. Off, it is no longer
// arriving.
func (s *State) SetOn(serviceID int64, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	setMark(&s.on, serviceID, on)
	if !on {
		delete(s.arriving, serviceID)
	}
}

// SetArriving marks that a database's live container still runs
// without archiving while it is on: call it before SetOn when a turn-on
// restarts the database.
func (s *State) SetArriving(serviceID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	setMark(&s.arriving, serviceID, true)
}

// Arrived ends a database's arriving once a container that archives is
// live, reporting whether it was arriving.
func (s *State) Arrived(serviceID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.arriving[serviceID]
	delete(s.arriving, serviceID)
	return was
}

// LiveArchives reports whether a database's live container archives:
// it is on, and not still arriving.
func (s *State) LiveArchives(serviceID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.on[serviceID] && !s.arriving[serviceID]
}

// Leaving reports whether a database's turn-off waits for its restart
// without archiving.
func (s *State) Leaving(serviceID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leaving[serviceID]
}

// SetLeaving marks whether a database's turn-off waits for its restart.
// Either way it is no longer Unrecorded.
func (s *State) SetLeaving(serviceID int64, leaving bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	setMark(&s.leaving, serviceID, leaving)
	delete(s.unrecorded, serviceID)
}

// TakeLeaving clears the leaving mark and reports whether it was set.
func (s *State) TakeLeaving(serviceID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	leaving := s.leaving[serviceID]
	delete(s.leaving, serviceID)
	delete(s.unrecorded, serviceID)
	return leaving
}

// SetUnrecorded marks a leaving database whose restart settled, so
// nothing archives any more, but whose row couldn't be written off yet.
func (s *State) SetUnrecorded(serviceID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	setMark(&s.unrecorded, serviceID, s.leaving[serviceID])
}

// Unrecorded reports whether SetUnrecorded marked a database: turning it
// off again only has to write its row off.
func (s *State) Unrecorded(serviceID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unrecorded[serviceID]
}

// Ended is what a database's finished WAL generations were last found
// archived through, by generation name, or nil.
func (s *State) Ended(serviceID int64) map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended[serviceID]
}

// SetEnded keeps what a database's finished generations are archived
// through; an empty map forgets them.
func (s *State) SetEnded(serviceID int64, ended map[string]time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(ended) == 0 {
		delete(s.ended, serviceID)
		return
	}
	if s.ended == nil {
		s.ended = map[int64]map[string]time.Time{}
	}
	s.ended[serviceID] = ended
}

func setMark(marks *map[int64]bool, serviceID int64, set bool) {
	if !set {
		delete(*marks, serviceID)
		return
	}
	if *marks == nil {
		*marks = map[int64]bool{}
	}
	(*marks)[serviceID] = true
}

// ArchiverHost is the network alias a database's archiver answers on.
func ArchiverHost(serviceID int64) string {
	return "wal-s" + strconv.FormatInt(serviceID, 10) + ".dock"
}

// ArchiveFlags are the Postgres settings a container archives with.
// wal_recycle=off: a fresh segment is zero-filled, so the unused tail of
// one archive_timeout ends compresses to nothing (ADR 0093).
func ArchiveFlags(serviceID int64) []string {
	return []string{
		"-c", "archive_mode=on", "-c", "archive_timeout=" + strconv.Itoa(archiveTimeout), "-c", "wal_recycle=off",
		"-c", archiveCommand(serviceID),
	}
}

func archiveCommand(serviceID int64) string {
	return "archive_command=" + node.ProbePath + " wal-push " + ArchiverHost(serviceID) + ":" + strconv.Itoa(walarchive.Port) + " %p %f"
}

// Archives reports whether a database's container starts with
// ArchiveFlags: it archives to the database's archiver.
func Archives(spec node.ContainerSpec, serviceID int64) bool {
	cmd := archiveCommand(serviceID)
	return slices.Contains(spec.Args, cmd) || strings.Contains(spec.Cmd, cmd)
}

// RunsPostgres reports whether a start command runs the Postgres image's
// entrypoint, so ArchiveFlags can be added to it.
func RunsPostgres(cmd string) bool { return strings.Contains(cmd, "docker-entrypoint.sh postgres") }

// NewGeneration names a new WAL generation: each turn-on and each
// restore to a time archives into a fresh one.
func NewGeneration() string { return "g" + strconv.FormatInt(time.Now().UnixMilli(), 10) }

// Generation is one archive generation of a database with base backups
// to restore from: one unbroken history (ADR 0093).
type Generation struct {
	Name        string
	First, Last store.Backup
	Bases       int
}

// Generations groups base backups, oldest first, into their generations
// in repository; bases from elsewhere or not yet consistent are skipped.
func Generations(bases []store.Backup, repository string) []Generation {
	var out []Generation
	for _, b := range bases {
		if b.WalStart == "" || b.ConsistentAt == nil || b.Repository != repository {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Name == b.WalGeneration {
			out[n-1].Last = b
			out[n-1].Bases++
			continue
		}
		out = append(out, Generation{Name: b.WalGeneration, First: b, Last: b, Bases: 1})
	}
	return out
}

// Forget is the base backups, oldest first, that a window of days ending
// now no longer needs. While on, the newest one before the window stays:
// the window's start replays from it.
func Forget(bases []store.Backup, now time.Time, days int64, on bool) []store.Backup {
	start := now.Add(-time.Duration(days) * 24 * time.Hour)
	var before []store.Backup
	for _, b := range bases {
		if b.ConsistentAt != nil && b.ConsistentAt.Before(start) {
			before = append(before, b)
		}
	}
	if on && len(before) > 0 {
		before = before[:len(before)-1]
	}
	return before
}

// Droppable reports whether WAL object key under prefix can go: its
// generation has no kept base (from maps each kept generation to its
// oldest base's first segment) and isn't the current one while on, or it
// is a segment from before that base.
func Droppable(prefix, key string, from map[string]string, on bool, current string) bool {
	rest, ok := strings.CutPrefix(key, prefix)
	if !ok {
		return false
	}
	gen, _, ok := strings.Cut(rest, "/")
	if !ok {
		return false
	}
	start, kept := from[gen]
	if !kept {
		return !on || gen != current
	}
	file, _, ok := walarchive.ParseKey(prefix+gen+"/", key)
	return ok && walarchive.IsSegment(file) && file < start
}
