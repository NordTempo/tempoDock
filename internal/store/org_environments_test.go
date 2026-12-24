package store

import (
	"context"
	"slices"
	"testing"
)

// An upgrade gives every org production, previews and the names its live
// projects use, all on any server, and leaves every server open to all.
func TestOrgEnvironmentsMigration(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, openBefore(t, "_org_environments.sql",
		`INSERT INTO orgs (id, slug, name) VALUES (1, 'one', 'One'), (2, 'two', 'Two')`,
		`INSERT INTO servers (id, name, local) VALUES (1, 'vps', 1)`,
		`INSERT INTO projects (id, org_id, name, archived_at) VALUES (1, 1, 'shop', NULL), (2, 1, 'blog', NULL), (3, 1, 'old', CURRENT_TIMESTAMP)`,
		`INSERT INTO environments (project_id, name, server_id, preview) VALUES
			(1, 'production', 1, 0), (1, 'staging', 1, 0), (1, 'pr-7', 1, 1), (2, 'production', 1, 0), (2, 'staging', 1, 0), (3, 'gone', 1, 0)`,
	))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for org, want := range map[int64][]string{1: {"previews", "production", "staging"}, 2: {"previews", "production"}} {
		rows, err := s.ListDefinedEnvironments(ctx, org)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range rows {
			if !r.AnyServer {
				t.Errorf("org %d: %s isn't on any server", org, r.Name)
			}
			got = append(got, r.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("org %d has %v, want %v", org, got, want)
		}
	}
	if closed, err := s.ListServersClosedToOrg(ctx, 2); err != nil || len(closed) != 0 {
		t.Errorf("servers closed to an org after the upgrade: %v, %v", closed, err)
	}
}

// Names projects use that were never defined are defined by the upgrade.
func TestDefinedEnvironmentsMigration(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, openBefore(t, "_defined_environments.sql",
		`INSERT INTO orgs (id, slug, name) VALUES (1, 'one', 'One')`,
		`INSERT INTO org_environments (org_id, name, any_server) VALUES (1, 'production', 0), (1, 'previews', 1)`,
		`INSERT INTO servers (id, name, local) VALUES (1, 'vps', 1)`,
		`INSERT INTO projects (id, org_id, name) VALUES (1, 1, 'shop')`,
		`INSERT INTO environments (project_id, name, server_id, preview) VALUES (1, 'production', 1, 0), (1, 'qa', 1, 0), (1, 'pr-7', 1, 1)`,
	))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	rows, err := s.ListDefinedEnvironments(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := []OrgEnvironment{{OrgID: 1, Name: "previews", AnyServer: true}, {OrgID: 1, Name: "production"}, {OrgID: 1, Name: "qa", AnyServer: true}}
	if !slices.Equal(rows, want) {
		t.Errorf("the org has %+v, want %+v", rows, want)
	}
}
