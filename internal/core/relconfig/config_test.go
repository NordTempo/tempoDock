package relconfig

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/repoconfig"
	"github.com/NordTempo/tempoDock/internal/store"
)

// TestHealthCheckOf: a deploy asks an unpublished Postgres template to
// accept connections, and everything else what it asked before.
func TestHealthCheckOf(t *testing.T) {
	pg := (Config{HealthPort: 5432, HealthKind: node.HealthPostgres, HealthCheckTimeout: 60}).HealthCheck(5 * time.Second)
	if pg.Port != 5432 || pg.Kind != node.HealthPostgres {
		t.Errorf("Postgres template: %+v", pg)
	}
	if hc := (Config{HealthPort: 6379, HealthCheckTimeout: 60}).HealthCheck(5 * time.Second); hc.Port != 6379 || hc.Kind != "" {
		t.Errorf("another template: %+v", hc)
	}
	if hc := (Config{Port: 8080, Published: true, HealthPort: 5432, HealthKind: node.HealthPostgres}).HealthCheck(5 * time.Second); hc.Port != 0 || hc.Kind != "" {
		t.Errorf("published service: %+v", hc)
	}
}

func TestLiveness(t *testing.T) {
	want := func(port int, path string) *node.LivenessCheck {
		return &node.LivenessCheck{
			Port: port, Path: path, Interval: 30 * time.Second, Timeout: 5 * time.Second, Retries: 3,
			StartPeriod: 60 * time.Second, StartInterval: 2 * time.Second,
		}
	}
	tests := []struct {
		name string
		cfg  Config
		want *node.LivenessCheck
	}{
		// Zeros, as in a config sealed before the ongoing check existed.
		{"published HTTP", Config{Port: 3000, Published: true, HealthCheckPath: "/up", HealthCheckTimeout: 60}, want(3000, "/up")},
		{"published TCP", Config{Port: 8080, Published: true, HealthCheckTimeout: 60}, want(8080, "")},
		{"template database", Config{Port: 8080, HealthPort: 5432, HealthCheckTimeout: 60}, want(5432, "")},
		// The ongoing check of a Postgres template stays TCP (liveness).
		{"Postgres template", Config{Port: 8080, HealthPort: 5432, HealthKind: node.HealthPostgres, HealthCheckTimeout: 60}, want(5432, "")},
		// A published service never gets the kind: it is the port probe's.
		{"published with a kind", Config{Port: 8080, Published: true, HealthPort: 5432, HealthKind: node.HealthPostgres, HealthCheckTimeout: 60}, want(8080, "")},
		{"worker", Config{Port: 8080, HealthCheckTimeout: 60}, nil},
		{"off", Config{Port: 3000, Published: true, HealthCheckInterval: LivenessOff}, nil},
		{"set", Config{
			Port: 3000, Published: true, HealthCheckInterval: 1, HealthCheckProbeTimeout: 9, HealthCheckRetries: 4, HealthCheckStartPeriod: 20, HealthCheckTimeout: 60,
		}, &node.LivenessCheck{Port: 3000, Interval: time.Second, Timeout: 9 * time.Second, Retries: 4, StartPeriod: 20 * time.Second, StartInterval: time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.cfg.Liveness()
			if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// dock.toml's `health_check_interval = "off"` reaches the service settings
// as -1, so the release gets no ongoing check.
func TestRepoHealthCheckIntervalOff(t *testing.T) {
	rc, err := repoconfig.Parse([]byte("[deploy]\nhealth_check_interval = \"off\"\nhealth_check_retries = 5\n"))
	if err != nil {
		t.Fatal(err)
	}
	var s store.Service
	RepoOf(&rc).Apply(&s)
	if s.HealthCheckIntervalSeconds != LivenessOff || s.HealthCheckRetries != 5 {
		t.Fatalf("interval %d, retries %d; want %d, 5", s.HealthCheckIntervalSeconds, s.HealthCheckRetries, LivenessOff)
	}
}

// Releases on servers hold their config sealed as this JSON, every field
// set in it: one that no longer reads would start a release without it.
func TestConfigReadsSealedReleases(t *testing.T) {
	want, err := os.ReadFile("testdata/sealed.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(want))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != strings.TrimSpace(string(want)) {
		t.Errorf("a sealed config changed on its way through Config:\n%s", got)
	}
}
