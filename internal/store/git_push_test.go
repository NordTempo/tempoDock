package store

import (
	"context"
	"testing"
)

// A connection starts from its last pushed release or skipped push: not
// from a manual deploy, a compose sync, or a push from before it was
// connected or its branch changed.
func TestGitLastPushMigration(t *testing.T) {
	ctx := context.Background()
	path := openBefore(t, "_git_last_push.sql",
		`INSERT INTO orgs (id, slug, name) VALUES (1, 'one', 'One')`,
		`INSERT INTO servers (id, name, local) VALUES (1, 'local', 1)`,
		`INSERT INTO projects (id, org_id, name) VALUES (1, 1, 'shop')`,
		`INSERT INTO environments (id, project_id, name, server_id) VALUES (1, 1, 'production', 1)`,
		`INSERT INTO services (id, environment_id, name) VALUES (1, 1, 'web'), (2, 1, 'api'), (3, 1, 'docs'), (4, 1, 'site')`,
		`INSERT INTO git_connections (id, service_id, hook_id, repo, branch, secret, created_by, created_at) VALUES
			(1, 1, 'a', 'acme/shop', 'main', x'01', 'ada', '2026-02-01 00:00:00'),
			(2, 2, 'b', 'acme/api', 'v1', x'01', 'ada', '2026-02-01 00:00:00'),
			(3, 3, 'c', 'acme/shop', 'main', x'01', 'ada', '2026-02-01 00:00:00'),
			(4, 4, 'd', 'acme/shop', 'v2', x'01', 'ada', '2026-02-01 00:00:00')`,
		`INSERT INTO git_skips (connection_id, sha, reason, created_at) VALUES (3, 'abc', 'nothing watched', '2026-02-05 10:00:00.5+00:00')`,
		`INSERT INTO audit_events (actor, actor_kind, action, project_id, environment_id, target, summary, created_at) VALUES
			('ada', 'user', 'git.update', 1, 1, 'shop/production/site', 'source is now acme/shop@v2', '2026-02-03 00:00:00'),
			('ada', 'user', 'git.update', 1, 1, 'shop/production/web', 'watches docs', '2026-02-03 00:00:00')`,
		`INSERT INTO releases (service_id, number, source, status, config, created_by, created_at) VALUES
			(1, 1, 'upload', 'superseded', '{}', 'github:octocat', '2026-02-02 10:00:00'),
			(1, 2, 'upload', 'active', '{}', 'ada', '2026-02-03 10:00:00'),
			(2, 1, 'upload', 'superseded', '{}', 'github:octocat', '2026-01-02 10:00:00'),
			(2, 2, 'upload', 'active', '{}', 'ada', '2026-02-03 10:00:00'),
			(3, 1, 'upload', 'active', '{}', 'github:octocat', '2026-02-02 10:00:00'),
			(4, 1, 'upload', 'superseded', '{}', 'github:octocat', '2026-02-02 10:00:00'),
			(4, 2, 'image', 'active', '{}', 'github:octocat', '2026-02-04 10:00:00')`,
	)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for service, day := range map[int64]int{1: 2, 2: 0, 3: 5, 4: 0} {
		conn, err := s.GetGitConnectionByService(ctx, service)
		if err != nil {
			t.Fatal(err)
		}
		got := 0
		if conn.LastPushAt != nil {
			got = conn.LastPushAt.Day()
		}
		if got != day {
			t.Errorf("service %d: last push on day %d, want %d", service, got, day)
		}
	}
}
