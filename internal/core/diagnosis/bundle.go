package diagnosis

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/redact"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

const maxBytes = 48 << 10

// Fill puts the likely cause, every rule checked and the lines the rules
// read into b.
func (in *Input) Fill(b *apitypes.Diagnosis) {
	res := diagnose(in)
	b.Cause, b.AlsoMatched, b.Checked = res.cause, append(b.AlsoMatched, res.also...), append(b.Checked, res.checked...)
	for i, l := range in.Container {
		b.ContainerTail = append(b.ContainerTail, apitypes.DiagnosisLine{Text: l, Matched: slices.Contains(res.matched, i)})
	}
	for _, l := range in.Build {
		b.BuildTail = append(b.BuildTail, apitypes.DiagnosisLine{Text: l})
	}
}

// HealthOf is the health check that cfg asked for and f says failed.
func HealthOf(cfg relconfig.Config, f node.HealthFailure) *apitypes.DiagnosisHealth {
	h := &apitypes.DiagnosisHealth{TimeoutSeconds: cfg.HealthCheckTimeout, Result: string(f.Kind), Status: f.Status}
	switch {
	case cfg.HealthCheckPath != "" && cfg.Published:
		h.Kind, h.Path, h.Port = "http", cfg.HealthCheckPath, cfg.Port
	case cfg.Published:
		h.Kind, h.Port = "tcp", cfg.Port
	case cfg.HealthPort != 0:
		h.Kind, h.Port = "tcp", cfg.HealthPort
	default:
		h.Kind = "running"
	}
	return h
}

// Changes is what differs in to from the last good release: image,
// variables by name (never their values) and settings. commit is to's.
func Changes(from store.Release, fromCfg relconfig.Config, to store.Release, toCfg relconfig.Config, commit *apitypes.Commit) *apitypes.DiagnosisChanges {
	out := &apitypes.DiagnosisChanges{
		Variables: apitypes.DiagnosisVariables{Added: []string{}, Removed: []string{}, Changed: []string{}},
		Settings:  []apitypes.DiagnosisSetting{},
	}
	if from.ImageID != to.ImageID || from.ImageRef != to.ImageRef {
		out.Image = &apitypes.DiagnosisImage{From: imageName(from), To: imageName(to), Commit: commit}
	}
	for _, k := range slices.Sorted(maps.Keys(toCfg.Env)) {
		old, had := fromCfg.Env[k]
		switch {
		case !had:
			out.Variables.Added = append(out.Variables.Added, k)
		case old != toCfg.Env[k] && !platformVar(k):
			out.Variables.Changed = append(out.Variables.Changed, k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(fromCfg.Env)) {
		if _, has := toCfg.Env[k]; !has {
			out.Variables.Removed = append(out.Variables.Removed, k)
		}
	}
	set := func(name, a, b string) {
		if a != b {
			out.Settings = append(out.Settings, apitypes.DiagnosisSetting{Name: name, From: a, To: b})
		}
	}
	set("port", strconv.Itoa(fromCfg.Port), strconv.Itoa(toCfg.Port))
	set("start_command", cmp.Or(fromCfg.Cmd, "image default"), cmp.Or(toCfg.Cmd, "image default"))
	set("health_check_path", cmp.Or(fromCfg.HealthCheckPath, "TCP"), cmp.Or(toCfg.HealthCheckPath, "TCP"))
	set("health_check_timeout", fmt.Sprintf("%ds", fromCfg.HealthCheckTimeout), fmt.Sprintf("%ds", toCfg.HealthCheckTimeout))
	set("memory", fmt.Sprintf("%d MB", fromCfg.MemoryMB), fmt.Sprintf("%d MB", toCfg.MemoryMB))
	set("cpus", strconv.FormatFloat(fromCfg.CPUs, 'g', -1, 64), strconv.FormatFloat(toCfg.CPUs, 'g', -1, 64))
	set("pre_deploy_command", cmp.Or(fromCfg.PreDeploy, "none"), cmp.Or(toCfg.PreDeploy, "none"))
	set("volumes", mountsText(fromCfg.Mounts), mountsText(toCfg.Mounts))
	return out
}

func platformVar(k string) bool { return k == "PORT" || strings.HasPrefix(k, "DOCK_") }

func imageName(r store.Release) string {
	id := strings.TrimPrefix(r.ImageID, "sha256:")
	if len(id) > 12 {
		id = id[:12]
	}
	if id == "" {
		return r.ImageRef
	}
	return r.ImageRef + " (" + id + ")"
}

func mountsText(ms []relconfig.Mount) string {
	if len(ms) == 0 {
		return "none"
	}
	parts := make([]string, len(ms))
	for i, m := range ms {
		parts[i] = m.Volume + " at " + m.Path
	}
	return strings.Join(parts, ", ")
}

// Fit is b as stored, its longest tails cut (and b.Truncated set) until it
// fits.
func Fit(b *apitypes.Diagnosis) ([]byte, error) {
	for {
		body, err := json.Marshal(b)
		if err != nil || len(body) <= maxBytes {
			return body, err
		}
		b.Truncated = true
		switch {
		case len(b.ContainerTail) > 10:
			b.ContainerTail = b.ContainerTail[len(b.ContainerTail)/2:]
		case len(b.BuildTail) > 0:
			b.BuildTail = b.BuildTail[len(b.BuildTail)/2:]
		case b.PreDeploy != nil && len(b.PreDeploy.Tail) > 0:
			b.PreDeploy.Tail = b.PreDeploy.Tail[len(b.PreDeploy.Tail)/2:]
		case len(b.ContainerTail) > 0:
			b.ContainerTail = b.ContainerTail[1:]
		default:
			return body, nil
		}
	}
}

// Mask masks the secret values in what b quotes of the app's output; a nil
// red leaves it as written.
func Mask(b *apitypes.Diagnosis, red *redact.Redactor) {
	if red == nil {
		return
	}
	mask := func(s *string) { *s, _ = red.Line(*s) }
	lines := func(ls []apitypes.DiagnosisLine) {
		for i := range ls {
			mask(&ls[i].Text)
		}
	}
	mask(&b.Failure.Error)
	mask(&b.Cause.Detail)
	if b.Trace != nil {
		mask(&b.Trace.Name)
	}
	lines(b.ContainerTail)
	lines(b.BuildTail)
	if b.PreDeploy != nil {
		lines(b.PreDeploy.Tail)
	}
}
