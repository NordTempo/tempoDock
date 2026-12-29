package pitr

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/walarchive"
)

const archiverMemoryMB = 128

const archiverPart = "wal"

// ArchiverName is the name of the container that archives svc's WAL.
func ArchiverName(svc scope.Service) string {
	return svc.DockerName(archiverPart)
}

// IsArchiver reports whether container, the name of one of a service's
// containers, is its archiver's (ArchiverName).
func IsArchiver(container string) bool {
	return strings.HasSuffix(container, "_"+archiverPart)
}

// Config is where and with which key database serviceID archives the WAL of
// generation.
func (s *Service) Config(ctx context.Context, serviceID int64, generation string) (walarchive.Config, error) {
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return walarchive.Config{}, err
	}
	if set.StorageID == nil {
		return walarchive.Config{}, datapanel.Errorf(apitypes.CodeValidation, "point-in-time restore needs backups on a storage connection; move them there with `dock backup move --storage NAME`")
	}
	b, err := s.d.Host.Bucket(ctx, *set.StorageID)
	if err != nil {
		return walarchive.Config{}, err
	}
	repo, err := s.d.Host.Repo(ctx, set)
	if err != nil {
		return walarchive.Config{}, err
	}
	archive, err := walarchive.DeriveKey(repo.Password)
	if err != nil {
		return walarchive.Config{}, err
	}

	key, err := walarchive.ServiceKey(archive, serviceID)
	if err != nil {
		return walarchive.Config{}, err
	}
	return walarchive.Config{Bucket: b, Prefix: walarchive.Prefix(set.StoragePath, serviceID, generation), Key: key}, nil
}

// DataVolume is the volume that holds svc's data directory.
func (s *Service) DataVolume(ctx context.Context, svc scope.Service) (store.Volume, error) {
	vols, err := s.d.Store.ListVolumes(ctx, svc.Svc.ID)
	if err != nil {
		return store.Volume{}, err
	}
	for _, v := range vols {
		if v.Name == dbtemplates.Volume && !v.Pending {
			return v, nil
		}
	}
	return store.Volume{}, datapanel.Errorf(apitypes.CodeValidation, "%s has no %s volume yet; deploy it first", svc, dbtemplates.Volume)
}

func (s *Service) archiverSpec(ctx context.Context, svc scope.Service, row store.Pitr) (node.SidecarSpec, error) {
	cfg, err := s.Config(ctx, svc.Svc.ID, row.Generation)
	if err != nil {
		return node.SidecarSpec{}, err
	}
	vol, err := s.DataVolume(ctx, svc)
	if err != nil {
		return node.SidecarSpec{}, err
	}
	return node.SidecarSpec{
		Name: ArchiverName(svc), Image: dbtemplates.JobImage(svc.Svc), Labels: svc.Labels(s.d.Install, 0), Env: cfg.Env(nil),
		Args:    []string{node.DockPath, walarchive.Command, "serve", "/pgdata"},
		Network: svc.Network(), Aliases: []string{ArchiverHost(svc.Svc.ID)},

		Mounts:    []node.Mount{{Volume: vol.DockerName, Path: "/pgdata", ReadOnly: true}},
		Resources: node.Resources{MemoryBytes: archiverMemoryMB << 20, NanoCPUs: 5e8},
		Health: &node.LivenessCheck{
			Port: walarchive.Port, Path: "/health", Interval: 30 * time.Second, Timeout: 5 * time.Second,
			Retries: 3, StartPeriod: 30 * time.Second, StartInterval: 2 * time.Second,
		},
	}, nil
}

func (s *Service) ensureArchiver(ctx context.Context, svc scope.Service, row store.Pitr) error {
	defer s.HoldArchiver(svc.Svc.ID)()
	return s.startArchiver(ctx, svc, row)
}

// KeepArchiver starts svc's archiver, or keeps it running, when
// point-in-time restore is on for it.
func (s *Service) KeepArchiver(ctx context.Context, svc scope.Service) (row store.Pitr, on bool, err error) {
	defer s.HoldArchiver(svc.Svc.ID)()
	row, err = s.d.Store.GetPITR(ctx, svc.Svc.ID)
	if err != nil || !row.Enabled || !s.On(svc.Svc.ID) {
		return row, false, nil
	}
	return row, true, s.startArchiver(ctx, svc, row)
}

func (s *Service) startArchiver(ctx context.Context, svc scope.Service, row store.Pitr) error {
	rt, err := s.d.Host.Runtime(svc.Env.ServerID)
	if err != nil {
		return err
	}
	spec, err := s.archiverSpec(ctx, svc, row)
	if err != nil {
		return err
	}
	if err := rt.EnsureNetwork(ctx, spec.Network, node.Labels{ControlPlane: s.d.Install, Project: spec.Labels.Project, Environment: spec.Labels.Environment}); err != nil {
		return s.d.Host.NodeErr(svc.Env.ServerID, err)
	}
	if err := s.d.Jobs.EnsureImage(ctx, svc.Env.ServerID, rt, spec.Image); err != nil {
		return err
	}
	if err := rt.EnsureSidecar(ctx, spec); err != nil {
		return fmt.Errorf("start the WAL archiver: %w", s.d.Host.NodeErr(svc.Env.ServerID, err))
	}
	if row.ServerID != nil && *row.ServerID != svc.Env.ServerID {
		s.removeArchiverFrom(ctx, svc, *row.ServerID)
	}
	if row.ServerID == nil || *row.ServerID != svc.Env.ServerID {
		return s.d.Store.SetPITRServer(ctx, store.SetPITRServerParams{ServerID: &svc.Env.ServerID, ServiceID: svc.Svc.ID})
	}
	return nil
}

func (s *Service) removeArchiverFrom(ctx context.Context, svc scope.Service, serverID int64) {
	rt, err := s.d.Host.Runtime(serverID)
	if err == nil {
		err = rt.RemoveSidecar(ctx, ArchiverName(svc), svc.Labels(s.d.Install, 0))
	}
	if err != nil {
		s.d.Log.Warn("remove the WAL archiver", "service", svc.String(), "server", serverID, "err", err)
	}
}

func (s *Service) removeArchiver(ctx context.Context, svc scope.Service) {
	defer s.HoldArchiver(svc.Svc.ID)()
	row, err := s.d.Store.GetPITR(ctx, svc.Svc.ID)
	if err != nil || row.ServerID == nil {
		return
	}
	s.removeArchiverFrom(ctx, svc, *row.ServerID)
	if err := s.d.Store.SetPITRServer(ctx, store.SetPITRServerParams{ServerID: nil, ServiceID: svc.Svc.ID}); err != nil {
		s.d.Log.Warn("record the WAL archiver removed", "service", svc.String(), "err", err)
	}
}

func (s *Service) archiverStatus(ctx context.Context, svc scope.Service) (walarchive.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rt, err := s.d.Host.Runtime(svc.Env.ServerID)
	if err != nil {
		return walarchive.Status{}, err
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return rt.Dial(ctx, node.DialRequest{ContainerID: ArchiverName(svc), Port: walarchive.Port})
		},
		DisableKeepAlives: true,
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://archiver/status", nil)
	if err != nil {
		return walarchive.Status{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return walarchive.Status{}, fmt.Errorf("the WAL archiver doesn't answer: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var st walarchive.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return walarchive.Status{}, fmt.Errorf("the WAL archiver's status: %w", err)
	}
	return st, nil
}

// ArchiverEvent raises or resolves a database's alert as its archiver on
// serverID turns unhealthy or healthy.
func (s *Service) ArchiverEvent(ctx context.Context, serverID int64, ev node.ContainerEvent) {
	if ev.Action != "health_status" {
		return
	}
	id, err := strconv.ParseInt(ev.Labels.Service, 10, 64)
	if err != nil {
		return
	}
	svc, err := s.d.Host.Service(ctx, id)
	if err != nil || svc.Env.ServerID != serverID {
		return
	}
	if !s.On(id) && !s.Leaving(id) {
		return
	}
	switch ev.Health {
	case node.HealthHealthy:
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: AlertKey(svc), Resolve: true})
	case node.HealthUnhealthy:
		problem := "its archiver's health check fails"
		if st, err := s.archiverStatus(ctx, svc); err != nil {
			problem = err.Error()
		} else if st.Problem != "" {
			problem = st.Problem
		}
		s.d.Alerts.Signal(ctx, alert(svc, problem))
	}
}

// AlertKey is the key of the alert that svc's archiving is behind.
func AlertKey(svc scope.Service) string {
	return "pitr:service:" + strconv.FormatInt(svc.Svc.ID, 10)
}

func alert(svc scope.Service, problem string) alerts.Signal {
	return alerts.Signal{
		Key: AlertKey(svc), ServiceID: svc.Svc.ID, ProjectID: svc.Project.ID, Kind: apitypes.AlertBackupFailed, Severity: apitypes.SeverityWarning,
		Title: "Archiving of " + svc.String() + " is behind",
		Message: fmt.Sprintf("Point-in-time archiving of %s is behind: %s. Postgres keeps every WAL file it couldn't archive, so its disk fills until archiving catches up; "+
			"fix the backup storage, or turn point-in-time restore off (`dock backup pitr off`), which restarts it without archiving and frees the space.",
			svc.Svc.Name, strings.TrimRight(problem, ". ")),
		Command: "dock backup list " + svc.Flags(),
		Project: svc.Project.Name, Environment: svc.Env.Name, Service: svc.Svc.Name,
	}
}

// TwiceKey is the key of the alert that svc's archive holds two histories,
// so nothing restores from it.
func TwiceKey(svc scope.Service) string {
	return "pitr-twice:service:" + strconv.FormatInt(svc.Svc.ID, 10)
}

func (s *Service) signalTwice(ctx context.Context, svc scope.Service, generation string, twice error) {
	defer s.HoldTurn(svc.Svc.ID)()
	row, err := s.d.Store.GetPITR(ctx, svc.Svc.ID)
	if err != nil {
		return
	}
	if twice == nil || !row.Enabled || row.Generation != generation {
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: TwiceKey(svc), Resolve: true})
		return
	}
	s.d.Alerts.Signal(ctx, alerts.Signal{
		Key: TwiceKey(svc), ServiceID: svc.Svc.ID, ProjectID: svc.Project.ID, Kind: apitypes.AlertBackupFailed, Severity: apitypes.SeverityCritical,
		Title: svc.String() + " can't be restored to a point in time",
		Message: fmt.Sprintf("The archive of %s holds two histories (%v), so no time in it can be restored. Its daily backups aren't affected. "+
			"Turn point-in-time restore off and on again (`dock backup pitr off`, then `on`) to start a new archive; each restarts the database.", svc.Svc.Name, twice),
		Command: "dock backup list " + svc.Flags(),
		Project: svc.Project.Name, Environment: svc.Env.Name, Service: svc.Svc.Name,
	})
}
