package backupcheck

import (
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

func TestDue(t *testing.T) {
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 11, day, hour, minute, 0, 0, time.UTC) }
	row := func(status apitypes.BackupStatus, started time.Time) *store.BackupCheck {
		return &store.BackupCheck{Status: string(status), StartedAt: started}
	}
	started := at(1, 14, 0)
	for name, tc := range map[string]struct {
		last *store.BackupCheck
		want time.Time
	}{
		"never checked: the first backup hour after the daemon started": {nil, at(2, 3, 0)},
		"passed: the same hour a week later":                            {row(apitypes.BackupSucceeded, at(8, 3, 2)), at(15, 3, 0)},
		"passed by hand in the afternoon: the backup hour a week on":    {row(apitypes.BackupSucceeded, at(8, 16, 0)), at(16, 3, 0)},
		"skipped counts as run":                                         {row(apitypes.BackupSkipped, at(8, 3, 2)), at(15, 3, 0)},
		"failed: again the next day":                                    {row(apitypes.BackupFailed, at(8, 3, 2)), at(9, 3, 0)},
		"running: not due":                                              {row(apitypes.BackupRunning, at(8, 3, 2)), time.Time{}},
	} {
		if got := Due(tc.last, 3, started, time.UTC); !got.Equal(tc.want) {
			t.Errorf("%s: due %v, want %v", name, got, tc.want)
		}
	}
}
