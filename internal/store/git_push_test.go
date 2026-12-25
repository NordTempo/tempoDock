package store

import (
	"context"
	"testing"
)

// A connection starts from its last pushed release, not from a manual
// deploy or from what the service deployed before it was connected.
func TestGitLastPushMigration(t *testing.T) {
	ctx := context.Background()
	path := openBefore(t, "_git_last_push.sql",
		`INSERT INTO orgs (id, slug, name) VALUES (1, 'one', 'One')`,
		`INSERT INTO servers (id, name, local) VALUES (1, 'local', 1)`,
		`INSERT INTO projects (id, org_id, name) VALUES (1, 1, 'shop')`,
		`INSERT INTO environments (id, project_id, name, server_id) VALUES (1, 1, 'production', 1)`,
		`INSERT INTO services (id, environment_id, name) VALUES (1, 1, 'web'), (2, 1, 'api')`,
		`INSERT INTO git_connections (id, service_id, hook_id, repo, branch, secret, created_by, created_at) VALUES
			(1, 1, 'a', 'acme/shop', 'main', x'01', 'ada', '2026-02-01 00:00:00'),
			(2, 2, 'b', 'acme/api', 'v1', x'01', 'ada', '2026-02-01 00:00:00')`,
		`INSERT INTO releases (service_id, number, source, status, config, created_by, created_at) VALUES
			(1, 1, 'upload', 'superseded', '{}', 'github:octocat', '2026-02-02 10:00:00'),
			(1, 2, 'upload', 'active', '{}', 'ada', '2026-02-03 10:00:00'),
			(2, 1, 'upload', 'superseded', '{}', 'github:octocat', '2026-01-02 10:00:00'),
			(2, 2, 'upload', 'active', '{}', 'ada', '2026-02-03 10:00:00')`,
	)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	pushed, err := s.GetGitConnectionByService(ctx, 1)
	if err != nil || pushed.LastPushAt == nil || pushed.LastPushAt.Day() != 2 {
		t.Fatalf("pushed: %v, %v", pushed.LastPushAt, err)
	}
	if manual, err := s.GetGitConnectionByService(ctx, 2); err != nil || manual.LastPushAt != nil {
		t.Fatalf("never pushed: %v, %v", manual.LastPushAt, err)
	}
}
