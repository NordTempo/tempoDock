// Command slot is e2e/slot: one command for e2e/vm's slots, sets of
// throwaway servers (e2e/README.md, "Servers").
//
//	e2e/slot up [NAME] [--nodes N] [--force]   # a free slot, or NAME; prints `source <env file>`
//	e2e/slot env [NAME]                        # prints that again
//	e2e/slot down [NAME] [--force]             # removes its servers
//	e2e/slot list                              # every slot: up or not, and whose
//
// The slots and their subnets are the table in e2e/README.md; up picks the
// first free one marked "any" there, and runs e2e/vm/up.sh with its
// E2E_SLOT and E2E_SUBNET (E2E_RELEASE and the rest pass through). The env
// file sets DOCK_URL and DOCK_TOKEN, so the dock CLI talks to the slot and
// never falls back to a context from your config.
//
// A slot belongs to the checkout that brought it up (a claim in
// /tmp/<slot>/claim, gone with down): up and down refuse a slot another
// checkout claims, one that is up without a claim (e2e/vm/up.sh run by
// hand) or one that scripts use without the lock (its Used by names a
// script: e2e2, nightly.sh's, e2e-fresh), unless --force. A slot
// directory another user made is theirs: up passes it by. While up or down
// runs it holds the slot's lock, so two of the user's commands never pick
// the same slot or work on one at once; --force doesn't override that.
// The lock is the user's own (~/.cache/dock-e2e-slots, out of the shared /tmp):
// between users, the claim and the slot's directory decide, and --force
// overrides them. NAME left out means the slot this checkout claims.
//
// The servers are privileged systemd containers with Docker inside, so
// slots need Linux and Docker.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
)

// slot is a row of e2e/README.md's table.
type slot struct {
	name, subnet string
	any          bool // up may pick it when none is named
	direct       bool // its Used by names a script, which takes no lock: --force only
}

var rowRE = regexp.MustCompile("^\\| `([a-z0-9][a-z0-9-]*)` \\| `(10\\.[0-9]+\\.[0-9]+\\.0/24)` \\| (.*) \\|$")

// parseSlots reads the slot table from e2e/README.md.
func parseSlots(readme string) ([]slot, error) {
	var slots []slot
	for line := range strings.SplitSeq(readme, "\n") {
		m := rowRE.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		if slices.ContainsFunc(slots, func(s slot) bool { return s.name == m[1] || s.subnet == m[2] }) {
			return nil, fmt.Errorf("e2e/README.md has slot %s or subnet %s twice", m[1], m[2])
		}
		slots = append(slots, slot{name: m[1], subnet: m[2], any: strings.HasPrefix(m[3], "any"), direct: strings.HasPrefix(m[3], "`")})
	}
	if len(slots) == 0 {
		return nil, errors.New("no slot table in e2e/README.md")
	}
	return slots, nil
}

// host is where slots live: their state under tmp (/tmp/<slot>, up.sh's),
// their locks under locks (this user's own directory) and whether Docker
// has a slot's servers.
type host struct {
	tmp, locks string
	isUp       func(name string) (bool, error)
}

func (h host) envFile(name string) string   { return filepath.Join(h.tmp, name, "env") }
func (h host) claimFile(name string) string { return filepath.Join(h.tmp, name, "claim") }

// The lock is out of the slot's directory, which down.sh removes while
// down holds the lock, and out of the shared /tmp, where another user's
// file could stand in for it.
func (h host) lockFile(name string) string { return filepath.Join(h.locks, name+".lock") }

var (
	errBusy    = errors.New("busy")
	errForeign = errors.New("not a directory of yours (another user's slot, or a link)")
)

// slotLock is a slot's lock, held: flock(2) on its open file. The
// scripts run under it inherit the file, so the lock is held until the
// last process with it open (a docker command up.sh started, say) is gone.
type slotLock struct{ f *os.File }

func (l slotLock) release() { _ = l.f.Close() }

// lock takes the slot's lock without waiting: errBusy when another
// process holds it.
func (h host) lock(name string) (slotLock, error) {
	if err := os.MkdirAll(h.locks, 0o700); err != nil {
		return slotLock{}, err
	}
	f, err := os.OpenFile(h.lockFile(name), os.O_CREATE|os.O_RDONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return slotLock{}, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return slotLock{}, errBusy
		}
		return slotLock{}, err
	}
	return slotLock{f}, nil
}

// claim is who brought a slot up: a checkout's directory. live is false
// once that directory is gone, which frees the slot.
type claim struct {
	owner, since string
	live         bool
}

func (h host) claim(name string) (claim, bool) {
	// A regular file only: a pipe left there would block the read.
	if fi, err := os.Lstat(h.claimFile(name)); err != nil || !fi.Mode().IsRegular() {
		return claim{}, false
	}
	b, err := os.ReadFile(h.claimFile(name))
	if err != nil {
		return claim{}, false
	}
	var c claim
	for line := range strings.SplitSeq(string(b), "\n") {
		k, v, _ := strings.Cut(line, " ")
		switch k {
		case "owner":
			c.owner = v
		case "since":
			c.since = v
		}
	}
	_, err = os.Stat(c.owner)
	c.live = c.owner != "" && err == nil
	return c, true
}

// writeClaim makes me the owner of slot name. The slot's directory is in
// a shared /tmp, so it must be a real directory of this user's, and the
// claim goes in by rename, which replaces a link instead of following it.
func (h host) writeClaim(name, me string) error {
	dir := filepath.Join(h.tmp, name)
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := ownDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".claim-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := fmt.Fprintf(f, "owner %s\nsince %s\n", me, time.Now().Format(time.RFC3339)); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), h.claimFile(name))
}

// ownDir checks that dir is a directory of this user's, not a link.
func ownDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !fi.IsDir() || !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s: %w", dir, errForeign)
	}
	return nil
}

var errNoSlot = errors.New("this checkout has no slot: name one (e2e/slot list)")

// find returns the table's slot called name or, with name empty, the one
// me claims.
func (h host) find(slots []slot, me, name string) (slot, error) {
	if name != "" {
		i := slices.IndexFunc(slots, func(s slot) bool { return s.name == name })
		if i < 0 {
			return slot{}, fmt.Errorf("no slot %s in e2e/README.md's table (e2e/slot list)", name)
		}
		return slots[i], nil
	}
	var own []slot
	for _, s := range slots {
		if c, ok := h.claim(s.name); ok && c.owner == me {
			own = append(own, s)
		}
	}
	switch len(own) {
	case 0:
		return slot{}, errNoSlot
	case 1:
		return own[0], nil
	}
	return slot{}, fmt.Errorf("this checkout has %d slots: name one (e2e/slot list)", len(own))
}

// mayTouch says why me may not bring up or remove s, which it has locked:
// another live checkout claims it, it is up without a claim, or it is
// used by scripts that take no lock. force overrides those; a failed look at Docker it doesn't.
func (h host) mayTouch(s slot, me string, force bool) error {
	up, err := h.isUp(s.name)
	if err != nil || force {
		return err
	}
	c, claimed := h.claim(s.name)
	switch {
	case claimed && c.live && c.owner != me:
		return fmt.Errorf("slot %s belongs to %s (since %s); --force takes it", s.name, c.owner, c.since)
	case s.direct:
		return fmt.Errorf("slot %s is used by scripts that take no lock (e2e/README.md's table): --force takes it", s.name)
	case (!claimed || !c.live) && up:
		return fmt.Errorf("slot %s is up without a claim (e2e/vm/up.sh by hand, or a removed checkout): --force takes it", s.name)
	}
	return nil
}

// take locks the slot to bring up for me and claims it: NAME, the slot
// me has, or the first free slot marked "any". The caller releases the
// lock once up.sh is done.
func (h host) take(slots []slot, me, name string, force bool) (slot, slotLock, error) {
	if name == "" {
		s, err := h.find(slots, me, "")
		switch {
		case err == nil:
			name = s.name
		case !errors.Is(err, errNoSlot):
			return slot{}, slotLock{}, err
		}
	}
	if name != "" {
		s, err := h.find(slots, me, name)
		if err != nil {
			return slot{}, slotLock{}, err
		}
		lk, err := h.lock(s.name)
		if errors.Is(err, errBusy) {
			return slot{}, slotLock{}, fmt.Errorf("slot %s is busy: another e2e/slot is bringing it up or down", s.name)
		} else if err != nil {
			return slot{}, slotLock{}, err
		}
		if err := h.mayTouch(s, me, force); err != nil {
			lk.release()
			return slot{}, slotLock{}, err
		}
		if err := h.writeClaim(s.name, me); err != nil {
			lk.release()
			return slot{}, slotLock{}, err
		}
		return s, lk, nil
	}
	for _, s := range slots {
		if !s.any {
			continue
		}
		lk, err := h.lock(s.name)
		if err != nil {
			continue
		}
		c, claimed := h.claim(s.name)
		up, err := h.isUp(s.name)
		if err != nil {
			lk.release()
			return slot{}, slotLock{}, err
		}
		if (claimed && c.live) || up {
			lk.release()
			continue
		}
		if err := h.writeClaim(s.name, me); errors.Is(err, errForeign) {
			lk.release()
			continue
		} else if err != nil {
			lk.release()
			return slot{}, slotLock{}, err
		}
		return s, lk, nil
	}
	return slot{}, slotLock{}, errors.New("no free slot: every slot marked \"any\" in e2e/README.md is up or claimed (e2e/slot list)")
}

// dockURL reads DOCK_URL from a slot's env file.
func dockURL(env string) string {
	for f := range strings.FieldsSeq(env) {
		if v, ok := strings.CutPrefix(f, "DOCK_URL="); ok {
			return v
		}
	}
	return ""
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "e2e/slot:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: e2e/slot up|env|down|list [NAME] [--nodes N] [--force]")
	}
	cmd, args := args[0], args[1:]
	var name string
	nodes, force := 1, false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--force":
			force = true
		case a == "--nodes" && i+1 < len(args) && cmd == "up":
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n < 0 {
				return fmt.Errorf("--nodes %s isn't a number of nodes", args[i+1])
			}
			nodes, i = n, i+1
		case name == "" && !strings.HasPrefix(a, "-"):
			name = a
		default:
			return fmt.Errorf("%s: unexpected %s", cmd, a)
		}
	}
	if runtime.GOOS != "linux" {
		return errors.New("e2e slots need Linux and Docker: their servers are privileged systemd containers with Docker inside. Run them on a Linux host")
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		return errors.New("e2e slots need Docker, and `docker info` fails here")
	}
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return errors.New("run it in Dock's checkout")
	}
	me := strings.TrimSpace(string(out))
	readme, err := os.ReadFile(filepath.Join(me, "e2e/README.md"))
	if err != nil {
		return err
	}
	slots, err := parseSlots(string(readme))
	if err != nil {
		return err
	}
	// One place per user that never moves: the passwd entry's home, not
	// $HOME or XDG_CACHE_HOME, which differ between shells.
	// LookupId, unlike Current, never falls back to $HOME.
	u, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil {
		return fmt.Errorf("no passwd entry for uid %d, to keep the slot locks under: %w", os.Getuid(), err)
	}
	h := host{tmp: "/tmp", locks: filepath.Join(u.HomeDir, ".cache", "dock-e2e-slots"), isUp: dockerHas}

	switch cmd {
	case "up":
		s, lk, err := h.take(slots, me, name, force)
		if err != nil {
			return err
		}
		defer lk.release()
		fmt.Printf("==> slot %s (%s)\n", s.name, s.subnet)
		if err := script(me, "e2e/vm/up.sh", s, lk, strconv.Itoa(nodes)); err != nil {
			return fmt.Errorf("e2e/vm/up.sh for slot %s: %w; the slot stays claimed (e2e/slot down %s)", s.name, err, s.name)
		}
		return printEnv(h, s)
	case "env":
		s, err := h.find(slots, me, name)
		if err != nil {
			return err
		}
		// Not while up or down runs: the env file is written part way.
		lk, err := h.lock(s.name)
		if errors.Is(err, errBusy) {
			return fmt.Errorf("slot %s is coming up or going down: wait for it, then e2e/slot env %s", s.name, s.name)
		} else if err != nil {
			return err
		}
		defer lk.release()
		return printEnv(h, s)
	case "down":
		s, err := h.find(slots, me, name)
		if err != nil {
			return err
		}
		lk, err := h.lock(s.name)
		if errors.Is(err, errBusy) {
			return fmt.Errorf("slot %s is busy: another e2e/slot is bringing it up or down", s.name)
		} else if err != nil {
			return err
		}
		defer lk.release()
		if err := h.mayTouch(s, me, force); err != nil {
			return err
		}
		if err := script(me, "e2e/vm/down.sh", s, lk); err != nil {
			return err
		}
		// down.sh goes on past a failed docker rm.
		if up, err := h.isUp(s.name); err != nil {
			return err
		} else if up {
			return fmt.Errorf("slot %s's servers or network are still there: run e2e/slot down %s --force again", s.name, s.name)
		}
		if _, err := os.Lstat(h.claimFile(s.name)); err == nil {
			return fmt.Errorf("slot %s's servers are gone but %s is still there: remove it", s.name, h.claimFile(s.name))
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("slot %s's claim can't be checked: %w", s.name, err)
		}
		return nil
	case "list":
		return list(h, slots)
	}
	return fmt.Errorf("no command %s: up, env, down or list", cmd)
}

// script runs one of e2e/vm's scripts for slot s, on this terminal,
// under the slot's lock lk. The script and what it starts inherit the
// lock, so it is held until the last of them is gone, whatever happens to
// this process. A signal to this process goes to the script, which this
// process waits for; if this process dies the script is stopped
// (stopWithParent).
func script(root, path string, s slot, lk slotLock, args ...string) error {
	cmd := exec.Command(filepath.Join(root, path), args...)
	cmd.Env = append(os.Environ(), "E2E_SLOT="+s.name, "E2E_SUBNET="+s.subnet)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{lk.f}
	// The parent-death signal follows the thread that started the script.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	stopWithParent(cmd)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case sig := <-sigs:
			_ = cmd.Process.Signal(sig)
		case err := <-done:
			return err
		}
	}
}

// printEnv prints the line that sources slot s's env file, which must be
// this user's own file: whoever wrote it decides what the shell runs.
func printEnv(h host, s slot) error {
	if err := ownDir(filepath.Dir(h.envFile(s.name))); err != nil {
		return err
	}
	fi, err := os.Lstat(h.envFile(s.name))
	if err != nil {
		return fmt.Errorf("slot %s has no env file: it isn't up (e2e/slot up %s)", s.name, s.name)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !fi.Mode().IsRegular() || !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s isn't a file of yours: don't source it", h.envFile(s.name))
	}
	env, err := os.ReadFile(h.envFile(s.name))
	if err != nil {
		return err
	}
	// up.sh writes E2E_SERVER_IPS last, once every server is up.
	if !strings.Contains(string(env), "E2E_SERVER_IPS=") {
		return fmt.Errorf("slot %s's bring-up didn't finish: e2e/slot up %s again, or down", s.name, s.name)
	}
	fmt.Printf("source %s\nDOCK_URL=%s\n", h.envFile(s.name), dockURL(string(env)))
	return nil
}

// dockerHas says whether Docker has any of slot name's containers (those
// down.sh removes) or its network; an error when Docker can't say.
func dockerHas(name string) (bool, error) {
	for _, args := range [][]string{
		{"ps", "-aq", "--filter", "name=^" + name + "-(cp|minio|node[0-9]+)$"},
		{"network", "ls", "-q", "--filter", "name=^" + name + "-net$"},
	} {
		out, err := exec.Command("docker", args...).Output()
		if err != nil {
			return false, fmt.Errorf("docker %s: %w", strings.Join(args, " "), err)
		}
		if len(strings.TrimSpace(string(out))) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func list(h host, slots []slot) error {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "SLOT\tSUBNET\tSTATE\tOWNER")
	for _, s := range slots {
		state := "down"
		if up, err := h.isUp(s.name); err != nil {
			return err
		} else if up {
			state = "up"
		}
		if lk, err := h.lock(s.name); err == nil {
			lk.release()
		} else {
			state = "busy"
		}
		owner := "-"
		if c, ok := h.claim(s.name); ok {
			owner = c.owner
			if !c.live {
				owner += " (gone)"
			}
		} else if state != "down" {
			owner = "(no claim)"
		}
		if s.any && owner == "-" && state == "down" {
			state = "free"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.name, s.subnet, state, owner)
	}
	return w.Flush()
}
