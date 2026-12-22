// Package diagnosis says why a deploy, a running service or a one-off run
// failed (ADR 0071): Input is what the platform knows, Fill puts the
// likely cause and what was ruled out into the stored diagnosis. Pure
// functions over their input; core gathers it, and stores the result.
//
// The rules are a small, ordered set, each matching on facts the platform
// has (an exit code, an OOM kill, the health check's answer, the
// release's variables) and, where it reads the app's output, a log line
// together with such a fact, never a log line alone. The first rule that
// matches is the likely cause; every rule that applies to the step the
// release failed in is listed with its verdict, so a reader sees what was
// ruled out. No rule matching is an answer too.
package diagnosis

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/errparse"
	"github.com/NordTempo/tempoDock/internal/node"
)

// Input is what the rules judge a failure by. Zero fields are facts
// nobody has, and the rules that need them don't apply.
type Input struct {
	Kind                 apitypes.DiagnosisKind
	Service, Environment string
	Step                 apitypes.ReleaseStatus
	Code                 apitypes.ErrorCode
	Err                  string

	Offline bool

	Pulled bool
	Config relconfig.Config

	Last      *relconfig.Config
	Health    node.HealthFailure
	Exit      *apitypes.DiagnosisExit
	PreDeploy *apitypes.DiagnosisPreDeploy

	// Stalled is the step that ran out of time, or nil.
	Stalled *Stalled

	Container []string
	Build     []string

	listen *listenAt
}

// Stalled is a deploy step that ran out of its deadline.
type Stalled struct {
	// What is the step as a phrase: "pulling the image".
	What  string
	Limit time.Duration
	// Hint is what to do besides deploying again, or "".
	Hint string
}

// String is "pulling the image didn't finish in 10 minutes".
func (s Stalled) String() string {
	return fmt.Sprintf("%s didn't finish in %s", s.What, humanDuration(s.Limit))
}

type verdict struct {
	skip    bool
	matched bool
	why     string
	summary string
	detail  string
	fix     *apitypes.DiagnosisFix

	lines []int
}

type rule struct {
	id    string
	check func(*Input) verdict
}

type result struct {
	cause   apitypes.DiagnosisCause
	also    []string
	checked []apitypes.DiagnosisCheck

	matched []int
}

const kindRun apitypes.DiagnosisKind = "run"

// RunCause is the likely cause of a run of cmd in a release with cfg
// that exited with code after printing output, or "" when no rule
// matched: the cause line of a failed run or job (ADR 0071, phase 3).
// That it exited is not a cause, so exited never is one here.
func RunCause(cmd string, cfg relconfig.Config, code int, output string) string {
	cfg.Cmd = cmd
	in := Input{Kind: kindRun, Config: cfg, Container: Tail(output, ContainerLines),
		Exit: &apitypes.DiagnosisExit{ExitCode: &code, MemoryLimitMB: cfg.MemoryMB}}
	if res := diagnose(&in); res.cause.Rule != "" {
		return res.cause.Summary
	}
	return ""
}

var rules = []rule{
	{"server_offline", ruleServerOffline},
	{"phase_timeout", rulePhaseTimeout},
	{"push_failed", rulePushFailed},
	{"build_failed", ruleBuildFailed},
	{"pull_failed", rulePullFailed},
	{"pre_deploy_failed", rulePreDeployFailed},
	{"oom_killed", ruleOOMKilled},
	{"process_limit", ruleProcessLimit},
	{"missing_binary", ruleMissingBinary},
	{"wrong_arch", ruleWrongArch},
	{"missing_variable", ruleMissingVariable},
	{"port_mismatch", rulePortMismatch},
	{"loopback_only", ruleLoopbackOnly},
	{"health_path", ruleHealthPath},
	{"not_listening", ruleNotListening},
	{"exited", ruleExited},
}

func diagnose(in *Input) result {
	var out result
	found := false
	for _, r := range rules {
		v := r.check(in)
		if v.skip {
			continue
		}
		out.checked = append(out.checked, apitypes.DiagnosisCheck{Rule: r.id, Matched: v.matched, Why: v.why})
		if !v.matched {
			continue
		}
		if found {
			out.also = append(out.also, r.id)
			continue
		}
		found = true
		out.cause = apitypes.DiagnosisCause{Rule: r.id, Summary: v.summary, Detail: v.detail, Fix: v.fix}
		out.matched = v.lines
		if r.id == "server_offline" {
			break
		}
	}
	if !found {
		out.cause = apitypes.DiagnosisCause{Summary: "No rule matched", Detail: in.Err}
	}
	return out
}

func (in *Input) flags() string { return fmt.Sprintf("-s %s -e %s", in.Service, in.Environment) }

// InHealthCheck reports whether the deploy failed its health check, so its
// error parses as one (node.ParseHealthFailure).
func (in *Input) InHealthCheck() bool {
	return in.Step == apitypes.ReleaseHealthChecking && in.Code == apitypes.CodeHealthCheckFailed
}

func (in *Input) running() bool {
	return in.Kind == apitypes.DiagnosisCrashLoop || in.Kind == apitypes.DiagnosisUnhealthy
}

func (in *Input) checksHealth() bool {
	return in.InHealthCheck() || in.Kind == apitypes.DiagnosisUnhealthy
}

func (in *Input) exitCode() int {
	switch {
	case in.Health.Kind == node.HealthFailExited || in.Health.Kind == node.HealthFailKilled:
		return in.Health.ExitCode
	case (in.Kind == apitypes.DiagnosisCrashLoop || in.Kind == kindRun) && in.Exit != nil && in.Exit.ExitCode != nil:
		return *in.Exit.ExitCode
	}
	return -1
}

func (in *Input) started() bool {
	return in.Step == apitypes.ReleaseStarting || in.InHealthCheck() || in.running() || in.Kind == kindRun
}

func ruleServerOffline(in *Input) verdict {
	if in.running() || in.Kind == kindRun {
		return verdict{skip: true}
	}
	if !in.Offline {
		return verdict{why: "the server stayed online"}
	}
	return verdict{matched: true, why: "the server's link dropped",
		summary: fmt.Sprintf("The server went offline during %s; the previous release kept serving", strings.ReplaceAll(string(in.Step), "_", " "))}
}

// RegistryStorageSays precedes, in a failed push's error, why the platform
// registry's storage didn't take it (ADR 0084).
const RegistryStorageSays = "the registry's storage: "

func rulePushFailed(in *Input) verdict {
	if in.Step != apitypes.ReleaseBuilding || in.Pulled {
		return verdict{skip: true}
	}
	if in.Code != apitypes.CodeBuildFailed || !pushFailed(in.Err) {
		return verdict{why: "no push to the registry failed"}
	}
	v := verdict{matched: true, why: "the image built; storing it in the platform registry failed", detail: in.Err,
		summary: "The image built, but the platform registry didn't take it; deploy again, and if it keeps failing an operator checks `dock registry` and the registry's storage"}
	if e := strings.ToLower(in.Err); strings.Contains(e, "timeout") || strings.Contains(e, "deadline exceeded") {
		v.summary = "The image built, but the platform registry didn't answer in time; deploy again, and if it keeps failing an operator checks `dock registry` and the registry's storage"
	}
	if strings.Contains(in.Err, "build failed: pull ") {
		v.why = "the image built and was pushed; pulling it back from the platform registry failed"
		v.summary = "The image built and was pushed, but this server couldn't pull it back from the platform registry; deploy again, and if it keeps failing an operator checks `dock registry` and the registry's storage"
	}
	if _, why, ok := strings.Cut(in.Err, RegistryStorageSays); ok {
		// The gateway knew why (ADR 0084): say that instead.
		v.summary = "The image built, but the platform registry didn't take it: " + strings.TrimSuffix(why, ")")
	}
	return v
}

func pushFailed(err string) bool {
	_, rest, ok := strings.Cut(err, "build failed: push ")
	if !ok {
		_, rest, ok = strings.Cut(err, "build failed: pull ")
	}
	return ok && strings.Contains(rest, ": ")
}

func ruleBuildFailed(in *Input) verdict {
	if in.Step != apitypes.ReleaseBuilding || in.Pulled {
		return verdict{skip: true}
	}
	if in.Code != apitypes.CodeBuildFailed {
		return verdict{why: "the build passed"}
	}
	if pushFailed(in.Err) {
		return verdict{why: "every build step passed"}
	}
	v := verdict{matched: true, why: "the build failed", summary: "The build failed"}
	if line, ok := firstBuildError(in.Build); ok {
		v.summary = "The build failed at a step of its Dockerfile or build plan"
		v.detail = line
	}
	return v
}

func firstBuildError(lines []string) (string, bool) {
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "ERROR") || strings.HasPrefix(t, "error:") || strings.Contains(t, " ERROR: ") || strings.Contains(t, "failed to solve") {
			return t, true
		}
	}
	return "", false
}

func rulePhaseTimeout(in *Input) verdict {
	s := in.Stalled
	if s == nil {
		return verdict{why: "every step ended in time"}
	}
	said := s.String()
	return verdict{matched: true, why: "it ran out of time",
		summary: strings.ToUpper(said[:1]) + said[1:] + "; deploy again",
		detail:  s.Hint}
}

// humanDuration is "10 minutes", "1 hour", "45s".
func humanDuration(d time.Duration) string {
	unit, n := "", 0
	switch {
	case d >= time.Hour && d%time.Hour == 0:
		unit, n = "hour", int(d/time.Hour)
	case d >= time.Minute && d%time.Minute == 0:
		unit, n = "minute", int(d/time.Minute)
	case d < time.Second:
		return d.String()
	default:
		return d.Round(time.Second).String()
	}
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

func rulePullFailed(in *Input) verdict {
	if in.Step != apitypes.ReleaseBuilding || !in.Pulled {
		return verdict{skip: true}
	}
	if in.Code != apitypes.CodeBuildFailed {
		return verdict{why: "the image was pulled"}
	}
	e := strings.ToLower(in.Err)
	switch {
	case PullRefused(e):
		return verdict{matched: true, why: "the registry refused access",
			summary: "The image's registry refused access; add or fix its registry credentials",
			fix:     &apitypes.DiagnosisFix{Setting: "image", CLI: "dock registry login HOST --username NAME"}}
	case strings.Contains(e, "manifest unknown") || strings.Contains(e, "not found") || strings.Contains(e, "no such"):
		return verdict{matched: true, why: "the registry has no such image",
			summary: "The image or its tag doesn't exist in the registry",
			fix:     &apitypes.DiagnosisFix{Setting: "image", CLI: "dock service update --image REF " + in.flags()}}
	}
	return verdict{why: "the pull failed for another reason"}
}

// PullRefused reports whether msg, a pull's error, is the registry refusing
// access.
func PullRefused(msg string) bool {
	msg = strings.ToLower(msg)
	for _, s := range []string{"unauthorized", "denied", "authentication required", "forbidden", "no basic auth credentials"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

func rulePreDeployFailed(in *Input) verdict {
	if in.PreDeploy == nil {
		return verdict{skip: true}
	}
	p := in.PreDeploy
	switch {
	case p.TimedOut:
		return verdict{matched: true, why: "it timed out",
			summary: fmt.Sprintf("The pre-deploy command ran out of time (%s); what it changed is not rolled back", humanMS(p.DurationMS)),
			fix:     &apitypes.DiagnosisFix{Setting: "pre_deploy_command", CLI: "dock service update --pre-deploy-timeout 30m " + in.flags()}}
	case p.ExitCode == nil:
		return verdict{matched: true, why: "it couldn't run", summary: "The pre-deploy command couldn't run",
			fix: &apitypes.DiagnosisFix{Setting: "pre_deploy_command"}}
	case *p.ExitCode != 0:
		v := verdict{matched: true, why: fmt.Sprintf("exit %d", *p.ExitCode),
			summary: fmt.Sprintf("The pre-deploy command exited with code %d; what it changed before is not rolled back", *p.ExitCode),
			fix:     &apitypes.DiagnosisFix{Setting: "pre_deploy_command"}}
		if line, ok := firstErrorLine(p.Tail); ok {
			v.detail = line
		}
		return v
	}
	return verdict{why: "exit 0"}
}

func ruleOOMKilled(in *Input) verdict {
	if !in.started() {
		return verdict{skip: true}
	}
	limit := in.Config.MemoryMB
	if in.Health.LimitMB > 0 {
		limit = in.Health.LimitMB
	}
	fix := &apitypes.DiagnosisFix{Setting: "memory", Suggested: strconv.Itoa(max(limit*2, 256)),
		CLI: fmt.Sprintf("dock service update --memory %d %s", max(limit*2, 256), in.flags())}
	oom := in.Health.Kind == node.HealthFailOOM || in.Exit != nil && in.Exit.OOMKilled
	switch {
	case oom && limit > 0:
		return verdict{matched: true, why: "the kernel's OOM kill", fix: fix,
			summary: fmt.Sprintf("Killed for using more than its %d MB memory limit", limit)}
	case oom:
		return verdict{matched: true, why: "the kernel's OOM kill", fix: fix, summary: "Killed for running out of memory"}
	case in.Health.Kind == node.HealthFailKilled || (in.Kind == apitypes.DiagnosisCrashLoop || in.Kind == kindRun) && in.exitCode() == 137 && limit > 0:
		return verdict{matched: true, why: "exit 137 with a memory limit", fix: fix,
			summary: fmt.Sprintf("Killed (exit code 137), most likely for using more than its %d MB memory limit", limit)}
	}
	return verdict{why: "no OOM kill"}
}

var processLimitWords = []string{
	"fork: Resource temporarily unavailable",
	"fork: retry: Resource temporarily unavailable",
	"can't fork",
	"Cannot fork",
	"pthread_create failed",
	"unable to create native thread",
	"failed to create new OS thread",
	"newosproc",
	"can't start new thread",
	"can't create Thread",
	"uv_thread_create",
}

func ruleProcessLimit(in *Input) verdict {
	if !in.started() {
		return verdict{skip: true}
	}
	if in.exitCode() <= 0 {
		return verdict{why: "it didn't exit with an error"}
	}

	idx := matchLines(in.Container, func(l string) bool {
		return (strings.Contains(l, "ork") || strings.Contains(l, "hread") || strings.Contains(l, "newosproc")) && anyOf(l, processLimitWords)
	})
	if len(idx) == 0 {
		return verdict{why: "no refused fork or thread in the output"}
	}
	return verdict{matched: true, why: "the output says a process or thread couldn't start", lines: idx,
		summary: "Couldn't start a new process or thread: most likely at the server's limit of processes per container (4096 unless set)",
		detail:  lineAt(in.Container, idx) + ". If it needs more, raise `[defaults] pids_limit` in the server's config, restart the daemon there, then `dock restart " + in.flags() + "`"}
}

var notFoundLine = regexp.MustCompile(`executable file not found|: not found$|: command not found|no such file or directory`)

var missingProgram = regexp.MustCompile(`([^\s:"]+): (?:command )?not found$|exec: "([^"]+)": executable file not found`)

func missingProgramIn(line string) string {
	m := missingProgram.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return ""
	}
	return m[1] + m[2]
}

func ruleMissingBinary(in *Input) verdict {
	if !in.started() {
		return verdict{skip: true}
	}
	exit127 := in.exitCode() == 127
	errLine := in.Step == apitypes.ReleaseStarting && strings.Contains(in.Err, "executable file not found")
	if !exit127 && !errLine {
		if code := in.exitCode(); code >= 0 {
			return verdict{why: fmt.Sprintf("exit %d, not 127", code)}
		}
		return verdict{why: "no exit 127"}
	}
	idx := matchLines(in.Container, func(l string) bool {
		return (strings.Contains(l, "not found") || strings.Contains(l, "no such")) && notFoundLine.MatchString(l)
	})
	program := missingProgramIn(lineAt(in.Container, idx))
	if program == "" {
		program = missingProgramIn(in.Err)
	}
	if program == "" {
		program = firstWord(in.Config.Cmd)
	}
	what := "The start command"
	switch {
	case program == "":
	case in.Kind == kindRun:
		what = fmt.Sprintf("The command's program (%s)", program)
	default:
		what = fmt.Sprintf("The start command's program (%s)", program)
	}
	return verdict{matched: true, why: "exit 127, command not found", lines: idx,
		summary: what + " isn't in the image",
		detail:  lineAt(in.Container, idx),
		fix:     &apitypes.DiagnosisFix{Setting: "start_command", CLI: "dock service update --start-command CMD " + in.flags()}}
}

func ruleWrongArch(in *Input) verdict {
	if !in.started() {
		return verdict{skip: true}
	}
	idx := matchLines(in.Container, func(l string) bool { return strings.Contains(l, "exec format error") })
	if len(idx) == 0 && !strings.Contains(in.Err, "exec format error") {
		return verdict{why: "no exec format error"}
	}
	return verdict{matched: true, why: "exec format error", lines: idx,
		summary: "The image was built for another CPU architecture than the server's",
		fix:     &apitypes.DiagnosisFix{Setting: "image"}}
}

var (
	varCue = regexp.MustCompile(`(?i)\b(not set|missing|required|undefined|must be set|is not defined|keyerror)\b`)

	varCueWords = []string{"set", "issing", "equired", "ndefined", "efined", "eyError"}

	varName = regexp.MustCompile(`\b[A-Z][A-Z0-9]*_[A-Z0-9_]*[A-Z0-9]\b`)
)

func ruleMissingVariable(in *Input) verdict {
	if !in.InHealthCheck() && in.PreDeploy == nil && in.Kind != apitypes.DiagnosisCrashLoop && in.Kind != kindRun {
		return verdict{skip: true}
	}
	lines, fromPre := in.Container, false
	if in.PreDeploy != nil && in.PreDeploy.ExitCode != nil && *in.PreDeploy.ExitCode != 0 {
		lines, fromPre = texts(in.PreDeploy.Tail), true
	}
	for i, l := range slices.Backward(lines) {
		if !anyOf(l, varCueWords) || !varCue.MatchString(l) {
			continue
		}
		for _, name := range varName.FindAllString(l, -1) {
			if _, set := in.Config.Env[name]; set || strings.HasPrefix(name, "DOCK_") || strings.HasPrefix(name, "ERR_") {
				continue
			}
			summary := name + " isn't set"
			if in.Last != nil {
				if _, had := in.Last.Env[name]; had {
					summary += " (removed since the last good release)"
				}
			}
			v := verdict{matched: true, why: name + " is named as missing and not set", summary: summary, detail: l,
				fix: &apitypes.DiagnosisFix{Setting: "variables", Suggested: name, CLI: fmt.Sprintf("dock env set %s=... %s", name, in.flags())}}
			if !fromPre {
				v.lines = []int{i}
			}
			return v
		}
	}
	return verdict{why: "no unset variable named in the output"}
}

var listenLine = regexp.MustCompile(`(?i)\b(?:listen|listening|running|started|serving|bound|server)\b.{0,60}?(?:(?:https?://)?(\[[0-9a-f:]*\]|[0-9a-z][0-9a-z.\-]*)?:(\d{2,5})\b|\bport\s*:?\s*(\d{2,5})\b)`)

var listenWords = []string{"isten", "unning", "tarted", "erving", "ound", "erver"}

func (in *Input) listening() (host string, port int, at int) {
	if in.listen == nil {
		h, p, i := lastListen(in.Container)
		in.listen = &listenAt{h, p, i}
	}
	return in.listen.host, in.listen.port, in.listen.at
}

type listenAt struct {
	host     string
	port, at int
}

func lastListen(lines []string) (host string, port int, at int) {
	for i, line := range slices.Backward(lines) {
		if !anyOf(line, listenWords) {
			continue
		}
		m := listenLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		p := m[2]
		if p == "" {
			p = m[3]
		}
		n, err := strconv.Atoi(p)
		if err != nil || n == 0 || n > 65535 {
			continue
		}
		return strings.ToLower(m[1]), n, i
	}
	return "", 0, -1
}

// Port is the port the failed check asked, or 0 for none.
func (in *Input) Port() int {
	if in.Kind == apitypes.DiagnosisUnhealthy && in.Config.HealthPort == 0 {
		return in.Config.Port
	}
	if in.Config.Published {
		return in.Config.Port
	}
	return in.Config.HealthPort
}

func (in *Input) unreachable() bool {
	return in.Health.Kind == node.HealthFailNotListening || in.Health.Kind == node.HealthFailNoAnswer
}

func (in *Input) reachedWhy() string {
	switch in.Health.Kind {
	case node.HealthFailExited:
		return "it exited before the port could answer"
	case node.HealthFailKilled, node.HealthFailOOM:
		return "it was killed before the port could answer"
	default:
		return "the port answered"
	}
}

func rulePortMismatch(in *Input) verdict {
	if !in.checksHealth() || in.Port() == 0 {
		return verdict{skip: true}
	}
	if !in.unreachable() {
		return verdict{why: in.reachedWhy()}
	}
	_, port, at := in.listening()
	switch {
	case at < 0:
		return verdict{why: "the output names no port"}
	case port == in.Port():
		return verdict{why: fmt.Sprintf("the app listens on :%d too", port)}
	}
	return verdict{matched: true, why: fmt.Sprintf("checked :%d, the app listens on :%d", in.Port(), port), lines: []int{at},
		summary: fmt.Sprintf("The app listens on :%d, Dock checks :%d", port, in.Port()),
		detail:  in.Container[at],
		fix:     &apitypes.DiagnosisFix{Setting: "port", Suggested: strconv.Itoa(port), CLI: fmt.Sprintf("dock service update --port %d %s", port, in.flags())}}
}

func ruleLoopbackOnly(in *Input) verdict {
	if !in.checksHealth() || in.Port() == 0 {
		return verdict{skip: true}
	}
	if !in.unreachable() {
		return verdict{why: in.reachedWhy()}
	}
	host, port, at := in.listening()
	if at < 0 || port != in.Port() {
		return verdict{why: "the output names no loopback address on the port"}
	}
	if host != "127.0.0.1" && host != "localhost" && host != "[::1]" {
		return verdict{why: "the app listens on all addresses"}
	}
	return verdict{matched: true, why: "the app listens on " + host, lines: []int{at},
		summary: fmt.Sprintf("The app listens only on %s inside its container; make it listen on 0.0.0.0:%d", host, port),
		detail:  in.Container[at]}
}

func ruleHealthPath(in *Input) verdict {
	if !in.checksHealth() || in.Config.HealthCheckPath == "" {
		return verdict{skip: true}
	}
	if in.Health.Kind != node.HealthFailStatus {
		return verdict{why: "no HTTP answer to judge"}
	}
	path := in.Config.HealthCheckPath
	fix := &apitypes.DiagnosisFix{Setting: "health_check_path", CLI: "dock service update --health-check-path PATH " + in.flags()}
	switch s := in.Health.Status; {
	case s == 404:
		return verdict{matched: true, why: "it answered 404", fix: fix,
			summary: fmt.Sprintf("GET %s answered 404: the app has no such path", path)}
	case s >= 500:

		v := verdict{matched: true, why: fmt.Sprintf("it answered %d", s),
			summary: fmt.Sprintf("GET %s answered %d: the app failed to serve it", path, s)}
		if line, ok := firstErrorLine(Lines(in.Container)); ok {
			v.detail = line
		}
		return v
	default:
		return verdict{matched: true, why: fmt.Sprintf("it answered %d", s), fix: fix,
			summary: fmt.Sprintf("GET %s answered %d, not 2xx or 3xx", path, s)}
	}
}

func ruleNotListening(in *Input) verdict {
	if !in.checksHealth() || in.Port() == 0 {
		return verdict{skip: true}
	}
	timeout := in.Config.HealthCheckTimeout
	switch in.Health.Kind {
	case node.HealthFailNotListening:
		summary := fmt.Sprintf("Nothing answered on :%d within %ds", in.Port(), timeout)
		if in.running() {
			summary = fmt.Sprintf("The app stopped answering on :%d", in.Port())
		}
		return verdict{matched: true, why: fmt.Sprintf("nothing accepted connections on :%d", in.Port()),
			summary: summary,
			fix:     &apitypes.DiagnosisFix{Setting: "port", CLI: "dock service update --port PORT " + in.flags()}}
	case node.HealthFailNoAnswer:
		summary := fmt.Sprintf("The app accepted connections on :%d but didn't answer within %ds", in.Port(), timeout)
		if in.running() {
			summary = fmt.Sprintf("The app accepts connections on :%d but stopped answering: it may hang", in.Port())
		}
		return verdict{matched: true, why: "connected, no answer",
			summary: summary,
			fix:     &apitypes.DiagnosisFix{Setting: "health_check_timeout", CLI: "dock service update --health-check-timeout 120s " + in.flags()}}
	default:
		return verdict{why: in.reachedWhy()}
	}
}

func ruleExited(in *Input) verdict {
	if !in.InHealthCheck() && in.Kind != apitypes.DiagnosisCrashLoop {
		return verdict{skip: true}
	}
	code := in.exitCode()
	if code < 0 || in.Health.Kind == node.HealthFailKilled || in.Health.Kind == node.HealthFailOOM || in.Exit != nil && in.Exit.OOMKilled {
		return verdict{why: "it kept running"}
	}
	v := verdict{matched: true, why: fmt.Sprintf("exit %d", code),
		summary: fmt.Sprintf("The app exited with code %d while starting", code)}
	if in.Kind == apitypes.DiagnosisCrashLoop {
		v.summary = fmt.Sprintf("The app keeps exiting with code %d", code)
	}
	if i := lastErrorIndex(in.Container); i >= 0 {
		v.detail, v.lines = in.Container[i], []int{i}
	}
	return v
}

func anyOf(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func matchLines(lines []string, ok func(string) bool) []int {
	var out []int
	for i, l := range lines {
		if ok(l) {
			out = append(out, i)
		}
	}
	return out
}

func lineAt(lines []string, idx []int) string {
	if len(idx) == 0 {
		return ""
	}
	return lines[idx[0]]
}

func firstErrorLine(lines []apitypes.DiagnosisLine) (string, bool) {
	for _, l := range lines {
		if errparse.LineLevel(l.Text) == errparse.LevelError {
			return l.Text, true
		}
	}
	return "", false
}

func lastErrorIndex(lines []string) int {
	for i, line := range slices.Backward(lines) {
		if errparse.LineLevel(line) == errparse.LevelError {
			return i
		}
	}
	return -1
}

func texts(lines []apitypes.DiagnosisLine) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.Text
	}
	return out
}

func firstWord(cmd string) string {
	if f := strings.Fields(cmd); len(f) > 0 {
		return f[0]
	}
	return cmd
}

func humanMS(ms int64) string {
	switch {
	case ms < 1000:
		return fmt.Sprintf("%dms", ms)
	case ms < 60_000:
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dm%02ds", ms/60_000, ms/1000%60)
}
