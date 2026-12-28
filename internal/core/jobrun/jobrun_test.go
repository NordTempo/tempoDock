package jobrun

import (
	"context"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/restic"
)

type quietHost struct{}

func (quietHost) NodeErr(_ int64, err error) error { return err }

func (quietHost) ConnectionFailed(context.Context, string, string, string, string, string) {}

func (quietHost) ConnectionWorks(context.Context, string) {}

// Backups and restores that start at the same moment on a new server
// install restic once and create the repository one at a time; a backup
// after that leaves it alone.
func TestBackupsAtOnceCreateOneRepository(t *testing.T) {
	const backups = 20
	rt := fake.New()
	r := New(Deps{Host: quietHost{}, Install: "test", ResticImage: "restic"})
	var ready sync.WaitGroup
	ready.Add(2 * backups)
	var exists atomic.Bool
	var installs, creates, creating, overlaps atomic.Int32
	rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		ready.Wait()
		switch spec.Script {
		case restic.InstallScript:
			installs.Add(1)
		case restic.FindScript:
			if !exists.Load() {
				return node.JobResult{Output: restic.RepoMissing + "\n"}, nil
			}
		case restic.CreateScript:
			creates.Add(1)
			if creating.Add(1) > 1 {
				overlaps.Add(1)
			}
			for range 1000 {
				runtime.Gosched()
			}
			creating.Add(-1)
			exists.Store(true)
		}
		return node.JobResult{}, nil
	})
	var done sync.WaitGroup
	for i := range backups {
		done.Go(func() {
			ready.Done()
			if _, err := r.Backup(t.Context(), 1, rt, restic.Repo{}, node.JobSpec{Name: "backup" + strconv.Itoa(i), Script: "back up"}); err != nil {
				t.Error(err)
			}
		})
		done.Go(func() {
			ready.Done()
			if _, err := r.Restic(t.Context(), 1, rt, restic.Repo{}, node.JobSpec{Name: "restore" + strconv.Itoa(i), Script: "restore"}); err != nil {
				t.Error(err)
			}
		})
	}
	done.Wait()
	if installs.Load() != 1 || creates.Load() == 0 || overlaps.Load() != 0 {
		t.Errorf("%d installs, %d jobs creating the repository, %d at the same time as another; want 1, some, 0", installs.Load(), creates.Load(), overlaps.Load())
	}
	before := creates.Load()
	if _, err := r.Backup(t.Context(), 1, rt, restic.Repo{}, node.JobSpec{Name: "later", Script: "back up"}); err != nil || creates.Load() != before {
		t.Errorf("a later backup: %v, %d more jobs creating the repository", err, creates.Load()-before)
	}
}

// Jobs that start at the same nanosecond, which a synctest bubble makes
// certain, still get names of their own: Docker refuses a second container
// with a name.
func TestJobsAtOnceHaveTheirOwnNames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := fake.New()
		r := New(Deps{Host: quietHost{}, Install: "test", ResticImage: "restic"})
		var names sync.Map
		rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
			if _, taken := names.LoadOrStore(spec.Name, true); taken {
				t.Errorf("container name %q is already in use", spec.Name)
			}
			return node.JobResult{}, nil
		})
		var done sync.WaitGroup
		for i := range 4 {
			done.Go(func() {
				name := "backup" + strconv.Itoa(i)
				if _, err := r.Backup(t.Context(), 1, rt, restic.Repo{URL: name}, node.JobSpec{Name: name, Script: "back up"}); err != nil {
					t.Error(err)
				}
			})
		}
		done.Wait()
	})
}
