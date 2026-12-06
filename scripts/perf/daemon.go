package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type daemon struct {
	cmd  *exec.Cmd
	dir  string
	base string

	token, cookie string
	http          *http.Client
}

func (d *daemon) authorize(req *http.Request) {
	if d.token != "" {
		req.Header.Set("Authorization", "Bearer "+d.token)
		return
	}
	if d.cookie != "" {
		req.Header.Set("Cookie", d.cookie)
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
}

func checkDaemon(o options, t *table) error {
	if runtime.GOOS != "linux" {
		t.add("daemon", "needs /proc (Linux)", "", warn)
		return nil
	}

	daemons := make([]*daemon, 0, idleStarts)
	defer func() {
		for _, d := range daemons {
			d.stop()
		}
	}()
	for range idleStarts {
		d, err := startDaemon(o.dock)
		if err != nil {
			return err
		}
		daemons = append(daemons, d)
		// Analytics on (ADR 0037): the store runs and every spool is
		// tailed, which must cost nothing while no events arrive.
		if err := d.call(http.MethodPut, "/analytics/server", map[string]string{"server": ""}, nil); err != nil {
			return fmt.Errorf("turn analytics on: %w", err)
		}
	}
	d := daemons[0]

	time.Sleep(10 * time.Second)
	if err := o.gate.apart(func() error {
		betweenTicks(o.idle)
		return d.idle(t, "daemon idle, analytics on", o.idle, dockIdle(0), daemons[1:]...)
	}); err != nil {
		return err
	}
	for _, other := range daemons[1:] {
		other.stop()
	}
	daemons = daemons[:1]

	ctx, cancel := context.WithCancel(context.Background())
	if err := d.connectSSE(ctx, o.sseClients); err != nil {
		cancel()
		return err
	}
	time.Sleep(time.Second)
	err := o.gate.apart(func() error {
		betweenTicks(o.idle)
		return d.idle(t, fmt.Sprintf("daemon idle, %d SSE clients", o.sseClients), o.idle, dockIdle(o.sseClients))
	})
	cancel()
	if err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "perf: seeding the daemon through the API...")
	start := time.Now()
	if err := d.seed(); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	fmt.Fprintf(os.Stderr, "perf: seeded in %s; waiting for cutover drains to finish\n", time.Since(start).Round(time.Millisecond))

	o.gate.pause(15 * time.Second)
	if err := d.latency(t, o.speed); err != nil {
		return err
	}
	if anon, err := d.anon(); err == nil {
		t.add("daemon memory after seeding and load", mb(anon)+" anon", "", info)
	}
	return nil
}

func checkServedUI(o options, t *table) error {
	if runtime.GOOS != "linux" {
		t.add("served UI", "needs /proc (Linux)", "", warn)
		return nil
	}
	d, err := startDaemon(o.dock)
	if err != nil {
		return err
	}
	defer d.stop()
	return d.servedUI(t)
}

func (d *daemon) servedUI(t *table) error {

	client := &http.Client{Transport: &http.Transport{DisableCompression: true}, Timeout: 10 * time.Second}
	get := func(path string) (http.Header, []byte, error) {
		req, _ := http.NewRequest(http.MethodGet, strings.TrimSuffix(d.base, "/api/v1")+path, nil)
		req.Header.Set("Accept-Encoding", "gzip, br")
		resp, err := client.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		return resp.Header, b, err
	}
	h, index, err := get("/")
	if err != nil {
		return err
	}
	if h.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(bytes.NewReader(index))
		if err != nil {
			return err
		}
		if index, err = io.ReadAll(zr); err != nil {
			return err
		}
	}
	var wire int64
	cacheable := true
	for _, re := range []*regexp.Regexp{entryRe, preloadRe} {
		for _, m := range re.FindAllSubmatch(index, -1) {
			h, body, err := get(string(m[1]))
			if err != nil {
				return err
			}
			wire += int64(len(body))
			cc := h.Get("Cache-Control")
			cacheable = cacheable && (strings.Contains(cc, "max-age") || h.Get("ETag") != "" || h.Get("Last-Modified") != "")
		}
	}
	if wire == 0 {
		t.add("UI initial JS as served", "no UI in the binary", "", warn)
		return nil
	}
	cache := "cacheable"
	if !cacheable {
		cache = "no cache headers: downloaded on every load"
	}
	t.within("UI initial JS as served", fmt.Sprintf("%s on the wire, %s", kb(wire), cache),
		"≤ "+kb(initialJSBudget)+", cacheable", wire <= initialJSBudget && cacheable)
	return nil
}

func freePorts(n int) ([]int, error) {
	ls := make([]net.Listener, 0, n)
	defer func() {
		for _, l := range ls {
			_ = l.Close()
		}
	}()
	ports := make([]int, 0, n)
	for range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		ls = append(ls, l)
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	return ports, nil
}

func startDaemon(bin string) (*daemon, error) {
	dir, err := os.MkdirTemp("", "dock-perf-daemon-")
	if err != nil {
		return nil, err
	}

	ports, err := freePorts(7)
	if err != nil {
		return nil, err
	}
	api, internal, public := ports[0], ports[1], ports[2]
	data := filepath.Join(dir, "data")
	cfg := fmt.Sprintf(`data_dir = %q
listen = "127.0.0.1:%d"
internal_listen = "127.0.0.1:%d"
public_listen = "127.0.0.1:%d"
public_ip = "127.0.0.1"
base_domain = "localhost"

[caddy]
admin_socket = %q
http_port = 18080
https_port = 18443
disable_tls = true
traffic_listen = "127.0.0.1:%d"

# The fake runtime runs an in-memory store; it only needs a binary to name.
[analytics]
store_binary = %q
ingest_listen = "127.0.0.1:%d"
stats_listen = "127.0.0.1:%d"

# The fake runtime scans an image in microseconds, so after the seed's 180
# deploys the scanner would run 180 scans back to back during the API
# latency measurement; a real builder spends seconds per scan in its job
# containers (ADR 0074). Its daemon-side costs are benchmarks
# (BenchmarkScanFindingsWrite, BenchmarkListImages).
[scan]
quiet_seconds = 3600

[status]
listen = "127.0.0.1:%d"
`, data, api, internal, public, filepath.Join(data, "caddy-admin.sock"), ports[3], filepath.Join(dir, "dock-analytics"), ports[4], ports[5], ports[6])
	if err := os.WriteFile(filepath.Join(dir, "dock-analytics"), []byte("fake"), 0o755); err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		return nil, err
	}
	logf, err := os.Create(filepath.Join(dir, "daemon.log"))
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, "serve", "--config", cfgPath)

	cmd.Env = append(cleanEnv(), "DOCK_FAKE_RUNTIME=1", "GOMEMLIMIT=64MiB", measuredProcs, "HOME="+dir)
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	d := &daemon{cmd: cmd, dir: dir, base: fmt.Sprintf("http://127.0.0.1:%d/api/v1", api), http: &http.Client{Timeout: 30 * time.Second}}
	if err := d.waitHealthy(logf.Name()); err != nil {
		return nil, err
	}

	out, err := exec.Command(bin, "admin", "bootstrap", "--config", cfgPath).Output()
	if err != nil {
		d.stop()
		return nil, fmt.Errorf("bootstrap: %w", err)
	}
	d.token = strings.TrimSpace(string(out))
	return d, nil
}

func (d *daemon) waitHealthy(logPath string) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := d.http.Get(d.base + "/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(logPath)
			d.stop()
			return fmt.Errorf("%s did not become healthy: %s", filepath.Base(d.cmd.Path), log)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (d *daemon) stop() {
	_ = d.cmd.Process.Signal(os.Interrupt)
	done := make(chan struct{})
	go func() { _ = d.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = d.cmd.Process.Kill()
		<-done
	}
	_ = os.RemoveAll(d.dir)
}

type procSample struct {
	ticks   int64
	wakeups int64
}

func (d *daemon) sample() (procSample, error) {
	pid := d.cmd.Process.Pid
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return procSample{}, err
	}

	f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	utime, _ := strconv.ParseInt(f[11], 10, 64)
	stime, _ := strconv.ParseInt(f[12], 10, 64)
	s := procSample{ticks: utime + stime}
	tasks, err := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/status", pid))
	if err != nil {
		return s, err
	}
	for _, task := range tasks {
		if v, err := statusField(task, "voluntary_ctxt_switches"); err == nil {
			s.wakeups += v
		}
	}
	return s, nil
}

func statusField(path, name string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, name+":"); ok {
			return strconv.ParseInt(strings.Fields(v)[0], 10, 64)
		}
	}
	return 0, fmt.Errorf("%s: no %s", path, name)
}

func (d *daemon) anon() (int64, error) {
	kb, err := statusField(fmt.Sprintf("/proc/%d/status", d.cmd.Process.Pid), "RssAnon")
	return kb << 10, err
}

const idleStarts = 3

func medianOf(readings []int64) (int64, string) {
	sorted := slices.Sorted(slices.Values(readings))
	m := sorted[len(sorted)/2]
	if len(sorted) == 1 {
		return m, mb(m) + " anon"
	}
	all := make([]string, len(readings))
	for i, r := range readings {
		all[i] = strings.TrimSuffix(mb(r), " MB")
	}
	return m, fmt.Sprintf("%s anon (median of %s)", mb(m), strings.Join(all, ", "))
}

type idleBudgets struct {
	anon    int64
	ticks   int64
	wakeups float64
}

func dockIdle(clients int) idleBudgets {
	return idleBudgets{
		anon:    idleAnonBudget + int64(clients)*sseClientAnonBudget,
		ticks:   idleTicksBudget,
		wakeups: idleWakeupsBudget + float64(clients)*sseClientWakeupsBudget,
	}
}

func (d *daemon) idle(t *table, name string, window time.Duration, b idleBudgets, others ...*daemon) error {
	before, err := d.sample()
	if err != nil {
		return err
	}
	time.Sleep(window)
	after, err := d.sample()
	if err != nil {
		return err
	}
	readings := make([]int64, 0, 1+len(others))
	for _, x := range append([]*daemon{d}, others...) {
		anon, err := x.anon()
		if err != nil {
			return err
		}
		readings = append(readings, anon)
	}
	anon, measured := medianOf(readings)
	ticks := after.ticks - before.ticks
	t.within(name+": memory", measured, "≤ "+mb(b.anon), anon <= b.anon)
	t.withinTiming(name+": CPU", fmt.Sprintf("%d ticks in %s", ticks, window), fmt.Sprintf("≤ %d ticks", b.ticks), ticks <= b.ticks)
	wakeups := float64(after.wakeups-before.wakeups) / window.Seconds()
	t.withinTiming(name+": wake-ups", fmt.Sprintf("%.2f/s", wakeups), fmt.Sprintf("≤ %.1f/s", b.wakeups), wakeups <= b.wakeups)
	return nil
}

func betweenTicks(window time.Duration) {
	time.Sleep(untilBetweenTicks(window))
}

func untilBetweenTicks(window time.Duration) time.Duration {
	const margin = 3 * time.Second
	if window > time.Minute-2*margin {
		return 0
	}
	now := time.Now()
	last := now.Truncate(time.Minute)
	switch {
	case now.Before(last.Add(margin)):
		return last.Add(margin).Sub(now)
	case now.Add(window + margin).After(last.Add(time.Minute)):
		return last.Add(time.Minute + margin).Sub(now)
	}
	return 0
}

func (d *daemon) connectSSE(ctx context.Context, n int) error {
	ready := make(chan error, n)
	client := &http.Client{}
	for range n {
		go func() {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, d.base+"/events", nil)
			req.Header.Set("Authorization", "Bearer "+d.token)
			resp, err := client.Do(req)
			if err != nil {
				ready <- err
				return
			}
			defer func() { _ = resp.Body.Close() }()
			sc := bufio.NewScanner(resp.Body)
			if !sc.Scan() || sc.Text() != "event: ready" {
				ready <- fmt.Errorf("events: status %d, first line %q", resp.StatusCode, sc.Text())
				return
			}
			ready <- nil
			for sc.Scan() {
			}
		}()
	}
	for range n {
		if err := <-ready; err != nil {
			return err
		}
	}
	return nil
}

func (d *daemon) call(method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, d.base+path, r)
	if err != nil {
		return err
	}
	d.authorize(req)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, b)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}
