package core

import (
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/node/remote"
)

// What a move finds running on its source next to the active releases ends
// before the last copy begins: what it wrote after that would be lost.
func TestNothingRunsOnTheSourceDuringTheLastCopy(t *testing.T) {
	const drain = time.Second
	stuck := func(p *pool, lab *fake.Runtime, ref ServiceRef, act func()) {
		lab.FailStop(errNotRunning)
		act()
		lab.FailStop(nil)
		if got := envContainers(lab, strings.TrimSuffix(p.ctr(ref, 0), "0")); len(got) != 1 {
			p.t.Fatalf("%s runs %v, want the container that didn't stop", ref, got)
		}
	}
	draining := func(p *pool, lab *fake.Runtime, ctr string) {
		if !slices.Contains(lab.Running(), ctr) {
			p.t.Fatalf("%s is gone before the move", ctr)
		}
	}
	for name, setUp := range map[string]func(p *pool, lab *fake.Runtime, db, web ServiceRef){
		"a replaced release that still finishes its requests": func(p *pool, lab *fake.Runtime, _, web ServiceRef) {
			p.c.drain = drain
			p.deploy(web, "app:2")
			draining(p, lab, p.ctr(web, 1))
		},
		"the release a rollback took the volume from": func(p *pool, lab *fake.Runtime, _, web ServiceRef) {
			if _, err := p.c.AddVolume(p.ctx, testSystem, web, apitypes.AddVolumeRequest{Name: "files", MountPath: "/files"}); err != nil {
				p.t.Fatal(err)
			}
			p.deploy(web, "app:2")
			p.c.drain = drain
			if _, err := p.c.Rollback(p.ctx, testSystem, web, 1); err != nil {
				p.t.Fatal(err)
			}
			p.waitStatus(web, 3, apitypes.ReleaseActive)
			draining(p, lab, p.ctr(web, 2))
		},
		"a failed release that didn't stop": func(p *pool, lab *fake.Runtime, db, _ ServiceRef) {
			lab.FailHealthCheck(func(node.ContainerSpec) error { return errNotRunning })
			check := lab.HoldHealthChecks()
			rel, err := p.c.DeployImage(p.ctx, testSystem, db, apitypes.DeployImageRequest{Image: "postgres:18"})
			if err != nil {
				p.t.Fatal(err)
			}
			p.waitStatus(db, rel.Number, apitypes.ReleaseHealthChecking)
			stuck(p, lab, db, func() {
				check()
				p.waitStatus(db, rel.Number, apitypes.ReleaseFailed)
			})
			lab.FailHealthCheck(nil)
		},
		"a stopped service that didn't stop": func(p *pool, lab *fake.Runtime, db, _ ServiceRef) {
			stuck(p, lab, db, func() {
				if _, err := p.c.StopService(p.ctx, testSystem, db); err == nil {
					p.t.Fatal("the stop succeeded")
				}
			})
		},
		"an archived service that didn't stop": func(p *pool, lab *fake.Runtime, _, web ServiceRef) {
			stuck(p, lab, web, func() {
				if _, err := p.c.ArchiveService(p.ctx, testSystem, web); err != nil {
					p.t.Fatal(err)
				}
				waitOps(p.t, lab, "stop "+p.ctr(web, 1))
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, lab, db, web, _ := movePool(t)
			setUp(p, lab, db, web)
			p.c.moves.hook = func(_ int64, step apitypes.MoveStep) {
				if step != apitypes.MoveCopy && step != apitypes.MoveStart {
					return
				}
				for _, ctr := range envContainers(lab, p.envPrefix(db)) {
					t.Errorf("%s still runs at %s", ctr, step)
					spec, _ := lab.Spec(ctr)
					for _, m := range spec.Mounts {
						lab.SetVolumeData(m.Volume, []byte("written at "+string(step)))
					}
				}
			}
			staging := EnvRef{"shop", "staging"}
			if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
				t.Fatal(err)
			}
			if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
				t.Fatalf("move = %+v", m)
			}
			for _, vol := range p.rt.Volumes() {
				if there, here := lab.VolumeData(vol), p.rt.VolumeData(vol); !slices.Equal(there, here) {
					t.Errorf("%s holds %q on the target and %q on the source: writes are lost", vol, here, there)
				}
			}
		})
	}
}

// Nothing stops for a move that can't stop everything, in none of the
// environments that move together: a container no release of Dock's owns
// stays, and the move says how to remove it. A server whose dock lists
// only services' containers is checked too.
func TestMoveRefusesWhatItCantStop(t *testing.T) {
	for _, protocol := range []int{remote.AllContainersProtocol - 1, remote.Protocol} {
		t.Run(strconv.Itoa(protocol), func(t *testing.T) {
			s := newSharedPool(t)
			s.nodes.add(s.ids["homelab"], s.lab, remote.Hello{Protocol: protocol, Ingress: remote.IngressDirect})
			eventually(t, "the deploys to finish", func() bool { return len(s.c.deploys.going()) == 0 })
			start := func(name string, ref ServiceRef, release int64) {
				if _, err := s.lab.Start(s.ctx, node.ContainerSpec{Name: name, Labels: s.labelsOf(ref, release)}); err != nil {
					t.Fatal(err)
				}
			}
			start("replaced_web", s.web, s.wait(s.web, 1).ID)
			start("replaced_docs", s.docs, s.wait(s.docs, 1).ID)
			start("restored_docs", s.docs, 4711)
			before := s.lab.Running()

			s.moveTogether("cp")
			s.ended(apitypes.MoveFailed)
			m := s.waitMove(s.docs.Env())
			if m.Step != apitypes.MovePrepare || m.DowntimeFrom != nil || !strings.Contains(m.Error, "`docker rm -f restored_docs`") {
				t.Errorf("move = %+v", m)
			}
			if after := s.lab.Running(); !slices.Equal(before, after) {
				t.Errorf("homelab runs %v after the move, want %v", after, before)
			}
		})
	}
}

// A command's container that outlived the command (its removal failed) may
// still write: the move fails before it holds a request.
func TestMoveRefusesACommandThatOutlivedItsRun(t *testing.T) {
	p, lab, db, _, data := movePool(t)
	lab.AddOtherContainers(node.HostContainer{
		ID: "outlived", Name: "db_run7", State: "running", Managed: true, Role: node.RoleJob, Labels: p.labelsOf(db, p.wait(db, 1).ID),
	})
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveFailed || m.Step != apitypes.MoveStop || m.DowntimeFrom != nil || !strings.Contains(m.Error, "`docker rm -f db_run7`") {
		t.Errorf("move = %+v", m)
	}
	if slices.ContainsFunc(lab.Ops(), func(op string) bool { return strings.HasPrefix(op, "stop ") }) {
		t.Errorf("the move stopped something: %v", lab.Ops())
	}
	assertStayed(t, p, lab, db, data)
}

// A move waits for what ends by itself: an archived service's command, and
// the container of a command that was canceled a moment ago.
func TestMoveWaitsForCommands(t *testing.T) {
	p, lab, db, web, data := movePool(t)
	run, err := p.c.OpenRun(p.ctx, testSystem, web, apitypes.RunCommandRequest{Command: "import"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.ArchiveService(p.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	lab.AddOtherContainers(node.HostContainer{
		ID: "canceled", Name: "db_run7", State: "running", Managed: true, Role: node.RoleJob, Labels: p.labelsOf(db, p.wait(db, 1).ID),
	})
	var ended atomic.Bool
	p.c.moves.hook = func(_ int64, step apitypes.MoveStep) {
		switch step {
		case apitypes.MoveStop:
			time.AfterFunc(moveDrain, func() {
				run.Wait(p.ctx, nil)
				ended.Store(true)
			})
			time.AfterFunc(time.Second+moveRemovalWait/2, func() {
				if err := lab.ControlContainer(p.ctx, node.ContainerControl{ID: "canceled", Action: node.ContainerStop}); err != nil {
					t.Error(err)
				}
			})
		case apitypes.MoveCopy:
			if !ended.Load() {
				t.Error("the last copy began while a command ran")
			}
		default:
		}
	}
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if got := p.rt.VolumeData(p.volume(db, "data")); !slices.Equal(got, data) {
		t.Errorf("db's data on cp = %q", got)
	}
}

// labelsOf are the labels of a container of ref's release.
func (p *pool) labelsOf(ref ServiceRef, release int64) node.Labels {
	p.t.Helper()
	ss, err := p.c.serviceFor(p.ctx, testSystem, ref, apitypes.ScopeRead, "testing")
	if err != nil {
		p.t.Fatal(err)
	}
	return p.c.labels(ss, release)
}

// A command that looked its service up before a move ended runs where the
// service is now, not on the volumes the move left behind.
func TestRunOpenedAcrossAMoveRunsOnTheNewServer(t *testing.T) {
	p, lab, _, web, _ := movePool(t)
	before, err := p.c.serviceFor(p.ctx, testSystem, web, apitypes.ScopeDeploy, "testing")
	if err != nil {
		t.Fatal(err)
	}
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	r, err := p.c.openRun(p.ctx, testSystem, before, runSpec{command: "import", timeout: 60, trigger: apitypes.TriggerCommand})
	if err != nil {
		t.Fatal(err)
	}
	r.Wait(p.ctx, nil)
	ran := func(rt *fake.Runtime) bool {
		return slices.ContainsFunc(rt.Jobs(), func(j node.JobSpec) bool { return j.Script == "import" })
	}
	if ran(lab) || !ran(p.rt) {
		t.Errorf("the command ran on the source: %v, on the target: %v", ran(lab), ran(p.rt))
	}
}
