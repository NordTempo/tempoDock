package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestREADMEIsTheSlotTable: e2e/README.md's table parses, and the slot
// and subnet pairs e2e's scripts set by hand are rows of it.
func TestREADMEIsTheSlotTable(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	slots, err := parseSlots(string(readme))
	if err != nil {
		t.Fatal(err)
	}
	// up.sh and lib.sh run in e2e2 unless told otherwise, without the
	// claim or the lock: up never picks it on its own.
	if !slices.Contains(slots, slot{name: "e2e2", subnet: "10.250.250.0/24", direct: true}) {
		t.Errorf("e2e2 missing or picked by up in %v", slots)
	}
	if !slices.Contains(slots, slot{name: "e2e-fresh", subnet: "10.250.255.0/24", direct: true}) {
		t.Errorf("e2e-fresh, fresh-install.sh's, isn't --force only in %v", slots)
	}
	if !slices.ContainsFunc(slots, func(s slot) bool { return s.any }) {
		t.Error("no slot up may pick")
	}
	if !slices.Contains(slots, slot{name: "e2e-nightly", subnet: "10.250.251.0/24", direct: true}) {
		t.Errorf("e2e-nightly isn't nightly.sh's alone in %v", slots)
	}
	pair := regexp.MustCompile(`E2E_(?:FRESH_)?SLOT=([a-z0-9-]+) E2E_(?:FRESH_)?SUBNET=([0-9./]+)`)
	scripts, _ := filepath.Glob("../../*.sh")
	found := 0
	for _, path := range scripts {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range pair.FindAllStringSubmatch(string(src), -1) {
			found++
			if !slices.ContainsFunc(slots, func(s slot) bool { return s.name == m[1] && s.subnet == m[2] }) {
				t.Errorf("%s sets slot %s on %s, which isn't a row of e2e/README.md's table", path, m[1], m[2])
			}
		}
	}
	if found < 3 {
		t.Errorf("found %d slot settings in e2e's scripts, want nightly.sh's three", found)
	}
}

func TestParseSlotsRefusesADuplicateSubnet(t *testing.T) {
	_, err := parseSlots("| `a` | `10.250.1.0/24` | any |\n| `b` | `10.250.1.0/24` | any |\n")
	if err == nil {
		t.Error("two slots on one subnet parsed")
	}
}

var table = []slot{
	{name: "s1", subnet: "10.250.1.0/24", any: true},
	{name: "s2", subnet: "10.250.2.0/24", any: true},
	{name: "s3", subnet: "10.250.3.0/24", any: true},
	{name: "nightly", subnet: "10.250.9.0/24", direct: true},
	{name: "rw", subnet: "10.250.8.0/24"},
}

// testHost is a host in a temporary directory; up lists the slots Docker
// has. me and other are two checkouts' directories.
func testHost(t *testing.T, up ...string) (h host, me, other string) {
	t.Helper()
	h = host{tmp: t.TempDir(), locks: t.TempDir(), isUp: func(name string) (bool, error) { return slices.Contains(up, name), nil }}
	return h, t.TempDir(), t.TempDir()
}

func TestUpPicksTheFirstFreeSlot(t *testing.T) {
	h, me, other := testHost(t, "s1") // s1 is up without a claim
	if err := h.writeClaim("s2", other); err != nil {
		t.Fatal(err)
	}
	s, lk, err := h.take(table, me, "", false)
	if err != nil {
		t.Fatal(err)
	}
	lk.release()
	if s.name != "s3" {
		t.Errorf("picked %s, want s3", s.name)
	}
	if c, ok := h.claim("s3"); !ok || c.owner != me || !c.live {
		t.Errorf("s3's claim: %+v %t", c, ok)
	}
	// Again from the same checkout: its own slot, not another.
	if s, lk, err = h.take(table, me, "", false); err != nil || s.name != "s3" {
		t.Fatalf("second up: %s %v", s.name, err)
	}
	lk.release()
	// From a third checkout: none left, the nightly slot never picked.
	if _, _, err := h.take(table, t.TempDir(), "", false); err == nil {
		t.Error("a slot picked with every free slot taken")
	}
}

// A slot directory that isn't this user's (another user's slot, or a
// link) is passed by, not a reason to stop looking.
func TestUpPassesBySlotsThatArentMine(t *testing.T) {
	h, me, _ := testHost(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(h.tmp, "s1")); err != nil {
		t.Fatal(err)
	}
	s, lk, err := h.take(table, me, "", false)
	if err != nil {
		t.Fatal(err)
	}
	lk.release()
	if s.name != "s2" {
		t.Errorf("picked %s, want s2", s.name)
	}
}

func TestUpTakesTheSlotOfARemovedCheckout(t *testing.T) {
	h, me, _ := testHost(t)
	gone := filepath.Join(t.TempDir(), "removed-worktree")
	if err := h.writeClaim("s1", gone); err != nil {
		t.Fatal(err)
	}
	s, lk, err := h.take(table, me, "", false)
	if err != nil {
		t.Fatal(err)
	}
	lk.release()
	if s.name != "s1" {
		t.Errorf("picked %s, want s1 (its owner is gone)", s.name)
	}
}

func TestANamedSlotIsRefusedUnlessForced(t *testing.T) {
	h, me, other := testHost(t, "nightly")
	if err := h.writeClaim("s1", other); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"s1", "nightly"} {
		if _, _, err := h.take(table, me, name, false); err == nil {
			t.Errorf("%s taken without --force", name)
		}
		if err := h.mayTouch(table[slices.IndexFunc(table, func(s slot) bool { return s.name == name })], me, false); err == nil {
			t.Errorf("down of %s allowed without --force", name)
		}
	}
	_, lk, err := h.take(table, me, "s1", true)
	if err != nil {
		t.Fatalf("--force: %v", err)
	}
	lk.release()
	if c, _ := h.claim("s1"); c.owner != me {
		t.Errorf("s1 belongs to %s after --force, want %s", c.owner, me)
	}
	if _, _, err := h.take(table, me, "nope", false); err == nil || !strings.Contains(err.Error(), "no slot nope") {
		t.Errorf("unknown slot: %v", err)
	}
}

// While one process holds a slot's lock (bringing it up or down), no
// other works on it, --force or not, and up picks past it.
func TestTheLockKeepsOthersOff(t *testing.T) {
	h, me, _ := testHost(t)
	lk, err := h.lock("s1")
	if err != nil {
		t.Fatal(err)
	}
	defer lk.release()
	if _, err := h.lock("s1"); !errors.Is(err, errBusy) {
		t.Errorf("second lock: %v, want busy", err)
	}
	if _, _, err := h.take(table, me, "s1", true); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("forced up of a locked slot: %v", err)
	}
	s, r2, err := h.take(table, me, "", false)
	if err != nil {
		t.Fatal(err)
	}
	r2.release()
	if s.name != "s2" {
		t.Errorf("picked %s past the locked s1, want s2", s.name)
	}
	lk.release()
	if r3, err := h.lock("s1"); err != nil {
		t.Errorf("lock after release: %v", err)
	} else {
		r3.release()
	}
}

func TestFindWithoutANameIsMySlot(t *testing.T) {
	h, me, other := testHost(t)
	if _, err := h.find(table, me, ""); err == nil {
		t.Error("found a slot for a checkout without one")
	}
	_ = h.writeClaim("s1", other)
	_ = h.writeClaim("s2", me)
	if s, err := h.find(table, me, ""); err != nil || s.name != "s2" {
		t.Errorf("got %s %v, want s2", s.name, err)
	}
}

func TestDockURLFromTheEnvFile(t *testing.T) {
	env := "export DOCK_URL=http://10.250.244.10:7070 DOCK_TOKEN=x E2E_SLOT=e2e-a\nexport E2E_ADMIN_EMAIL=admin@localhost\n"
	if got := dockURL(env); got != "http://10.250.244.10:7070" {
		t.Errorf("got %q", got)
	}
}

func TestNightlySlotsNeedForce(t *testing.T) {
	h, me, _ := testHost(t) // nightly's servers are down: between its down and up
	if _, _, err := h.take(table, me, "nightly", false); err == nil {
		t.Error("nightly.sh's slot taken without --force")
	}
	// Not even once this checkout claimed it with --force.
	_, lk, err := h.take(table, me, "nightly", true)
	if err != nil {
		t.Fatal(err)
	}
	lk.release()
	if err := h.mayTouch(table[3], me, false); err == nil {
		t.Error("nightly.sh's slot touched again without --force")
	}
	if _, lk, err := h.take(table, me, "rw", false); err != nil {
		t.Errorf("a named slot that isn't nightly's: %v", err)
	} else {
		lk.release()
	}
}

func TestUpWithSeveralSlotsAsksForAName(t *testing.T) {
	h, me, _ := testHost(t)
	_ = h.writeClaim("s1", me)
	_ = h.writeClaim("s2", me)
	if s, _, err := h.take(table, me, "", false); err == nil {
		t.Errorf("up without a name took %s", s.name)
	}
}

func TestDockerFailingClaimsNothing(t *testing.T) {
	h, me, _ := testHost(t)
	h.isUp = func(string) (bool, error) { return false, errors.New("docker is down") }
	if _, _, err := h.take(table, me, "", false); err == nil {
		t.Error("a slot picked while Docker can't say what is up")
	}
	if _, ok := h.claim("s1"); ok {
		t.Error("claimed while Docker can't say what is up")
	}
}

func TestClaimRefusesALinkedSlotDirectory(t *testing.T) {
	h, me, _ := testHost(t)
	victim := t.TempDir()
	if err := os.Symlink(victim, filepath.Join(h.tmp, "s1")); err != nil {
		t.Fatal(err)
	}
	if err := h.writeClaim("s1", me); err == nil {
		t.Error("claim written through a link")
	}
	// A link where the claim goes is replaced, not followed.
	target := filepath.Join(victim, "precious")
	_ = os.WriteFile(target, []byte("keep"), 0o644)
	_ = os.MkdirAll(filepath.Join(h.tmp, "s2"), 0o755)
	_ = os.Symlink(target, h.claimFile("s2"))
	if err := h.writeClaim("s2", me); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Errorf("the link's target was written: %q", b)
	}
}

// The scripts inherit the slot's lock: what they start keeps it held
// after this process lets go, until the last of it exits.
func TestScriptsHoldTheLock(t *testing.T) {
	h, _, _ := testHost(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "s.sh"), []byte("#!/bin/sh\nsleep 30 &\necho $! > \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	lk, err := h.lock("s1")
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(dir, "pid")
	if err := script(dir, "s.sh", table[0], lk, pidFile); err != nil {
		t.Fatal(err)
	}
	lk.release()
	b, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if _, err := h.lock("s1"); !errors.Is(err, errBusy) {
		t.Errorf("lock with the script's child running: %v, want busy", err)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if lk, err := h.lock("s1"); err == nil {
			lk.release()
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("lock still held after the child died: %v", err)
		}
	}
}
