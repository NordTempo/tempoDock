package core

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/oneline"
	"github.com/NordTempo/tempoDock/internal/core/volumelocks"
	"github.com/NordTempo/tempoDock/internal/dbimport"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// ImportDump loads an uploaded dump (body; name is the file's name) into
// a template database in place, replacing what it holds (ADR
// 2026-12-16-import-a-dump). A snapshot of its volume is taken first,
// the import's undo. The dump streams from body into a job on the
// database's server as it arrives: Postgres and libSQL load it in one
// transaction into the running server, MySQL and MongoDB load it into
// the running server, and Redis is stopped while the RDB is written into
// its volume.
// The answer comes when it is done; ending the call cancels it. In a
// locked environment a token's upload is kept and the import waits as
// an access request (holdDump). Scope: deploy.
func (c *Core) ImportDump(ctx context.Context, a Actor, ref ServiceRef, name string, body io.Reader) (apitypes.DumpImport, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "importing a dump")
	if le, ok := errors.AsType[*LockedError](err); ok && a.Kind == "token" && a.TokenID != 0 {
		return apitypes.DumpImport{}, c.holdDump(ctx, a, le, ss, name, body)
	}
	if err != nil {
		return apitypes.DumpImport{}, err
	}
	done, err := c.beginUpload(ss)
	if err != nil {
		return apitypes.DumpImport{}, err
	}
	defer done()
	return c.importDump(ctx, a, ss, name, body)
}

func (c *Core) importDump(ctx context.Context, a Actor, ss svcScope, name string, body io.Reader) (apitypes.DumpImport, error) {
	name = oneline.Clean(filepath.Base(name), 200)
	if name == "" || name == "." {
		name = "the dump"
	}
	t, err := importTemplate(ss)
	if err != nil {
		return apitypes.DumpImport{}, err
	}
	if err := c.canKeepAnother(ctx, ss, t); err != nil {
		return apitypes.DumpImport{}, err
	}
	if _, err := c.runtimeFor(ss.env.ServerID); err != nil {
		return apitypes.DumpImport{}, err
	}
	d, err := dbimport.Open(body, t.Backup)
	if err != nil {
		return apitypes.DumpImport{}, importErr(err)
	}
	defer d.Close()
	started := now()
	var safety int64
	if t.Backup == apitypes.BackupRedis {
		safety, err = c.importStopped(ctx, a, ss, t, d, name)
	} else {
		safety, err = c.importLive(ctx, a, ss, t, d, name)
	}
	err = importFailed(err)
	res := apitypes.DumpImport{
		Service: ss.svc.Name, File: name, Format: string(d.Format), Compression: d.Compression,
		UploadedBytes: d.Uploaded(), DumpBytes: d.Size(), SafetySnapshot: safety, TookMs: now().Sub(started).Milliseconds(),
	}
	if safety == 0 {
		return res, err
	}
	actx := context.WithoutCancel(ctx)
	// The Data panel's roles are granted what the database held before;
	// its next use grants them what it holds now.
	if gerr := c.store.SetDataGrantsSyncedHash(actx, store.SetDataGrantsSyncedHashParams{ServiceID: ss.svc.ID}); gerr != nil {
		c.log.Warn("reset data grants after an import", "service", ss.svc.ID, "err", gerr)
	}
	c.panel.Forget(ss.svc.ID)
	what := fmt.Sprintf("%s (%s, %s)", name, d.Format.Title(), humanBytes(d.Size()))
	if err != nil {
		// The reason can quote the dump's data, which audit readers may not
		// see; the importer got it in the reply.
		c.audit(actx, System, "database.import_failed", &ss.project, &ss.env, ss.String(),
			fmt.Sprintf("import of %s failed; snapshot %d holds what it held before", what, safety))
		return res, err
	}
	c.audit(actx, a, "database.import", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("imported %s, replacing what it held; snapshot %d holds what it held before", what, safety))
	return res, nil
}

func importTemplate(ss svcScope) (dbtemplates.Template, error) {
	if err := notArchived(ss.project); err != nil {
		return dbtemplates.Template{}, err
	}
	if ss.svc.ArchivedAt != nil {
		return dbtemplates.Template{}, invalid("service %s is archived", ss)
	}
	if ss.project.Kind == string(apitypes.ProjectDatabase) {
		return dbtemplates.Template{}, invalid("%s is a shared database, and an import replaces all a server holds; load the dump with the database's own client from a service of the project it is for, as that project's login", ss)
	}
	t, ok := dbtemplates.Of(ss.svc)
	if !ok {
		return dbtemplates.Template{}, invalid("%s isn't a database Dock created from a template; a dump imports into a Postgres, MySQL, MariaDB, MongoDB, Redis, Valkey or libSQL service made with `dock create`", ss)
	}
	if t.Backup == apitypes.BackupClickHouse {
		return dbtemplates.Template{}, invalid("%s is ClickHouse, which doesn't take dumps; load data with clickhouse-client or an INSERT from a file", ss)
	}
	return t, nil
}

// canKeepAnother refuses an import that keeps its snapshot when it fails,
// while ss already has as many of those as retention keeps snapshots: only
// a person knows which one can go. A failed Postgres, libSQL or Redis
// import leaves the data as it was, unless Dock lost track of how it ended,
// so those always run.
func (c *Core) canKeepAnother(ctx context.Context, ss svcScope, t dbtemplates.Template) error {
	if t.Backup != apitypes.BackupMySQL && t.Backup != apitypes.BackupMongoDB {
		return nil
	}
	snaps, err := c.store.ListKeptSnapshots(ctx, ss.svc.ID)
	if err != nil {
		return err
	}
	most, days := c.snapshotKeep()
	if len(snaps) < most {
		return nil
	}
	list := make([]string, len(snaps))
	for i, s := range snaps {
		list[i] = fmt.Sprintf("%d (%s)", s.ID, s.StartedAt.UTC().Format("2006-01-02 15:04 MST"))
	}
	extra := "one"
	if n := len(snaps) - most + 1; n > 1 {
		extra = strconv.Itoa(n)
	}
	where := fmt.Sprintf("-p %s -e %s -s %s", ss.project.Name, ss.env.Name, ss.svc.Name)
	return conflict("nothing was imported: %s keeps %d %s from failed imports and restores, and another failure would add one past the limit of %d. Oldest first: %s. Each holds what the database had just before a failed import or restore, so a later one may hold half of an earlier dump. Restore the one with the data you want with `dock volume snapshot restore <number> --in-place %s`; once that succeeds, the others stay for %d more %s. Or delete %s you don't need with `dock volume snapshot delete <number> %s`. Then import again",
		ss, len(snaps), plural(len(snaps), "snapshot"), most, strings.Join(list, ", "), where, days, plural(days, "day"), extra, where)
}

// importFailed gives an import that couldn't finish a code, so its reason
// (the snapshot failed, the database refused the dump, the upload was
// cut, and whether anything changed) reaches the caller.
func importFailed(err error) error {
	if err == nil || CodeOf(err) != apitypes.CodeInternal {
		return err
	}
	return conflict("%v", err)
}

func importErr(err error) error {
	if p, ok := errors.AsType[dbimport.Problem](err); ok {
		return invalid("%s", string(p))
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return invalid("the upload stopped sending and was cut off; import again")
	}
	return err
}

// importLive snapshots ss and loads d into its running server. The
// claim on ss (no backup, snapshot or restore beside it) is held from
// the snapshot to the end of the load.
func (c *Core) importLive(ctx context.Context, a Actor, ss svcScope, t dbtemplates.Template, d *dbimport.Dump, name string) (int64, error) {
	target, err := c.importTarget(ctx, ss, t)
	if err != nil {
		return 0, err
	}
	safety, vols, err := c.startSnapshot(ctx, a, ss, apitypes.SnapshotBeforeRestore, "before importing "+name, 0)
	if err != nil {
		return 0, err
	}
	defer c.claims.Release(ss.svc.ID)
	// The snapshot finishes even if the upload's client goes away, so its
	// row never stays running.
	if _, err := c.takeClaimed(context.WithoutCancel(ctx), ss, safety, vols, nil); err != nil {
		return 0, fmt.Errorf("the snapshot before the import failed, so nothing was imported: %w", err)
	}
	err = c.loadDump(ctx, ss, t, d, target, nil)
	lost := errors.Is(err, errOutcomeLost)
	if err != nil && !lost {
		switch d.Format {
		case dbimport.PostgresSQL, dbimport.PostgresCustom:
			return safety.ID, fmt.Errorf("%w; nothing changed (Postgres imports in one transaction)", err)
		case dbimport.LibSQLSQL:
			return safety.ID, fmt.Errorf("%w; nothing changed (libSQL imports in one transaction)", err)
		default:
		}
	}
	var kept string
	if err != nil {
		_, kept = c.keepToRestore(context.WithoutCancel(ctx), ss, safety.ID, false)
	} else {
		c.releaseKept(context.WithoutCancel(ctx), ss, safety.ID, []string{dbtemplates.Volume})
	}
	expired := c.expireProposals(context.WithoutCancel(ctx), ss.svc.ID)
	if expired != nil {
		expired = fmt.Errorf("the changes proposed against the data before the import are still open: reject them, don't approve them: %w", expired)
	}
	switch {
	case lost:
		return safety.ID, errors.Join(fmt.Errorf("%w: check what %s holds; snapshot %d holds what it held before; %s", err, ss.svc.Name, safety.ID, kept), expired)
	case err != nil:
		return safety.ID, errors.Join(fmt.Errorf("%w; part of the dump may be in %s now: restore snapshot %d in place to put back what it held; %s", err, ss.svc.Name, safety.ID, kept), expired)
	case expired != nil:
		return safety.ID, fmt.Errorf("the dump was imported, but %w", expired)
	}
	c.pruneSnapshots(context.WithoutCancel(ctx), ss, 0)
	return safety.ID, nil
}

// importStopped imports an RDB into a Redis or Valkey: it stops, a
// snapshot keeps what it holds, the RDB is written into its volume and
// it starts again. A failed write puts the snapshot back
// (restoreInPlaceWith).
func (c *Core) importStopped(ctx context.Context, a Actor, ss svcScope, t dbtemplates.Template, d *dbimport.Dump, name string) (int64, error) {
	vols, err := c.appliedVolumes(ctx, ss)
	if err != nil {
		return 0, err
	}
	var data string
	for _, v := range vols {
		if v.Name == dbtemplates.Volume {
			data = v.DockerName
		}
	}
	if data == "" {
		return 0, invalid("%s has no %s volume to import into", ss, dbtemplates.Volume)
	}
	if err := c.checkAOFLayout(ctx, ss); err != nil {
		return 0, err
	}
	safety, safetyVols, err := c.startSnapshot(ctx, a, ss, apitypes.SnapshotBeforeRestore, "before importing "+name, 0)
	if err != nil {
		return 0, err
	}
	defer c.claims.Release(ss.svc.ID)
	back, err := snapshotMounts(safety, vols, ss.String())
	if err != nil {
		c.failSafety(context.WithoutCancel(ctx), safety, "the service's volumes changed, so nothing was imported")
		return 0, err
	}
	if err := c.volumes.LockForRestore(ctx, ss.public(), volumelocks.Restore{What: "the import of " + name, Watch: "the import"}); err != nil {
		c.failSafety(context.WithoutCancel(ctx), safety, "something else writes the volumes, so nothing was imported")
		return 0, err
	}
	defer c.volumes.Unlock(ss.svc.ID)
	svc, err := c.store.GetService(ctx, ss.svc.ID)
	if err != nil {
		c.failSafety(context.WithoutCancel(ctx), safety, "the service couldn't be read")
		return 0, err
	}
	ss.svc = svc
	// A deploy may have changed the command before the lock was taken.
	if err := c.checkAOFLayout(ctx, ss); err != nil {
		c.failSafety(context.WithoutCancel(ctx), safety, "the start command changed, so nothing was imported")
		return 0, err
	}
	// Only the write follows the upload's client: stopping, the snapshot,
	// putting the data back and starting again run to the end.
	captured, written := false, false
	err = c.restoreInPlaceWith(context.WithoutCancel(ctx), ss, safety, safetyVols, back, "write the dump in", func(context.Context) ([]string, error) {
		captured = true
		err := c.loadDump(ctx, ss, t, d, dbimport.Target{DataDir: t.MountPath}, []node.Mount{{Volume: data, Path: t.MountPath}})
		written = err == nil
		return []string{dbtemplates.Volume}, err
	})
	whole := safety.ID
	if id, _ := c.awaited(context.WithoutCancel(ctx), ss); id != 0 {
		whole = id
	}
	switch {
	case err != nil && !captured:
		return 0, fmt.Errorf("%w; nothing was imported", err)
	case err != nil && written:
		return whole, fmt.Errorf("%w; the import is written in, so %s starts with it (snapshot %d holds what it held before)", err, ss.svc.Name, whole)
	case err != nil:
		return whole, err
	}
	c.pruneSnapshots(context.WithoutCancel(ctx), ss, 0)
	return safety.ID, nil
}

// checkAOFLayout refuses a Redis or Valkey whose running command keeps
// its data other than where an import writes it: the RDB goes in as the
// base of the AOF in appendonlydir under the data directory, under the
// default file name.
func (c *Core) checkAOFLayout(ctx context.Context, ss svcScope) error {
	cmd, err := c.runningCommand(ctx, ss)
	if err != nil {
		return err
	}
	if m := appendOnly.FindAllStringSubmatch(cmd, -1); len(m) == 0 || m[len(m)-1][1] != "yes" || strings.Contains(cmd, "appenddirname") || strings.Contains(cmd, "appendfilename") || strings.Contains(cmd, "--dir ") {
		return invalid("%s's start command changes where it keeps its data (--appendonly, --appenddirname, --appendfilename or --dir), so an import couldn't put the RDB where it reads it", ss)
	}
	return nil
}

// appendOnly finds each --appendonly in a start command; the server
// takes the last.
var appendOnly = regexp.MustCompile(`--appendonly\s+(\S+)`)

// runningCommand is the start command ss runs with: its active
// release's (a dock.toml may set it), or its own setting before a release.
func (c *Core) runningCommand(ctx context.Context, ss svcScope) (string, error) {
	active, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return ss.svc.StartCommand, nil
	}
	if err != nil {
		return "", err
	}
	cfg, err := c.openConfig(active)
	if err != nil {
		return "", err
	}
	return cfg.Cmd, nil
}

func (c *Core) importTarget(ctx context.Context, ss svcScope, t dbtemplates.Template) (dbimport.Target, error) {
	if t.Backup == apitypes.BackupPostgres {
		conn, err := c.dbConnection(ctx, ss)
		if err != nil {
			return dbimport.Target{}, notRunningErr(ss, err)
		}
		return dbimport.Target{Host: ss.svc.Name, Port: conn.port, User: conn.owner.User, Password: conn.owner.Password, Database: conn.database}, nil
	}
	if t.Backup == apitypes.BackupLibSQL {
		if c.getStatus(ss.svc.ID).State != apitypes.ServiceRunning {
			return dbimport.Target{}, notRunningErr(ss, errNotRunning)
		}
	} else if _, err := c.dbConnection(ctx, ss); err != nil {
		return dbimport.Target{}, notRunningErr(ss, err)
	}
	env, err := c.activeEnv(ctx, ss)
	if err != nil {
		return dbimport.Target{}, err
	}
	target := dbimport.Target{Host: ss.svc.Name, Port: t.Port}
	switch t.Backup {
	case apitypes.BackupMySQL:
		target.Password = dbtemplates.MySQLRootPassword(env)
		target.Database = cmp.Or(env["MYSQL_DATABASE"], env["MARIADB_DATABASE"], "app")
	case apitypes.BackupMongoDB:
		target.User, target.Password = dbtemplates.MongoRoot(env)
	case apitypes.BackupLibSQL:
		target.Password = env["LIBSQL_AUTH_TOKEN"]
	default:
	}
	return target, nil
}

var (
	errImportEnded = errors.New("the import job ended before reading the whole dump")
	errOutcomeLost = errors.New("the whole dump went in, but the import job's end was lost, so whether it took is unknown")
)

// loadDump runs d's load job on ss's server, streaming d into its
// standard input. A dump that can't be read to its end (a cut upload, a
// damaged file) stops the job before its input closes, so the job never
// takes part of a dump for the whole.
func (c *Core) loadDump(ctx context.Context, ss svcScope, t dbtemplates.Template, d *dbimport.Dump, target dbimport.Target, mounts []node.Mount) error {
	rt, err := c.runtimeFor(ss.env.ServerID)
	if err != nil {
		return err
	}
	if err := c.jobrun.EnsureImage(ctx, ss.env.ServerID, rt, t.Image); err != nil {
		return err
	}
	network := ""
	if mounts == nil {
		network = ss.public().Network()
	}
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	ran := make(chan struct{})
	var (
		wg   sync.WaitGroup
		werr error
	)
	goErr(&wg, c.log, "streaming a dump into its import", &werr, func() error {
		ended := false
		defer func() {
			if !ended {
				cancel()
				<-ran
				_ = pw.CloseWithError(errors.New("reading the upload failed"))
			}
		}()
		// Whole buffers, not the filter's line-sized writes, go to the job:
		// each write is a frame on a remote server's node link.
		bw := bufio.NewWriterSize(pw, 256<<10)
		_, err := d.WriteTo(bw)
		if err == nil {
			err = bw.Flush()
		}
		if err != nil {
			select {
			case <-ran:
				// The job ended first: its outcome is the import's.
				err = errImportEnded
			default:
				cancel()
				<-ran
			}
		}
		ended = true
		_ = pw.CloseWithError(err)
		return err
	})
	var out tail
	env := d.Env(target)
	res, err := rt.RunJob(jctx, node.JobSpec{
		Name:  ss.public().DockerName(node.JobName("import")),
		Image: t.Image, Labels: c.labels(ss, 0), Env: env, Script: d.Script(), Network: network, Mounts: mounts,
		Resources: node.Resources{MemoryBytes: jobrun.MemoryMB << 20, NanoCPUs: 1e9},
		Stream:    &node.JobStream{Stdin: pr, Stdout: &out, Stderr: &out},
	})
	close(ran)
	_ = pr.CloseWithError(errImportEnded)
	wg.Wait()
	switch {
	case werr != nil && !errors.Is(werr, errImportEnded):
		if ctx.Err() != nil {
			return fmt.Errorf("the upload stopped: %w", ctx.Err())
		}
		if _, ok := errors.AsType[dbimport.Problem](werr); ok {
			return importErr(werr)
		}
		return fmt.Errorf("read the upload: %w", werr)
	case err != nil && werr == nil:
		return fmt.Errorf("%w (%w)", errOutcomeLost, c.nodeErr(ss.env.ServerID, err))
	case err != nil:
		return c.nodeErr(ss.env.ServerID, err)
	case res.ExitCode != 0:
		return fmt.Errorf("the database refused the dump (exit code %d)%s", res.ExitCode, jobrun.WithOutput(jobrun.Mask(env, cmp.Or(out.String(), res.Output))))
	case werr != nil:
		return werr
	}
	return nil
}

// holdDump keeps a token's upload into a locked environment in the
// requests directory and files the import as an access request;
// approving runs it (replayDump). The upload is checked first, so a
// dump the database wouldn't take never waits for an admin. ss is the
// service the lock was decided on.
func (c *Core) holdDump(ctx context.Context, a Actor, le *LockedError, ss svcScope, name string, body io.Reader) error {
	t, err := importTemplate(ss)
	if err != nil {
		// Nothing an admin could approve: the lock answers.
		return le
	}
	if err := c.canKeepAnother(ctx, ss, t); err != nil {
		return err
	}
	done, err := c.beginUpload(ss)
	if err != nil {
		return err
	}
	defer done()
	if err := os.MkdirAll(c.requestsDir(), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(c.requestsDir(), "dump-*")
	if err != nil {
		return err
	}
	held := filepath.Base(f.Name())
	limit := int64(c.cfg.MaxUploadMB) << 20
	n, err := io.Copy(f, io.LimitReader(body, limit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		err = invalid("the upload stopped sending and was cut off; import again")
	case err == nil && n > limit:
		err = errf(apitypes.CodeTooLarge, "a dump waiting for approval is kept on the control plane, up to the server's limit of %d MB; import a smaller one, or ask an admin to import it", limit>>20)
	case err == nil:
		err = checkHeldDump(filepath.Join(c.requestsDir(), held), t)
	}
	if err != nil {
		c.dropUpload(held)
		return err
	}
	args, err := json.Marshal(heldDump{ServiceID: ss.svc.ID, Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name, File: name, Upload: held, Bytes: n})
	if err != nil {
		c.dropUpload(held)
		return err
	}
	r, err := c.fileRequest(ctx, a, le, Call{Via: "dump", Op: "import-dump", Title: "Import a dump", Args: args,
		Reason: reasonOf(ctx), Key: "import " + strconv.FormatInt(ss.svc.ID, 10), Upload: held})
	if err != nil {
		c.dropUpload(held)
		return err
	}
	return le.withRequest(r.ID)
}

func checkHeldDump(path string, t dbtemplates.Template) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	d, err := dbimport.Open(f, t.Backup)
	if err != nil {
		return importErr(err)
	}
	d.Close()
	return nil
}

type heldDump struct {
	ServiceID   int64  `json:"service_id"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
	File        string `json:"file"`
	Upload      string `json:"upload"`
	Bytes       int64  `json:"bytes"`
}

func (c *Core) replayDump(ctx context.Context, a Actor, _ string, raw json.RawMessage) (json.RawMessage, error) {
	var h heldDump
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, err
	}
	ss, err := c.serviceFor(ctx, a, ServiceRef{h.Project, h.Environment, h.Service}, apitypes.ScopeDeploy, "importing a dump")
	if err != nil {
		return nil, err
	}
	if ss.svc.ID != h.ServiceID {
		return nil, conflict("%s is no longer the database this import was approved for (it was removed or renamed); nothing was imported", ss)
	}
	f, err := os.Open(filepath.Join(c.requestsDir(), filepath.Base(h.Upload)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	res, err := c.importDump(ctx, a, ss, h.File, f)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}
