package backupsched

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"
)

func TestRunWakesOnKickTimeAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(Deps{Log: slog.New(slog.DiscardHandler)})
		ctx, cancel := context.WithCancel(t.Context())
		passes := make(chan time.Time, 10)
		results := []struct {
			next time.Time
			err  error
		}{
			{},                              // nothing scheduled: sleeps until kicked
			{next: now().Add(time.Hour)},    // wakes at that time
			{err: errors.New("store down")}, // retries after 10 minutes
			{},
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.Run(ctx, func(context.Context) (time.Time, error) {
				passes <- now()
				r := results[0]
				results = results[1:]
				return r.next, r.err
			})
		}()
		start := <-passes
		synctest.Wait()
		if len(passes) != 0 {
			t.Fatal("a pass ran with nothing due and no kick")
		}
		s.Kick()
		if at := <-passes; !at.Equal(start) {
			t.Fatalf("the kicked pass ran at +%v", at.Sub(start))
		}
		if at := <-passes; at.Sub(start) != time.Hour {
			t.Fatalf("the timed pass ran at +%v, want +1h", at.Sub(start))
		}
		if at := <-passes; at.Sub(start) != time.Hour+retry {
			t.Fatalf("the retry ran at +%v, want +1h10m", at.Sub(start))
		}
		cancel()
		<-done
	})
}
