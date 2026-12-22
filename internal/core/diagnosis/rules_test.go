package diagnosis

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/registryupkeep"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/node"
)

// Each rule on the output and facts of a real failure of its kind; the
// cases that must not match keep the rules from guessing.
func TestDiagnoseRules(t *testing.T) {
	web := relconfig.Config{Port: 8080, Published: true, HealthCheckPath: "/health", HealthCheckTimeout: 60, MemoryMB: 512,
		Env: map[string]string{"PORT": "8080", "NODE_ENV": "production"}}
	health := func(msg string, lines ...string) Input {
		return Input{Service: "web", Environment: "production", Step: apitypes.ReleaseHealthChecking, Code: apitypes.CodeHealthCheckFailed,
			Err: msg, Config: web, Health: node.ParseHealthFailure(msg), Container: lines}
	}
	const closed = "health check timed out after 1m0s: connect to 127.0.0.1:20001: connection closed, is the app listening on the container port?"
	pre := func(code int, lines ...string) Input {
		return Input{Service: "web", Environment: "production", Step: apitypes.ReleaseStarting, Code: apitypes.CodeDeployFailed,
			Err: "pre-deploy command exited", Config: web, PreDeploy: &apitypes.DiagnosisPreDeploy{Command: "npm run migrate", ExitCode: &code, Tail: Lines(lines)}}
	}
	withLast := func(in Input, env map[string]string) Input {
		in.Last = &relconfig.Config{Env: env}
		return in
	}
	for _, tc := range []struct {
		name    string
		in      Input
		rule    string
		summary string
	}{
		{"port mismatch, fastify", health(closed, `{"level":30,"msg":"Server listening at http://0.0.0.0:3000"}`),
			"port_mismatch", "The app listens on :3000, Dock checks :8080"},
		{"port mismatch, express", health(closed, "Example app listening on port 3000"),
			"port_mismatch", "The app listens on :3000, Dock checks :8080"},
		{"loopback only, uvicorn", health(closed, "INFO:     Uvicorn running on http://127.0.0.1:8080 (Press CTRL+C to quit)"),
			"loopback_only", "The app listens only on 127.0.0.1 inside its container; make it listen on 0.0.0.0:8080"},
		{"nothing listening, no port said", health(closed, "starting worker"),
			"not_listening", "Nothing answered on :8080 within 60s"},
		{"health path 404", health("health check timed out after 1m0s: GET http://127.0.0.1:20001/health returned 404 Not Found", "listening on :8080"),
			"health_path", "GET /health answered 404: the app has no such path"},
		{"oom", health("health check failed: " + node.ExitedError(137, true, 512<<20).Error()),
			"oom_killed", "Killed for using more than its 512 MB memory limit"},
		{"killed 137 without an oom event", health("health check failed: " + node.ExitedError(137, false, 512<<20).Error()),
			"oom_killed", "Killed (exit code 137), most likely for using more than its 512 MB memory limit"},
		{"at the process limit, jvm", health("health check failed: "+node.ExitedError(1, false, 0).Error(),
			"[0.412s][warning][os,thread] Failed to start thread \"Unknown thread\" - pthread_create failed (EAGAIN) for attributes: stacksize: 1024k"),
			"process_limit", "Couldn't start a new process or thread: most likely at the server's limit of processes per container (4096 unless set)"},
		{"at the process limit, go", health("health check failed: "+node.ExitedError(2, false, 0).Error(),
			"runtime: failed to create new OS thread (have 4090 already; errno=11)", "fatal error: newosproc"),
			"process_limit", "Couldn't start a new process or thread: most likely at the server's limit of processes per container (4096 unless set)"},
		{"a refused thread in an app that never exited isn't the cause", health(closed, "pthread_create failed (EAGAIN)", "starting worker"),
			"not_listening", "Nothing answered on :8080 within 60s"},
		{"exit 127", health("health check failed: "+node.ExitedError(127, false, 0).Error(), "/bin/sh: 1: bun: not found"),
			"missing_binary", "The start command's program (bun) isn't in the image"},
		{"missing variable removed since", withLast(health("health check failed: "+node.ExitedError(1, false, 0).Error(),
			"Error: DATABASE_URL is not set"), map[string]string{"DATABASE_URL": "postgres://x"}),
			"missing_variable", "DATABASE_URL isn't set (removed since the last good release)"},
		{"python KeyError", health("health check failed: "+node.ExitedError(1, false, 0).Error(), "KeyError: 'SECRET_KEY_BASE'"),
			"missing_variable", "SECRET_KEY_BASE isn't set"},
		{"a variable that is set isn't missing", health("health check failed: "+node.ExitedError(1, false, 0).Error(), "NODE_ENV is required to be production", "Error: boom"),
			"exited", "The app exited with code 1 while starting"},
		{"pre-deploy failed", pre(1, "Running migrations", "error: relation \"users\" already exists"),
			"pre_deploy_failed", "The pre-deploy command exited with code 1; what it changed before is not rolled back"},
		{"wrong architecture", health("health check failed: "+node.ExitedError(1, false, 0).Error(), "exec /app/server: exec format error"),
			"wrong_arch", "The image was built for another CPU architecture than the server's"},
		{"pull refused", Input{Step: apitypes.ReleaseBuilding, Code: apitypes.CodeBuildFailed, Pulled: true, Config: web,
			Err: "pull ghcr.io/x/y:1: unauthorized: authentication required"},
			"pull_failed", "The image's registry refused access; add or fix its registry credentials"},
		{"anonymous pull refused", Input{Step: apitypes.ReleaseBuilding, Code: apitypes.CodeBuildFailed, Pulled: true, Config: web,
			Err: `pull ghcr.io/x/y:1: Head "https://ghcr.io/v2/x/y/manifests/1": no basic auth credentials`},
			"pull_failed", "The image's registry refused access; add or fix its registry credentials"},
		{"push timed out", Input{Step: apitypes.ReleaseBuilding, Code: apitypes.CodeBuildFailed, Config: web,
			Err: `build failed: push 127.0.0.1:5000/dock/p1_e1_s1:5: failed to do request: Head "https://127.0.0.1:5000/v2/dock/p1_e1_s1/blobs/sha256:e3a8": net/http: timeout awaiting response headers`},
			"push_failed", "The image built, but the platform registry didn't answer in time; deploy again, and if it keeps failing an operator checks `dock registry` and the registry's storage"},
		{"push refused by a full spool", Input{Step: apitypes.ReleaseBuilding, Code: apitypes.CodeBuildFailed, Config: web,
			Err: "build failed: push 127.0.0.1:5000/dock/p1_e1_s1:5: received unexpected HTTP status: 500 Internal Server Error (" + RegistryStorageSays +
				registryupkeep.BucketTrouble(&apitypes.RegistryBucket{State: "failing", Refusing: "spool", WaitingBytes: 20 << 30}) + ")"},
			"push_failed", "The image built, but the platform registry didn't take it: the bucket is too slow, and the 20.0 GB of pushes waiting on the control plane's disk filled the spool; deploys work again as uploads free it, see `dock registry`"},
		{"the pull back from the registry failed", Input{Step: apitypes.ReleaseBuilding, Code: apitypes.CodeBuildFailed, Config: web,
			Err: "build failed: pull 127.0.0.1:5000/dock/p1_e1_s1:5: manifest unknown"},
			"push_failed", "The image built and was pushed, but this server couldn't pull it back from the platform registry; deploy again, and if it keeps failing an operator checks `dock registry` and the registry's storage"},
		{"a build step failed", Input{Step: apitypes.ReleaseBuilding, Code: apitypes.CodeBuildFailed, Config: web,
			Err: "build failed: failed to solve: process \"/bin/sh -c pnpm build\" did not complete successfully: exit code: 1"},
			"build_failed", "The build failed"},
		{"offline", Input{Step: apitypes.ReleaseBuilding, Code: apitypes.CodeDeployFailed, Offline: true, Config: web},
			"server_offline", "The server went offline during building; the previous release kept serving"},
		{"no rule", Input{Step: apitypes.ReleaseHealthChecking, Code: apitypes.CodeDeployFailed, Config: web, Err: "routes could not be updated: boom"},
			"", "No rule matched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := diagnose(&tc.in)
			if got.cause.Rule != tc.rule || got.cause.Summary != tc.summary {
				t.Errorf("cause = %q %q, want %q %q", got.cause.Rule, got.cause.Summary, tc.rule, tc.summary)
			}
			matched := 0
			for _, c := range got.checked {
				if c.Matched {
					matched++
				}
				if c.Why == "" {
					t.Errorf("check %s has no reason", c.Rule)
				}
			}
			if want := min(len(tc.rule), 1) + len(got.also); matched != want {
				t.Errorf("%d checks matched, want %d: %+v", matched, want, got.checked)
			}
		})
	}
}

// An app that exited during its health check never answered: the port
// rules say so instead of "the port answered". A path that answered 5xx
// exists, so changing the health check path is no fix.
func TestDiagnoseExitedAndServerErrors(t *testing.T) {
	web := relconfig.Config{Port: 8080, Published: true, HealthCheckPath: "/health", HealthCheckTimeout: 60}
	health := func(msg string) *Input {
		return &Input{Step: apitypes.ReleaseHealthChecking, Code: apitypes.CodeHealthCheckFailed, Err: msg, Config: web, Health: node.ParseHealthFailure(msg)}
	}
	exited := health("health check failed: " + node.ExitedError(3, false, 0).Error())
	for _, rule := range []func(*Input) verdict{rulePortMismatch, ruleLoopbackOnly, ruleNotListening} {
		if v := rule(exited); v.matched || v.why != "it exited before the port could answer" {
			t.Errorf("port rule on an exit: %+v", v)
		}
	}
	v := ruleHealthPath(health("health check timed out after 1m0s: GET http://127.0.0.1:20001/health returned 500 Internal Server Error"))
	if !v.matched || v.fix != nil {
		t.Errorf("health path answering 500: %+v", v)
	}
}

// A shell start command's missing program is the one the shell names,
// not the shell.
func TestMissingProgramIn(t *testing.T) {
	for line, want := range map[string]string{
		"sh: httpd: not found":                              "httpd",
		"sh: 1: httpd: not found":                           "httpd",
		"/bin/sh: httpd: command not found":                 "httpd",
		"bash: line 1: httpd: command not found":            "httpd",
		`exec: "httpd": executable file not found in $PATH`: "httpd",
		"exec /app/run: no such file or directory":          "",
		"listening on :8080":                                "",
	} {
		if got := missingProgramIn(line); got != want {
			t.Errorf("missingProgramIn(%q) = %q, want %q", line, got, want)
		}
	}
}
