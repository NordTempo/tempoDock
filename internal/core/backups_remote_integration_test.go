//go:build integration

package core

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
)

// ADR 2026-12-15-sftp-webdav-backups with real restic and rclone: a
// Postgres backup moves from the local repository to an SFTP server,
// passes the repository check and the restore drill there, moves on to a
// WebDAV folder (remote to remote, the SFTP folder purged) and restores
// from it. A pinned host key that no longer matches is refused.
func TestIntegrationSFTPWebDAVBackups(t *testing.T) {
	t.Parallel()
	var install string
	t.Cleanup(func() { removeInstallVolumes(t, install) })
	c := dockerHarness(t)
	install = c.install
	ctx := context.Background()
	docker, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	sftpAddr := startRclone(t, docker, "2022/tcp", "serve", "sftp", "/data", "--addr", ":2022", "--user", "dock", "--pass", "sftp-secret")
	davAddr := startRclone(t, docker, "8080/tcp", "serve", "webdav", "/data", "--addr", ":8080", "--user", "dock", "--pass", "dav-secret")

	project := fmt.Sprintf("rm-%d", time.Now().UnixNano()%1_000_000)
	if _, err := c.CreateProject(ctx, testSystem, apitypes.CreateProjectRequest{Name: project}); err != nil {
		t.Fatal(err)
	}
	db := ServiceRef{project, "production", "db"}
	if _, err := c.CreateService(ctx, testSystem, db.Env(), apitypes.CreateServiceRequest{Name: "db", Template: apitypes.TemplatePostgres}); err != nil {
		t.Fatal(err)
	}
	if r := waitRelease(t, c, db, 1); r.Status != apitypes.ReleaseActive {
		t.Fatalf("db: %s %s", r.Status, r.Error)
	}
	for start := time.Now(); ; time.Sleep(200 * time.Millisecond) {
		if info, err := c.DataInfo(ctx, testSystem, db); err == nil && info.Status == apitypes.DataReady {
			break
		}
		if time.Since(start) > 30*time.Second {
			t.Fatal("data setup of the template database")
		}
	}
	execIn(t, c, db, "psql", "-U", "postgres", "-d", "app", "-v", "ON_ERROR_STOP=1", "-c",
		"CREATE TABLE notes (id int PRIMARY KEY); INSERT INTO notes SELECT generate_series(1, 300);")
	run, err := c.RunBackup(ctx, testSystem, db)
	if err != nil {
		t.Fatal(err)
	}
	if local := waitBackupRun(t, c, db, run.ID); local.Status != apitypes.BackupSucceeded {
		t.Fatalf("local backup: %+v", local)
	}

	sftp := apitypes.CreateStorageRequest{Name: "box", Kind: apitypes.StorageSFTP, Endpoint: sftpAddr, User: "dock", Password: "sftp-secret"}
	checked, err := c.CheckStorage(ctx, testSystem, sftp)
	if err != nil || checked.HostKey == "" {
		t.Fatalf("check: %+v %v", checked, err)
	}
	if _, err := c.AddStorage(ctx, testSystem, sftp); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), checked.Fingerprint) {
		t.Errorf("adding without a pinned host key: %v", err)
	}
	sftp.HostKey = checked.HostKey
	if st, err := c.AddStorage(ctx, testSystem, sftp); err != nil || st.HostKey != checked.Fingerprint {
		t.Fatalf("add: %+v %v", st, err)
	}
	// Trusting a new key takes the key itself, here as its fingerprint.
	if _, err := c.UpdateStorage(ctx, testSystem, "box", apitypes.UpdateStorageRequest{TrustHostKey: true}); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), checked.Fingerprint) {
		t.Errorf("trusting without the key: %v", err)
	}
	fp := checked.Fingerprint[strings.Index(checked.Fingerprint, "SHA256:"):]
	if _, err := c.UpdateStorage(ctx, testSystem, "box", apitypes.UpdateStorageRequest{TrustHostKey: true, HostKey: &fp}); err != nil {
		t.Errorf("trusting its fingerprint: %v", err)
	}
	wrong := sftp
	wrong.HostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
	if _, err := c.CheckStorage(ctx, testSystem, wrong); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("a host key that doesn't match: %v", err)
	}
	if _, err := c.AddStorage(ctx, testSystem, apitypes.CreateStorageRequest{Name: "dav", Kind: apitypes.StorageWebDAV, Endpoint: "http://" + davAddr + "/", User: "dock", Password: "wrong"}); err == nil {
		t.Error("a WebDAV folder took a wrong password")
	}
	if _, err := c.AddStorage(ctx, testSystem, apitypes.CreateStorageRequest{Name: "dav", Kind: apitypes.StorageWebDAV, Endpoint: "http://" + davAddr + "/", User: "dock", Password: "dav-secret"}); err != nil {
		t.Fatal(err)
	}

	set := moveBackupsTo(t, c, "box")
	if set.Repository != "sftp://dock@"+sftpAddr+"/dock-backups" {
		t.Fatalf("repository after the move: %s", set.Repository)
	}

	// The weekly check and drill run against the SFTP repository.
	if _, err := c.RunBackupChecks(ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RunBackupDrill(ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
		b, err := c.ServiceBackups(ctx, testSystem, db)
		if err != nil {
			t.Fatal(err)
		}
		if b.Check != nil && b.Drill != nil && b.Check.Status != apitypes.BackupRunning && b.Drill.Status != apitypes.BackupRunning {
			if b.Check.Status != apitypes.BackupSucceeded || b.Drill.Status != apitypes.BackupSucceeded {
				t.Fatalf("check %+v, drill %+v", b.Check, b.Drill)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("check and drill still running")
		}
	}

	// Remote to remote: SFTP to WebDAV, the SFTP folder purged.
	set = moveBackupsTo(t, c, "dav")
	if set.Repository != "webdav:http://"+davAddr+"/dock-backups" {
		t.Fatalf("repository after the second move: %s", set.Repository)
	}
	b, err := c.ServiceBackups(ctx, testSystem, db)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.RestoreBackup(ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: b.Runs[0].Snapshot[:8]})
	if err != nil {
		t.Fatal(err)
	}
	if r := waitBackupRun(t, c, db, res.Restore.ID); r.Status != apitypes.BackupSucceeded {
		t.Fatalf("restore from WebDAV: %+v", r)
	}
	if out := execIn(t, c, ServiceRef{project, "production", "db-restored"}, "psql", "-U", "postgres", "-d", "app", "-tAc", "SELECT count(*) FROM notes"); out != "300" {
		t.Errorf("restored rows: %q", out)
	}

	// A second connection into the current folder: the move copies into a
	// folder inside it, so emptying the source would delete the copy too.
	if _, err := c.AddStorage(ctx, testSystem, apitypes.CreateStorageRequest{Name: "dav-inside", Kind: apitypes.StorageWebDAV, Endpoint: "http://" + davAddr + "/dock-backups", User: "dock", Password: "dav-secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.MoveBackups(ctx, testSystem, apitypes.MoveBackupsRequest{Storage: "dav-inside"}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
		set, err := c.GetBackupSettings(ctx, testSystem, false)
		if err == nil && set.Move != nil && !set.Move.Running {
			if set.Storage != "dav-inside" || set.Move.Sources[0].Status != "copied" || !strings.Contains(set.Move.Sources[0].Error, "another backup repository") {
				t.Fatalf("move into a folder inside the source: %+v %+v", set.Move, set.Move.Sources)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("move into a folder inside the source still running")
		}
	}
}

func moveBackupsTo(t *testing.T, c *Core, storage string) apitypes.BackupSettings {
	t.Helper()
	ctx := t.Context()
	if _, err := c.MoveBackups(ctx, testSystem, apitypes.MoveBackupsRequest{Storage: storage}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
		set, err := c.GetBackupSettings(ctx, testSystem, false)
		if err == nil && set.Move != nil && !set.Move.Running {
			if set.Move.Error != "" || set.Storage != storage || set.Move.Sources[0].Status != "emptied" {
				t.Fatalf("move to %s: %+v %+v", storage, set.Move, set.Move.Sources)
			}
			return set
		}
		if time.Now().After(deadline) {
			t.Fatalf("move to %s still running", storage)
		}
	}
}

// startRclone runs `rclone args...` from the rclone image jobs use,
// publishing port on the Docker bridge's gateway so the test and job
// containers reach it at the same host:port.
func startRclone(t *testing.T, docker *client.Client, port string, args ...string) string {
	t.Helper()
	ctx := t.Context()
	img := config.Default().Backup.RcloneImage
	if _, err := docker.ImageInspect(ctx, img); err != nil {
		pull, err := docker.ImagePull(ctx, img, client.ImagePullOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := pull.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	br, err := docker.NetworkInspect(ctx, "bridge", client.NetworkInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	gw := br.Network.IPAM.Config[0].Gateway
	p := network.MustParsePort(port)
	created, err := docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config:     &container.Config{Image: img, Cmd: args, ExposedPorts: network.PortSet{p: {}}},
		HostConfig: &container.HostConfig{PortBindings: network.PortMap{p: {{HostIP: gw}}}, Tmpfs: map[string]string{"/data": ""}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = docker.ContainerRemove(context.Background(), created.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	})
	if _, err := docker.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatal(err)
	}
	inspect, err := docker.ContainerInspect(ctx, created.ID, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	addr := net.JoinHostPort(gw.String(), inspect.Container.NetworkSettings.Ports[p][0].HostPort)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = conn.Close()
			return addr
		}
		if time.Now().After(deadline) {
			t.Fatalf("rclone %v didn't listen: %v", args, err)
		}
	}
}
