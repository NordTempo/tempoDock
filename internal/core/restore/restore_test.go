package restore

import "testing"

func TestFailedNameFitsAServiceName(t *testing.T) {
	for _, c := range []struct {
		into       Into
		name, want string
	}{
		{Into{ID: 7}, "db-restored", "db-restored-failed-7"},
		{Into{ID: 7, Snapshot: true}, "db-restored", "db-restored-failed-s7"},
		{Into{ID: 1234}, "a-database-with-a-very-long-name", "a-database-with-a-ve-failed-1234"},
		{Into{ID: 1234}, "twenty-characters-x-long", "twenty-characters-x-failed-1234"},
	} {
		if got := c.into.FailedName(c.name); got != c.want || len(got) > 32 {
			t.Errorf("%s of %s = %s, want %s", c.into, c.name, got, c.want)
		}
	}
}
