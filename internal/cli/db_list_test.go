package cli

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func TestDBListOneEnvironment(t *testing.T) {
	database := func(environment string, backup *apitypes.BackupRun) apitypes.OrgDatabase {
		return apitypes.OrgDatabase{
			Project: "shop", Environment: environment, Service: "db", Engine: apitypes.EnginePostgres,
			Status: apitypes.ServiceStatus{State: apitypes.ServiceRunning}, UsedBy: []string{"web"},
			Backup: backup,
		}
	}
	setup(t)
	newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/org/databases": jsonReply([]apitypes.OrgDatabase{
			database("production", &apitypes.BackupRun{Status: apitypes.BackupFailed}), database("staging", nil),
		}),
	})
	code, stdout, stderr := exec(t, "db", "list", "-e", "production")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "shop/production/db") || !strings.Contains(stdout, "failed") || strings.Contains(stdout, "staging") {
		t.Errorf("databases in production:\n%s", stdout)
	}
}

func TestDBListSaysWhatItLastKnew(t *testing.T) {
	database := func(name string, template apitypes.Template, status apitypes.ServiceStatus) apitypes.OrgDatabase {
		return apitypes.OrgDatabase{Project: "shop", Environment: "production", Service: name, Engine: apitypes.EnginePostgres, Template: template, Status: status}
	}
	setup(t)
	newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/org/databases": jsonReply([]apitypes.OrgDatabase{
			database("seen", apitypes.TemplatePgvector, apitypes.ServiceStatus{State: apitypes.ServiceRunning, ServerOffline: true, UpdatedAt: new(time.Now())}),
			database("unseen", apitypes.TemplateRedis, apitypes.ServiceStatus{State: apitypes.ServiceRunning, ServerOffline: true}),
		}),
	})
	code, stdout, stderr := exec(t, "db", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, want := range []string{`seen +pgvector +running \(last known\)`, `unseen +postgres +unknown`} {
		if !regexp.MustCompile(want).MatchString(stdout) {
			t.Errorf("no %q in:\n%s", want, stdout)
		}
	}
}
