package jobrun

import (
	"context"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/restic"
)

type quietHost struct{}

func (quietHost) NodeErr(_ int64, err error) error { return err }

func (quietHost) ConnectionFailed(context.Context, string, string, string, string, string) {}

func (quietHost) ConnectionWorks(context.Context, string) {}

// Backups and restores that start at the same moment on a new server
// install restic once, and the backups look for the repository to create
// one at a time.
func TestBackupsAtOnceCreateOneRepository(t *testing.T) {
	const backups = 20
	rt := fake.New()
	r := New(Deps{Host: quietHost{}, Install: "test", ResticImage: "restic"})
	var ready sync.WaitGroup
	ready.Add(2 * backups)
	var installs, creates, creating, overlaps atomic.Int32
	rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		ready.Wait()
		switch spec.Script {
		case restic.InstallScript:
			installs.Add(1)
		case restic.CreateScript:
			creates.Add(1)
			if creating.Add(1) > 1 {
				overlaps.Add(1)
			}
			for range 1000 {
				runtime.Gosched()
			}
			creating.Add(-1)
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
	if installs.Load() != 1 || creates.Load() != backups || overlaps.Load() != 0 {
		t.Errorf("%d installs, %d looks for the repository, %d at the same time as another; want 1, %d, 0", installs.Load(), creates.Load(), overlaps.Load(), backups)
	}
}
