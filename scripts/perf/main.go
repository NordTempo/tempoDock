// Command perf checks Tempo Dock against its performance budgets and prints
// a table: binary size, CLI start-up, daemon idle memory and CPU (also with
// SSE clients connected), API read latency on a seeded daemon, UI bundle
// sizes, and Go benchmarks compared with a checked-in baseline; and the same
// for Dock Analytics' store (analytics.go) and the trace store (traces.go).
// It exits non-zero when anything is over budget.
//
// Run it through make, which builds the UIs and binaries first:
//
//	make perf            # check everything
//	make perf-baseline   # re-record scripts/perf/baseline.json
//
// Budgets and how to read the results are in docs/performance.md.
package main

import (
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const measuredProcs = "GOMAXPROCS=4"

const (
	cliBudget = 20 * time.Millisecond

	idleAnonBudget      = 27 << 20
	sseClientAnonBudget = 150 << 10
	idleTicksBudget     = 2

	idleWakeupsBudget      = 0.2
	sseClientWakeupsBudget = 0.2
	apiP95Budget           = 20 * time.Millisecond
	initialJSBudget        = 200 << 10
	cssBudget              = 30 << 10
	fontsBudget            = 150 << 10

	initialFontsBudget = 100 << 10

	binaryGrowthLimit = 0.034
)

type options struct {
	dock, dist, baseline string
	checks               []string
	idle                 time.Duration
	sseClients           int
	benchTime            string
	benchCount           int
	benchPart            string
	nsTol, allocsTol     float64
	update               bool

	rerecord string

	baseRev string

	markdown string

	// analytics is the analytics store's binary (ADR 0037).
	analytics string

	speed float64

	softTiming bool

	gate *gate
}

func main() {
	var o options
	checks := "binary,cli,daemon,served-ui,ui,bench,analytics,traces"
	flag.StringVar(&o.dock, "dock", "bin/dock", "dock binary to measure (built with the UI embedded)")
	flag.StringVar(&o.dist, "dist", "web/dist", "built UI")
	flag.StringVar(&o.analytics, "analytics", "bin/dock-analytics", "dock-analytics binary to measure (make build-analytics)")
	flag.StringVar(&o.baseline, "baseline", "scripts/perf/baseline.json", "baseline for binary sizes and benchmarks")
	flag.StringVar(&checks, "checks", checks, "comma-separated checks to run: binary, cli, daemon (idle and API latency), served-ui (the UI as the daemon serves it), ui, bench, analytics, traces")

	skip := flag.String("skip", "", "comma-separated checks to leave out of -checks")
	flag.DurationVar(&o.idle, "idle", 30*time.Second, "length of each idle measurement window")
	flag.IntVar(&o.sseClients, "sse", 20, "SSE clients connected during the second idle window")
	flag.StringVar(&o.benchTime, "benchtime", "200ms", "go test -benchtime")
	flag.IntVar(&o.benchCount, "count", 5, "go test -count; the fastest run's ns/op and the median allocs/op are compared")
	flag.StringVar(&o.benchPart, "bench-part", "", "check only these benchmarks: core (internal/core's) or rest (all the others)")
	flag.Float64Var(&o.nsTol, "ns-tolerance", 0.30, "allowed ns/op regression (fraction), after normalizing for machine speed")
	flag.Float64Var(&o.allocsTol, "allocs-tolerance", 0.03, "allowed allocs/op regression (fraction, plus 2 allocs); allocations barely vary, so this fails CI too")
	flag.BoolVar(&o.softTiming, "soft-timing", false, "report timing budgets as warnings (shared CI runners)")
	flag.StringVar(&o.markdown, "markdown", "", "also write the results as Markdown to this file (CI's job summary and PR comment)")
	flag.BoolVar(&o.update, "update-baseline", false, "record binary size and benchmarks into -baseline instead of checking")
	flag.StringVar(&o.rerecord, "rerecord", "", "with -update-baseline: re-record only the benchmarks this go test -bench pattern matches, timed in the baseline's machine units; nothing else changes")
	flag.StringVar(&o.baseRev, "base-rev", "origin/main", "git revision whose -baseline the budgets are compared with, to show raises, and benchmarks over their timing budget are timed at; \"recorded\" times each at the commit its baseline time is from; empty for none")
	flag.Parse()
	o.checks = slices.DeleteFunc(strings.Split(checks, ","), func(c string) bool {
		return slices.Contains(strings.Split(*skip, ","), c)
	})

	if !slices.Contains([]string{"", "core", "rest"}, o.benchPart) || (o.update && o.benchPart != "") {
		fmt.Fprintln(os.Stderr, "perf: -bench-part is core or rest, and not for -update-baseline")
		os.Exit(2)
	}
	if o.update {
		if err := updateBaseline(o); err != nil {
			fmt.Fprintln(os.Stderr, "perf:", err)
			os.Exit(1)
		}
		return
	}

	base, err := loadBaseline(o.baseline)
	if err != nil {
		fmt.Fprintln(os.Stderr, "perf:", err)
		os.Exit(1)
	}
	o.speed = 1
	timesAPI := slices.Contains(o.checks, "daemon") || slices.Contains(o.checks, "analytics") || slices.Contains(o.checks, "traces")
	if timesAPI && base.CalibrationNs > 0 {
		o.speed = max(1, min(calibrate(), calibrate(), calibrate())/base.CalibrationNs)
	}
	t := &table{waivers: base.Waivers, softTiming: o.softTiming}
	runChecks(o, t)
	addBudgetChanges(o, base, t)
	t.print(os.Stdout)
	if o.markdown != "" {
		if err := writeMarkdown(o.markdown, t); err != nil {
			fmt.Fprintln(os.Stderr, "perf:", err)
			os.Exit(1)
		}
	}
	if t.failed() {
		fmt.Println("\nOver budget. See docs/performance.md; if a change is intended, run `make perf-baseline` and commit scripts/perf/baseline.json.")
		os.Exit(1)
	}
}

var (
	checkFuncs = map[string]func(options, *table) error{
		"binary": checkBinary, "cli": checkCLI, "daemon": checkDaemon, "served-ui": checkServedUI, "ui": checkUI, "bench": checkBench,
		"analytics": checkAnalytics, "traces": checkTraces,
	}
	stages = [][][]string{
		{{"binary", "cli"}},
		{{"daemon", "served-ui", "ui"}, {"analytics", "traces"}},
		{{"bench"}},
	}
)

func runChecks(o options, t *table) {
	for _, stage := range stages {
		var groups [][]string
		for _, g := range stage {
			if g = slices.DeleteFunc(slices.Clone(g), func(c string) bool { return !slices.Contains(o.checks, c) }); len(g) > 0 {
				groups = append(groups, g)
			}
		}
		so := o
		if len(groups) > 1 {
			so.gate = &gate{}
		}
		tables := make([]*table, len(groups))
		var wg sync.WaitGroup
		for i, g := range groups {
			tables[i] = &table{waivers: t.waivers, softTiming: t.softTiming}
			wg.Go(func() {
				so.gate.enter()
				defer so.gate.leave()
				for _, name := range g {
					fmt.Fprintf(os.Stderr, "perf: %s...\n", name)
					if err := checkFuncs[name](so, tables[i]); err != nil {
						tables[i].add(name, "error (below)", "", fail)
						tables[i].errs = append(tables[i].errs, fmt.Errorf("%s: %w", name, err))
					}
				}
			})
		}
		wg.Wait()
		for _, gt := range tables {
			t.rows, t.errs = append(t.rows, gt.rows...), append(t.errs, gt.errs...)
		}
	}
}

type gate struct{ mu sync.Mutex }

func (g *gate) enter() {
	if g != nil {
		g.mu.Lock()
	}
}

func (g *gate) leave() {
	if g != nil {
		g.mu.Unlock()
	}
}

func (g *gate) apart(f func() error) error {
	if g != nil {
		g.mu.Unlock()
		defer g.mu.Lock()
	}
	return f()
}

func (g *gate) pause(d time.Duration) {
	_ = g.apart(func() error { time.Sleep(d); return nil })
}

type result string

const (
	ok   result = "ok"
	fail result = "FAIL"
	info result = "info"
	warn result = "warn"

	waived result = "waived"

	skipped result = "skipped"
)

type row struct {
	check, measured, budget string
	result                  result
}

type table struct {
	rows []row
	errs []error

	waivers    map[string]string
	softTiming bool
}

func (t *table) add(check, measured, budget string, r result) {
	t.rows = append(t.rows, row{check, measured, budget, r})
}

func (t *table) withinTiming(check, measured, budget string, pass bool) {
	if !pass && t.softTiming {
		if _, isWaived := t.waivers[check]; !isWaived {
			t.add(check, measured, budget, warn)
			return
		}
	}
	t.within(check, measured, budget, pass)
}

func (t *table) within(check, measured, budget string, pass bool) {
	_, isWaived := t.waivers[check]
	switch {
	case pass && isWaived:
		t.add(check, measured, budget, "ok, drop its waiver")
	case pass:
		t.add(check, measured, budget, ok)
	case isWaived:
		t.add(check, measured, budget, waived)
	default:
		t.add(check, measured, budget, fail)
	}
}

func (t *table) failed() bool {
	return slices.ContainsFunc(t.rows, func(r row) bool { return r.result == fail })
}

func (t *table) print(w *os.File) {
	widths := [3]int{len("Check"), len("Measured"), len("Budget")}
	for _, r := range t.rows {
		widths[0] = max(widths[0], len(r.check))
		widths[1] = max(widths[1], len(r.measured))
		widths[2] = max(widths[2], len(r.budget))
	}
	line := func(a, b, c, d string) {
		_, _ = fmt.Fprintf(w, "%-*s  %-*s  %-*s  %s\n", widths[0], a, widths[1], b, widths[2], c, d)
	}
	_, _ = fmt.Fprintln(w)
	line("Check", "Measured", "Budget", "Result")
	line(strings.Repeat("-", widths[0]), strings.Repeat("-", widths[1]), strings.Repeat("-", widths[2]), "------")
	for _, r := range t.rows {
		line(r.check, r.measured, r.budget, string(r.result))
	}
	for _, r := range t.rows {
		if r.result == waived {
			_, _ = fmt.Fprintf(w, "\nwaived: %s: %s\n", r.check, t.waivers[r.check])
		}
	}
	for _, err := range t.errs {
		_, _ = fmt.Fprintf(w, "\nerror: %v\n", err)
	}
}

func kb(n int64) string { return fmt.Sprintf("%.1f KB", float64(n)/1024) }
func mb(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/(1<<20)) }
func ms(d time.Duration) string {
	return fmt.Sprintf("%.2f ms", float64(d)/float64(time.Millisecond))
}

func checkBinary(o options, t *table) error {
	st, err := os.Stat(o.dock)
	if err != nil {
		return fmt.Errorf("%w (run `make build` first)", err)
	}
	b, err := loadBaseline(o.baseline)
	if err != nil {
		return err
	}
	if b.BinaryBytes == 0 {
		t.add("binary size", mb(st.Size()), "no baseline", warn)
		return nil
	}
	growth := float64(st.Size())/float64(b.BinaryBytes) - 1
	limit := int64(float64(b.BinaryBytes) * (1 + binaryGrowthLimit))
	t.within("binary size", fmt.Sprintf("%s (%+.1f%% vs baseline)", mb(st.Size()), growth*100),
		fmt.Sprintf("≤ %s (baseline +%.1f%%)", mb(limit), binaryGrowthLimit*100), st.Size() <= limit)
	return nil
}
