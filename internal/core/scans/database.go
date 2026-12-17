package scans

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

const refreshEvery = 24 * time.Hour

func (s *Service) ensureDatabase(ctx context.Context, srv store.Server, rt node.Runtime) error {
	s.mu.Lock()
	built := s.db[srv.ID]
	s.mu.Unlock()
	if !built.IsZero() {
		return nil
	}
	db, err := rt.ScanDatabase(ctx, node.ScanDatabaseRequest{Images: s.images(), Labels: s.labels()})
	if err == nil && db.Built.IsZero() && s.d.Config.Offline {
		err = errors.New("this server has no vulnerability database, and [scan] offline keeps it from downloading one: import one with `dock scanning import FILE`")
	}
	if err == nil && db.Built.IsZero() {
		db, err = rt.ScanDatabase(ctx, node.ScanDatabaseRequest{Images: s.images(), Update: true, Labels: s.labels()})
		if err == nil {
			s.setChecked(srv.ID)
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			s.setServerError(srv.ID, nil, err.Error())
		}
		return fmt.Errorf("vulnerability database: %w", err)
	}
	s.built(srv.ID, db.Built)
	return nil
}

func (s *Service) built(serverID int64, at time.Time) {
	s.mu.Lock()
	s.db[serverID] = at
	s.mu.Unlock()
	s.setServerError(serverID, new(at.Unix()), "")
}

func (s *Service) refreshDue(builders []store.Server, at time.Time) (store.Server, bool) {
	if s.d.Config.Offline {
		return store.Server{}, false
	}
	var next time.Time
	for _, b := range builders {
		if b.ScanDbBuiltAt == nil {
			continue
		}
		due := at
		if b.ScanDbCheckedAt != nil {
			due = time.Unix(*b.ScanDbCheckedAt, 0).Add(refreshEvery)
		}
		if !due.After(at) {
			return b, true
		}
		if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	s.mu.Lock()
	s.refreshAt = next
	s.mu.Unlock()
	return store.Server{}, false
}

func (s *Service) refreshDatabase(ctx context.Context, srv store.Server) {
	rt := s.d.Host.Runtime(srv.ID)
	if rt == nil {
		return
	}
	db, err := rt.ScanDatabase(ctx, node.ScanDatabaseRequest{Images: s.images(), Update: true, Labels: s.labels()})
	if s.preempted(ctx) || s.d.Ctx.Err() != nil {
		return
	}
	s.setChecked(srv.ID)
	if err != nil {
		s.d.Log.Warn("refresh the vulnerability database", "server", srv.Name, "err", err)
		s.setServerError(srv.ID, srv.ScanDbBuiltAt, "refreshing the vulnerability database: "+err.Error())
		return
	}
	s.built(srv.ID, db.Built)
	n, err := s.d.Store.RequeueStaleLiveScans(context.WithoutCancel(ctx), new(db.Built.Unix()))
	if err != nil {
		s.d.Log.Error("queue images to match again", "err", err)
		return
	}
	s.d.Log.Info("vulnerability database refreshed", "server", srv.Name, "built", db.Built, "rematch", n)
}

func (s *Service) setChecked(serverID int64) {
	if err := s.d.Store.SetServerScanChecked(context.WithoutCancel(s.d.Ctx), store.SetServerScanCheckedParams{ScanDbCheckedAt: new(now().Unix()), ID: serverID}); err != nil {
		s.d.Log.Warn("record the scan database check", "server", serverID, "err", err)
	}
}

func (s *Service) setServerError(serverID int64, built *int64, msg string) {
	if err := s.d.Store.SetServerScanDatabase(context.WithoutCancel(s.d.Ctx), store.SetServerScanDatabaseParams{ScanDbBuiltAt: built, ScanError: msg, ID: serverID}); err != nil {
		s.d.Log.Warn("record the scan database", "server", serverID, "err", err)
	}
}

// Prune removes a builder's leftover database downloads, or with all
// its whole vulnerability database, which the next scan downloads again.
// A running scan gives way while it runs.
func (s *Service) Prune(ctx context.Context, srv store.Server, rt node.Runtime, all bool) (node.PruneResult, error) {
	if Any(srv) {
		s.Busy()
		defer s.Done()
	}
	res, err := rt.PruneScanDatabase(ctx, node.ScanDatabasePrune{Tool: s.d.Tool, All: all, Labels: s.labels()})
	if err == nil && all {
		s.mu.Lock()
		delete(s.db, srv.ID)
		s.mu.Unlock()
		s.setServerError(srv.ID, nil, "")
	}
	return res, err
}

// Importing a vulnerability database (ADR 0074, phase 3), for installs
// that can't download one: an operator uploads Grype's database archive
// (`dock scanning import FILE`), the control plane keeps it in its data
// dir, and each builder imports it as a scan step, so a build or deploy
// still preempts it. A builder records the archive it imported (its
// sha256), so one that joins later, or was offline, imports it too.
// With `[scan] offline`, builders never try to download one.

func (s *Service) importPath() string {
	return filepath.Join(s.d.DataDir, "scan", "database.tar.zst")
}

// Import keeps archive (a Grype database archive) for every builder to
// import at the next quiet minute, replacing one imported before, and
// returns its size and digest. by is who imported it.
func (s *Service) Import(ctx context.Context, archive io.Reader, by string) (size int64, digest string, err error) {
	path := s.importPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 0, "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".import-*")
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, sum), io.LimitReader(archive, node.MaxScanDatabaseArchive+1))
	if err = errors.Join(err, tmp.Close()); err != nil {
		return 0, "", fmt.Errorf("receive the database archive: %w", err)
	}
	switch {
	case n == 0:
		return 0, "", invalid("the database archive is empty; download one from Grype's listing (`grype db list`) on a machine with internet access")
	case n > node.MaxScanDatabaseArchive:
		return 0, "", invalid("the database archive is over %d MB; Grype's is about 200 MB", node.MaxScanDatabaseArchive>>20)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return 0, "", err
	}
	digest = "sha256:" + hex.EncodeToString(sum.Sum(nil))
	if err := s.d.Store.SetScanDatabaseImport(ctx, store.SetScanDatabaseImportParams{ScanDbImport: digest, UpdatedBy: by, UpdatedAt: now()}); err != nil {
		return 0, "", err
	}
	s.mu.Lock()
	s.imported = digest
	s.mu.Unlock()
	s.Kick()
	return n, digest, nil
}

func (s *Service) importDue(builders []store.Server) (store.Server, bool) {
	want := s.Imported()
	if want == "" {
		return store.Server{}, false
	}
	for _, b := range builders {
		if b.ScanDbImport != want {
			return b, true
		}
	}
	return store.Server{}, false
}

func (s *Service) importDatabase(ctx context.Context, srv store.Server) {
	rt := s.d.Host.Runtime(srv.ID)
	if rt == nil {
		return
	}
	want := s.Imported()
	f, err := os.Open(s.importPath())
	if err != nil {
		s.d.Log.Error("open the imported database archive", "err", err)
		return
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return
	}
	db, err := rt.ImportScanDatabase(ctx, node.ScanDatabaseRequest{Images: s.images(), Labels: s.labels()}, f, fi.Size())
	if s.preempted(ctx) || s.d.Ctx.Err() != nil {
		return
	}
	wctx := context.WithoutCancel(ctx)
	if err := s.d.Store.SetServerScanImport(wctx, store.SetServerScanImportParams{ScanDbImport: want, ID: srv.ID}); err != nil {
		s.d.Log.Error("record the builder's import", "server", srv.Name, "err", err)
	}
	if err != nil {
		s.d.Log.Warn("import the vulnerability database", "server", srv.Name, "err", err)
		s.setServerError(srv.ID, srv.ScanDbBuiltAt, "importing the vulnerability database: "+s.d.Host.NodeErr(srv.ID, err).Error())
		return
	}
	s.built(srv.ID, db.Built)
	s.setChecked(srv.ID)
	n, err := s.d.Store.RequeueStaleLiveScans(wctx, new(db.Built.Unix()))
	if err != nil {
		s.d.Log.Error("queue images to match again", "err", err)
		return
	}
	s.d.Log.Info("vulnerability database imported", "server", srv.Name, "built", db.Built, "rematch", n)
}

func invalid(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeValidation, format, args...)
}
