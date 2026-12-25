package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backupmove"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

const defaultBackupPath = "dock-backups"

type backupMoveHost struct{ c *Core }

var _ backupmove.Host = backupMoveHost{}

func (h backupMoveHost) Runtime(serverID int64) node.Runtime { return h.c.connected(serverID) }

func (h backupMoveHost) Audit(ctx context.Context, action, summary string) {
	h.c.audit(ctx, System, action, nil, nil, "backups", summary)
}

func (h backupMoveHost) Switch(ctx context.Context, q *store.Queries, connID int64, path string) error {
	set, err := q.GetBackupSettings(ctx)
	if store.IsNotFound(err) {
		set = store.BackupSetting{ID: 1, KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6, Hour: 3}
	} else if err != nil {
		return err
	}
	set.StorageID, set.StoragePath, set.UpdatedAt = &connID, path, now()
	_, err = q.UpsertBackupSettings(ctx, upsertParams(set))
	return err
}

// MoveBackups moves the backups into a folder (req.Path, default
// dock-backups) of a storage connection (a bucket, an SFTP server or a
// WebDAV folder) and makes it where new backups go. It answers with the
// settings, the move running, and works in the background; backup.moved
// or backup.move_failed is audited at the end. A failure before the
// switch changes nothing but a partial copy in the target, which a new
// move continues. Refused while backups or restores run. Between two
// buckets it needs the same endpoint and keys (restic copies with one
// set). Operators only.
func (c *Core) MoveBackups(ctx context.Context, a Actor, req apitypes.MoveBackupsRequest) (apitypes.BackupSettings, error) {
	if err := a.requirePlatform(BackupsManage, "moving backups"); err != nil {
		return apitypes.BackupSettings{}, err
	}
	path := strings.Trim(strings.TrimSpace(req.Path), "/")
	if path == "" {
		path = defaultBackupPath
	}
	if err := restic.ValidPath(path); err != nil {
		return apitypes.BackupSettings{}, invalid("%v", err)
	}
	conn, err := c.store.GetStorageConnection(ctx, req.Storage)
	if store.IsNotFound(err) {
		return apitypes.BackupSettings{}, notFound("no storage connection named %s; add it with `dock storage add`", req.Storage)
	}
	if err != nil {
		return apitypes.BackupSettings{}, err
	}
	to, err := c.specOf(conn)
	if err != nil {
		return apitypes.BackupSettings{}, err
	}
	if to.Kind != apitypes.StorageS3 {
		if err := c.pitrNeedsBucket(ctx, conn.Name, to.Kind); err != nil {
			return apitypes.BackupSettings{}, err
		}
	}
	set, err := c.backupSettings(ctx)
	if err != nil {
		return apitypes.BackupSettings{}, err
	}
	targetURL := to.repoURL(path)
	if targetURL == set.Repository {
		return apitypes.BackupSettings{}, invalid("backups go to %s already", targetURL)
	}
	cur, err := c.repoOf(ctx, set)
	if err != nil {
		return apitypes.BackupSettings{}, err
	}
	target := to.repo(path, cur.Password)
	sources, err := c.moveSources(ctx, set, cur, to, path)
	if err != nil {
		return apitypes.BackupSettings{}, err
	}

	t := backupmove.Target{Repo: target, ConnID: conn.ID, Name: conn.Name, Path: path}
	if err := c.backupMove.Start(t, sources); err != nil {
		return apitypes.BackupSettings{}, err
	}
	c.audit(ctx, a.platform(), "backup.move", nil, nil, "backups", fmt.Sprintf("started moving the backups from %s to %s", restic.Label(set.Repository), targetURL))
	c.wg.Add(1)
	c.goCaught("moving the backups", func() {
		defer c.wg.Done()
		err := c.backupMove.Run(c.ctx)
		c.backupSched.Kick()
		if err == nil {
			c.pitr.Moved(c.ctx)
		}
	})
	return c.GetBackupSettings(ctx, a, false)
}

func (c *Core) moveSources(ctx context.Context, set store.BackupSetting, cur restic.Repo, to storageSpec, toPath string) ([]backupmove.Source, error) {
	if set.Repository != "" {
		if set.StorageID == nil {
			return nil, invalid("backups go to %s, set before storage connections; restart the daemon so it becomes one, then move", set.Repository)
		}
		conn, err := c.storageByID(ctx, *set.StorageID)
		if err != nil {
			return nil, err
		}
		from, err := c.specOf(conn)
		if err != nil {
			return nil, err
		}
		bothBuckets := from.Kind == apitypes.StorageS3 && to.Kind == apitypes.StorageS3
		if bothBuckets && (!strings.EqualFold(from.Endpoint, to.Endpoint) || from.AccessKeyID != to.AccessKeyID || from.PathStyle != to.PathStyle || from.Region != to.Region) {
			return nil, invalid("moving backups between buckets needs the same endpoint, keys, region and addressing: restic copies with one set of keys")
		}
		samePlace := from.Kind == to.Kind && strings.EqualFold(from.Endpoint, to.Endpoint) && from.Bucket == to.Bucket && from.User == to.User
		if samePlace && nested(set.StoragePath, toPath) {
			return nil, invalid("folder %q and %q in %s contain one another; pick a folder outside the current one", set.StoragePath, toPath, to.where())
		}
		src := backupmove.Source{Label: set.Repository, ServerID: c.localID, Server: c.localName(), From: cur, Prefix: set.StoragePath}
		if from.Kind == apitypes.StorageS3 {
			b := from.bucket()
			src.Bucket = &b
		}
		return []backupmove.Source{src}, nil
	}
	ids, err := c.store.ListLocalBackupServers(ctx)
	if err != nil {
		return nil, err
	}
	if cp, err := c.store.GetControlPlaneBackup(ctx); err == nil && cp.Repository == "" && cp.SnapshotID != "" {
		ids = append(ids, c.localID)
	} else if err != nil && !store.IsNotFound(err) {
		return nil, err
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	out := make([]backupmove.Source, 0, len(ids))
	for _, id := range ids {
		srv, err := c.store.GetServer(ctx, id)
		if err != nil {
			return nil, err
		}
		if c.connected(id) == nil {
			return nil, errf(apitypes.CodeServerOffline, "server %s holds backups and is offline; move once it is back", srv.Name)
		}
		out = append(out, backupmove.Source{ServerID: id, Server: srv.Name, From: restic.Repo{Password: cur.Password}})
	}
	return out, nil
}

func nested(a, b string) bool {
	a, b = strings.Trim(a, "/"), strings.Trim(b, "/")
	if a == "" || b == "" {
		return true
	}
	return strings.HasPrefix(a+"/", b+"/") || strings.HasPrefix(b+"/", a+"/")
}

func (c *Core) backupRepositories(ctx context.Context, current string) ([]apitypes.BackupRepository, error) {
	rows, err := c.store.ListBackupRepositories(ctx)
	if err != nil {
		return nil, err
	}
	type key struct{ repo, server string }
	sums := map[key]*apitypes.BackupRepository{}
	add := func(repo, server string, n int, size int64) {
		if repo != "" {
			server = ""
		}
		k := key{repo, server}
		r := sums[k]
		if r == nil {
			r = &apitypes.BackupRepository{Repository: restic.Label(repo), Server: server, Current: repo == current}
			sums[k] = r
		}
		r.Snapshots += n
		r.Bytes += size
	}
	for _, r := range rows {
		add(r.Repository, r.Server, int(r.Snapshots), r.SizeBytes)
	}
	cp, err := c.store.GetControlPlaneBackup(ctx)
	if err == nil && cp.Status == string(apitypes.BackupSucceeded) && cp.SnapshotID != "" {
		add(cp.Repository, c.localName(), 1, cp.SizeBytes)
	} else if err != nil && !store.IsNotFound(err) {
		return nil, err
	}
	if current != "" {
		add(current, "", 0, 0)
	}
	out := make([]apitypes.BackupRepository, 0, len(sums))
	for _, r := range sums {
		out = append(out, *r)
	}
	sorted.By(out, func(a, b apitypes.BackupRepository) int {
		return cmp.Or(cmp.Compare(a.Repository, b.Repository), cmp.Compare(a.Server, b.Server))
	})
	return out, nil
}

var connectionName = regexp.MustCompile(`[^a-z0-9-]+`)

func (c *Core) convertBackupRepository(ctx context.Context) error {
	s, err := c.store.GetBackupSettings(ctx)
	if store.IsNotFound(err) {
		return nil
	}
	if err != nil || s.StorageID != nil || s.Repository == "" {
		return err
	}
	endpoint, bucket, path, err := restic.ParseS3URL(s.Repository)
	if err != nil {
		return err
	}
	var keys s3Credentials
	if s.Credentials != nil {
		plain, err := c.box.Open(s.Credentials, backupKeysAAD)
		if err != nil {
			return fmt.Errorf("open the backup credentials: %w", err)
		}
		if err := json.Unmarshal(plain, &keys); err != nil {
			return err
		}
	}
	base := strings.Trim(connectionName.ReplaceAllString(strings.ToLower(bucket), "-"), "-")
	base = cmp.Or(base[:min(len(base), 24)], "backups")
	name := base
	for i := 2; ; i++ {
		if _, err := c.store.GetStorageConnection(ctx, name); store.IsNotFound(err) {
			break
		} else if err != nil {
			return err
		}
		name = base + "-" + strconv.Itoa(i)
	}
	sealed, err := c.sealKeys(storageKeys{AccessKeyID: keys.AccessKeyID, SecretAccessKey: keys.SecretAccessKey}, name)
	if err != nil {
		return err
	}
	url := restic.S3URL(endpoint, bucket, path)
	t := now()
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		conn, err := q.CreateStorageConnection(ctx, store.CreateStorageConnectionParams{
			Name: name, Kind: string(apitypes.StorageS3), Endpoint: endpoint, Region: keys.Region, Bucket: bucket,

			PathStyle:   !strings.Contains(endpoint, "amazonaws.com"),
			Credentials: sealed, CreatedAt: t, UpdatedAt: t, UpdatedBy: "system",
		})
		if err != nil {
			return err
		}
		old := s.Repository
		s.StorageID, s.StoragePath = &conn.ID, path
		if _, err := q.UpsertBackupSettings(ctx, upsertParams(s)); err != nil {
			return err
		}
		if url != old {
			if err := q.RelabelBackupRepository(ctx, store.RelabelBackupRepositoryParams{Repository: url, Repository_2: old}); err != nil {
				return err
			}
			return q.RelabelControlPlaneRepository(ctx, store.RelabelControlPlaneRepositoryParams{Repository: url, Repository_2: old})
		}
		return nil
	})
	if err != nil {
		return err
	}
	c.audit(ctx, System, "backup.configure", nil, nil, "backups", fmt.Sprintf("the backup repository %s became storage connection %s", url, name))
	return nil
}
