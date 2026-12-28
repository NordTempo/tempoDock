package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// releaseToWait is release n of t or, for 0, its newest one. While a push or
// `dock git deploy` is queued, that is the release it starts: the wait ends
// once it has, or fails with why it didn't.
func (w *watcher) releaseToWait(ctx context.Context, t target, n int64) (apitypes.Release, error) {
	if n != 0 {
		return get[apitypes.Release](ctx, w.s, t.servicePath()+"/releases/"+itoa(n))
	}
	before, err := newestRelease(ctx, w.s, t)
	if err != nil {
		return apitypes.Release{}, err
	}
	src, err := get[apitypes.GitSource](ctx, w.s, t.servicePath()+"/git")
	if err != nil {
		return apitypes.Release{}, err
	}
	conn := src.Connection
	var queued *apitypes.Commit
	if conn != nil && conn.Pending != nil {
		w.g.io.Progressf("Waiting for the queued deploy of %s to start", commitText(*conn.Pending))
		if queued, conn, err = w.queueEmpty(ctx, t, *conn); err != nil {
			return apitypes.Release{}, err
		}
	}
	newest, err := newestRelease(ctx, w.s, t)
	if err != nil {
		return apitypes.Release{}, err
	}
	// A release's times have whole seconds.
	refused := conn != nil && conn.NotDeployed() && (queued != nil || conn.LastEventAt.Truncate(time.Second).After(newest.CreatedAt))
	if !refused && queued != nil && newest.Number == before.Number && !runs(newest, *queued) {
		live, err := liveRelease(ctx, w.s, t)
		if err != nil || runs(live, *queued) {
			return live, err
		}
		refused = true
	}
	switch {
	case refused:
		why := "its repository was disconnected"
		if conn != nil {
			why = conn.LastEvent
		}
		return apitypes.Release{}, &output.Error{
			Exit:    output.ExitDeployFailed,
			Code:    string(apitypes.CodeDeployFailed),
			Message: fmt.Sprintf("the last deploy of %s from its repository started no release: %s", t, why),
			Hint:    fmt.Sprintf("Try again with `dock git deploy %s`.", t.flags()),
		}
	case newest.Number == 0:
		return apitypes.Release{}, noReleases(t)
	}
	return newest, nil
}

// newestRelease is t's newest release, the zero one when it has none.
func newestRelease(ctx context.Context, s *session, t target) (apitypes.Release, error) {
	rels, err := get[[]apitypes.Release](ctx, s, t.servicePath()+"/releases?limit=1")
	if err != nil || len(rels) == 0 {
		return apitypes.Release{}, err
	}
	return rels[0], nil
}

// liveRelease is t's active release, the zero one when it has none.
func liveRelease(ctx context.Context, s *session, t target) (apitypes.Release, error) {
	svc, err := get[apitypes.Service](ctx, s, t.servicePath())
	if err != nil || svc.ActiveRelease == nil {
		return apitypes.Release{}, err
	}
	return get[apitypes.Release](ctx, s, t.servicePath()+"/releases/"+itoa(*svc.ActiveRelease))
}

func runs(r apitypes.Release, c apitypes.Commit) bool {
	return r.Commit != nil && r.Commit.SHA == c.SHA
}

func noReleases(t target) error {
	return &output.Error{
		Exit:    output.ExitNotFound,
		Message: t.String() + " has no releases yet",
		Hint:    fmt.Sprintf("Deploy with `dock deploy %s`.", t.flags()),
	}
}

// queueEmpty waits until conn, t's connection, has nothing queued. It
// returns the last commit that was, and the connection as it is then (nil
// when it is gone).
func (w *watcher) queueEmpty(ctx context.Context, t target, conn apitypes.GitConnection) (*apitypes.Commit, *apitypes.GitConnection, error) {
	queued := conn.Pending
	tick := time.NewTicker(refetchEvery)
	defer tick.Stop()
	events := w.events
	for {
		var now *apitypes.GitConnection
		select {
		case <-ctx.Done():
			return queued, nil, ctx.Err()
		case ev, ok := <-events:
			if !ok {
				events = nil
				tick.Reset(2 * time.Second)
				continue
			}
			if ev.Type != apitypes.EventGit {
				continue
			}
			now = ev.Git
		case <-tick.C:
			src, err := get[apitypes.GitSource](ctx, w.s, t.servicePath()+"/git")
			if err != nil {
				return queued, nil, err
			}
			now = src.Connection
		}
		if now == nil || now.Pending == nil {
			return queued, now, nil
		}
		queued = now.Pending
	}
}
