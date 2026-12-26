package drill

import (
	"context"
	"fmt"

	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/store"
)

// removeLeft removes the service an earlier drill of svc left as name, and
// refuses when a service of someone else has that name.
func (s *Service) removeLeft(ctx context.Context, svc scope.Service, name string) error {
	left, err := s.d.Store.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: svc.Env.ID, Name: name})
	if store.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	run, err := s.d.Store.GetDrillRestore(ctx, store.GetDrillRestoreParams{ServiceID: svc.Svc.ID, RestoredTo: &left.ID})
	if err != nil && !store.IsNotFound(err) {
		return err
	}
	if err != nil || run.CreatedBy != s.d.System {
		return fmt.Errorf("a service named %s exists in %s, the name the drill restores into; rename or archive and delete it, then run the drill again",
			name, scope.Env{Project: svc.Project, Env: svc.Env})
	}
	return s.remove(ctx, scope.Service{Project: svc.Project, Env: svc.Env, Svc: left}, run.ID)
}

// restoredInto is the service the drill's restore made as name, and refuses
// one that was renamed or moved since: someone keeps it.
func (s *Service) restoredInto(ctx context.Context, svc scope.Service, restoreID int64, name string) (store.Service, error) {
	run, err := s.d.Store.GetBackup(ctx, restoreID)
	if err != nil {
		return store.Service{}, fmt.Errorf("find the drill's restore: %w", err)
	}
	if run.RestoredTo == nil {
		return store.Service{}, fmt.Errorf("restore %d made no service %s", restoreID, name)
	}
	left, err := s.d.Store.GetService(ctx, *run.RestoredTo)
	if err != nil {
		return store.Service{}, fmt.Errorf("find the drill's service %s: %w", name, err)
	}
	if left.Name != name || left.EnvironmentID != svc.Env.ID {
		return store.Service{}, fmt.Errorf("the drill's service %s was renamed or moved while it ran (it is called %s now), so it was neither checked nor removed; archive it if nobody needs it, then run the drill again", name, left.Name)
	}
	return left, nil
}

func (s *Service) remove(ctx context.Context, svc scope.Service, restoreID int64) error {
	if err := s.d.Host.Remove(ctx, svc); err != nil {
		return err
	}
	return s.deleteRows(ctx, svc, restoreID)
}

const releasesOf = `(SELECT id FROM releases WHERE service_id = +?1)`

// deletes are the rows of a service, in the order they can go.
var deletes = []struct{ table, where string }{
	{"alerts", `service_id = +?1`},
	{"vuln_ignores", `service_id = +?1`},
	{"preview_data", `service_id = +?1`},
	{"service_previews", `service_id = +?1`},
	{"diagnoses", `service_id = +?1 OR release_id IN ` + releasesOf},
	{"release_events", `release_id IN ` + releasesOf},
	{"service_runs", `service_id = +?1`},
	{"service_jobs", `service_id = +?1`},
	{"server_forwards", `service_id = +?1`},
	{"environment_move_services", `service_id = +?1`},
	{"backup_schedules", `service_id = +?1`},
	{"pitr", `service_id = +?1`},
	{"backup_checks", `service_id = +?1`},
	{"backups", `service_id = +?1`},
	{"volume_snapshot_restores", `service_id = +?1 OR to_service_id = +?1`},
	{"volume_snapshots", `service_id = +?1`},
	{"volumes", `service_id = +?1`},
	{"changesets", `service_id = +?1`},
	{"data_access", `service_id = +?1`},
	{"service_access", `service_id = +?1`},
	{"saved_queries", `service_id = +?1`},
	{"sensitive_columns", `service_id = +?1`},
	{"sensitive_keys", `service_id = +?1`},
	{"staged_domains", `service_id = +?1`},
	{"domain_paths", `service_id = +?1 OR domain_id IN (SELECT id FROM domains WHERE service_id = +?1)`},
	{"domains", `service_id = +?1`},
	{"git_connections", `service_id = +?1`},
	{"ensure_running", `service_id = +?1`},
	{"uptime_checks", `service_id = +?1`},
	{"status_sources", `service_id = +?1`},
	{"metric_dashboards", `service_id = +?1`},
	{"traffic_stats", `service_id = +?1`},
	{"traffic_paths", `service_id = +?1`},
	{"outgoing_stats", `service_id = +?1`},
	{"outgoing_answers", `service_id = +?1`},
	{"outgoing_paths", `service_id = +?1`},
	{"outgoing_traced", `service_id = +?1`},
	{"variables", `environment_id = (SELECT environment_id FROM services WHERE id = +?1) AND coalesce(service_id, 0) = +?1`},
	{"site_funnels", `site_id IN (SELECT id FROM sites WHERE service_id = +?1)`},
	{"site_goals", `site_id IN (SELECT id FROM sites WHERE service_id = +?1)`},
	{"site_markers", `site_id IN (SELECT id FROM sites WHERE service_id = +?1)`},
	{"sites", `service_id = +?1`},
	{"releases", `service_id = +?1`},
	{"services", `id = +?1`},
}

func (s *Service) deleteRows(ctx context.Context, svc scope.Service, restoreID int64) error {
	defer s.d.Alerts.Exclusive()()
	tx, err := s.d.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, q := range []string{
		`DELETE FROM backup_logs WHERE backup_id = +?1 AND +?2 IN (SELECT restored_to FROM backups WHERE id = +?1)`,
		`DELETE FROM backups WHERE id = +?1 AND restored_to = +?2`,
	} {
		if _, err := tx.ExecContext(ctx, q, restoreID, svc.Svc.ID); err != nil {
			return fmt.Errorf("delete the drill's restore run: %w", err)
		}
	}
	for _, d := range deletes {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+d.table+" WHERE "+d.where, svc.Svc.ID); err != nil {
			return fmt.Errorf("delete the %s of %s: %w", d.table, svc, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.d.Alerts.Forget(func(al store.Alert) bool {
		return al.ServiceID != nil && *al.ServiceID == svc.Svc.ID
	})
	s.d.Host.Forget(svc.Svc.ID)
	return nil
}
