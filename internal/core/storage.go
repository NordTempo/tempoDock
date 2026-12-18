package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/s3"
	"github.com/NordTempo/tempoDock/internal/storagecheck"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Storage connections (ADR 0034): S3-compatible buckets, SFTP servers and
// WebDAV folders (ADR 2026-12-15-sftp-webdav-backups) defined once, by
// name, and pointed at by what keeps data off the servers' disks: the
// registry (buckets only, platform_settings.registry_storage_id) and the
// backups. Keys and passwords are sealed with c.box and never returned.
// Operators only.

const storageCheckTimeout = 15 * time.Second

type storageKeys struct {
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	Password        string `json:"password,omitempty"`
	PrivateKey      string `json:"private_key,omitempty"`
}

// storageSpec is a storage connection with its keys open.
type storageSpec struct {
	Kind                     apitypes.StorageKind
	Endpoint, Region, Bucket string
	PathStyle                bool
	User, HostKey            string
	storageKeys
}

func (s storageSpec) bucket() s3.Bucket {
	return s3.Bucket{
		Endpoint: s.Endpoint, Region: s.Region, Name: s.Bucket, PathStyle: s.PathStyle,
		AccessKeyID: s.AccessKeyID, SecretAccessKey: s.SecretAccessKey,
	}
}

func (s storageSpec) remote(path string) restic.Remote {
	return restic.Remote{
		Kind: s.Kind, Address: s.Endpoint, User: s.User, Password: s.Password,
		PrivateKey: s.PrivateKey, HostKey: s.HostKey, Path: path,
	}
}

// repoURL names the backup repository in folder path of s.
func (s storageSpec) repoURL(path string) string {
	if s.Kind == apitypes.StorageS3 {
		return restic.S3URL(s.Endpoint, s.Bucket, path)
	}
	return s.remote(path).URL()
}

// repo is the backup repository in folder path of s.
func (s storageSpec) repo(path, password string) restic.Repo {
	if s.Kind != apitypes.StorageS3 {
		return s.remote(path).Repo(password)
	}
	return restic.Repo{
		URL: s.repoURL(path), AccessKeyID: s.AccessKeyID, SecretAccessKey: s.SecretAccessKey,
		Region: s.Region, PathStyle: s.PathStyle, Password: password,
	}
}

// where is how messages name s: the bucket, or the server or folder.
func (s storageSpec) where() string {
	switch s.Kind {
	case apitypes.StorageSFTP:
		return "SFTP server " + s.User + "@" + s.Endpoint
	case apitypes.StorageWebDAV:
		return "WebDAV folder " + s.Endpoint
	default:
		return "bucket " + s.Bucket + " at " + s.Endpoint
	}
}

// ListStorage returns the storage connections, by name.
func (c *Core) ListStorage(ctx context.Context, a Actor) ([]apitypes.Storage, error) {
	if err := a.requirePlatform(PlatformView, "listing storage connections"); err != nil {
		return nil, err
	}
	rows, err := c.store.ListStorageConnections(ctx)
	if err != nil {
		return nil, err
	}
	uses, err := c.storageUses(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.Storage, len(rows))
	for i, r := range rows {
		out[i] = c.toStorage(r, uses)
	}
	return out, nil
}

// CheckStorage checks a storage connection without saving it: that its
// bucket lists or its WebDAV folder signs Dock in. An SFTP server is only
// asked for its host key (the one req's host key names, else the one it
// prefers), never signed in to: Dock sends a password or key only to a
// key someone confirmed, by sending it back when adding the server.
func (c *Core) CheckStorage(ctx context.Context, a Actor, req apitypes.CreateStorageRequest) (apitypes.StorageCheck, error) {
	if err := a.requirePlatform(BackupsManage, "checking storage connections"); err != nil {
		return apitypes.StorageCheck{}, err
	}
	s, err := newStorageSpec(req, req.Kind != apitypes.StorageSFTP)
	if err != nil {
		return apitypes.StorageCheck{}, err
	}
	if s.Kind == apitypes.StorageSFTP {
		ctx, cancel := context.WithTimeout(ctx, storageCheckTimeout)
		defer cancel()
		if s.HostKey, err = c.sftpHostKey(ctx, s, ""); err != nil {
			return apitypes.StorageCheck{}, err
		}
		return storageCheckOf(s), nil
	}
	if err := c.checkStorage(ctx, &s, ""); err != nil {
		return apitypes.StorageCheck{}, err
	}
	return storageCheckOf(s), nil
}

func storageCheckOf(s storageSpec) apitypes.StorageCheck {
	if s.HostKey == "" {
		return apitypes.StorageCheck{}
	}
	k, _ := storagecheck.ParseHostKey(s.HostKey)
	return apitypes.StorageCheck{HostKey: s.HostKey, Fingerprint: storagecheck.Fingerprint(k)}
}

func newStorageSpec(req apitypes.CreateStorageRequest, login bool) (storageSpec, error) {
	s := storageSpec{
		Kind: req.Kind, Endpoint: strings.TrimSpace(req.Endpoint),
		User: strings.TrimSpace(req.User), HostKey: strings.TrimSpace(req.HostKey),
		Password: req.Password, PrivateKey: strings.TrimSpace(req.PrivateKey),
	}
	switch s.Kind {
	case "", apitypes.StorageS3:
		s.Kind = apitypes.StorageS3
		s.Endpoint = strings.TrimRight(s.Endpoint, "/")
		s.Region, s.Bucket = strings.TrimSpace(req.Region), strings.TrimSpace(req.Bucket)
		s.PathStyle = req.PathStyle == nil || *req.PathStyle
		s.AccessKeyID, s.SecretAccessKey = strings.TrimSpace(req.AccessKeyID), strings.TrimSpace(req.SecretAccessKey)
		s.User, s.HostKey, s.Password, s.PrivateKey = "", "", "", ""
	case apitypes.StorageSFTP, apitypes.StorageWebDAV:
	default:
		return s, invalid("kind must be s3, sftp or webdav")
	}
	return s, s.normalize(login)
}

// normalize checks s's fields for its kind and writes an SFTP address as
// host:port. Without login an SFTP server may lack a password or key, as
// asking it for its host key needs neither.
func (s *storageSpec) normalize(login bool) error {
	switch s.Kind {
	case apitypes.StorageSFTP:
		host, port, err := net.SplitHostPort(s.Endpoint)
		if err != nil {
			host, port = s.Endpoint, "22"
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || host == "" || strings.ContainsAny(host, "/@ ") {
			return invalid("%q isn't an SFTP server: give its host, or host:port", s.Endpoint)
		}
		s.Endpoint = net.JoinHostPort(host, port)
		if s.User == "" {
			return invalid("an SFTP server needs a user")
		}
		if (s.Password != "" && s.PrivateKey != "") || (login && s.Password == "" && s.PrivateKey == "") {
			return invalid("an SFTP server needs a password or a private key, one of the two")
		}
	case apitypes.StorageWebDAV:
		s.Endpoint = strings.TrimRight(s.Endpoint, "/")
		if err := storagecheck.ValidWebDAVURL(s.Endpoint); err != nil {
			return invalid("%v", err)
		}
		if s.User == "" || s.Password == "" {
			return invalid("a WebDAV folder needs a user and a password")
		}
		s.HostKey, s.PrivateKey = "", ""
	default:
	}
	return nil
}

// checkStorage checks s as CheckStorage does, and signs in to an SFTP
// server once the host key s has (a key or fingerprint) is pinned; none
// is refused, naming the key the server shows.
func (c *Core) checkStorage(ctx context.Context, s *storageSpec, name string) error {
	if s.Kind == apitypes.StorageS3 {
		return checkBucket(ctx, s.bucket())
	}
	ctx, cancel := context.WithTimeout(ctx, storageCheckTimeout)
	defer cancel()
	if s.Kind == apitypes.StorageWebDAV {
		err := storagecheck.CheckWebDAV(ctx, http.DefaultClient, storagecheck.WebDAV{URL: s.Endpoint, User: s.User, Password: s.Password})
		if err != nil {
			return invalid("%v", err)
		}
		return nil
	}
	key, err := c.sftpHostKey(ctx, *s, name)
	if err != nil {
		return err
	}
	if s.HostKey == "" {
		fp := storagecheck.FingerprintOf(key)
		return invalid("Dock signs in to an SFTP server only once its host key is pinned: it shows %s. Compare it with the one your provider publishes, then give it as the host key (--host-key %s)", fp, storagecheck.ShortFingerprint(fp))
	}
	s.HostKey = key
	_, err = storagecheck.CheckSFTP(ctx, storagecheck.SFTP{
		Address: s.Endpoint, User: s.User, Password: s.Password, PrivateKey: s.PrivateKey, HostKey: s.HostKey,
	})
	if err != nil {
		return c.hostKeyErr(err, name)
	}
	return nil
}

// sftpHostKey asks s's SFTP server for its host key, without signing in:
// the one s's host key (a key or fingerprint) names, else the one it
// prefers.
func (c *Core) sftpHostKey(ctx context.Context, s storageSpec, name string) (string, error) {
	if s.HostKey == "" {
		key, err := storagecheck.ServerHostKey(ctx, s.Endpoint, "")
		if err != nil {
			return "", invalid("%v", err)
		}
		return key, nil
	}
	key, err := storagecheck.PinHostKey(ctx, s.Endpoint, s.HostKey, storagecheck.ServerHostKey)
	if err != nil {
		return "", c.hostKeyErr(err, name)
	}
	return key, nil
}

// hostKeyErr is an SFTP check's err as the API reports it: another key
// than the pinned one is a conflict saying what to do, for connection
// name or (empty) one being added.
func (c *Core) hostKeyErr(err error, name string) error {
	e, ok := errors.AsType[*storagecheck.HostKeyChangedError](err)
	switch {
	case ok && name == "":
		return conflict("the server shows another host key than the one given: %s. Check that it is the right server, then give its key", storagecheck.FingerprintOf(e.Shown))
	case ok:
		return conflict("%v. If the server's key was replaced on purpose, trust the new one with `dock storage set %s --trust-host-key`", e, name)
	}
	return invalid("%v", err)
}

// AddStorage saves a new storage connection after checking it
// (checkStorage).
func (c *Core) AddStorage(ctx context.Context, a Actor, req apitypes.CreateStorageRequest) (apitypes.Storage, error) {
	if err := a.requirePlatform(BackupsManage, "adding storage connections"); err != nil {
		return apitypes.Storage{}, err
	}
	if err := validName("storage connection", req.Name); err != nil {
		return apitypes.Storage{}, err
	}
	s, err := newStorageSpec(req, true)
	if err != nil {
		return apitypes.Storage{}, err
	}
	if _, err := c.store.GetStorageConnection(ctx, req.Name); err == nil {
		return apitypes.Storage{}, conflict("a storage connection named %s exists; pick another name or change it with `dock storage set %s`", req.Name, req.Name)
	} else if !store.IsNotFound(err) {
		return apitypes.Storage{}, err
	}
	if err := c.checkStorage(ctx, &s, ""); err != nil {
		return apitypes.Storage{}, err
	}
	keys, err := c.sealKeys(s.storageKeys, req.Name)
	if err != nil {
		return apitypes.Storage{}, err
	}
	t := now()
	row, err := c.store.CreateStorageConnection(ctx, store.CreateStorageConnectionParams{
		Name: req.Name, Kind: string(s.Kind), Endpoint: s.Endpoint, Region: s.Region, Bucket: s.Bucket, PathStyle: s.PathStyle,
		Username: s.User, HostKey: s.HostKey, Credentials: keys, CreatedAt: t, UpdatedAt: t, UpdatedBy: a.Name,
	})
	if err != nil {
		return apitypes.Storage{}, err
	}
	c.audit(ctx, a.platform(), "storage.create", nil, nil, req.Name, fmt.Sprintf("added storage %s: %s", req.Name, s.where()))
	return c.toStorage(row, nil), nil
}

// UpdateStorage changes a storage connection and checks it again if
// anything but its name changed. While something keeps data in it, the
// place stays (endpoint and bucket, or server and user: the data is
// there; `dock registry migrate` and `dock backup move` move it). New
// keys or addressing for the registry's bucket are written into its
// config, restarting it, so that waits until no build or pull uses the
// registry. A rename touches nothing else: users refer to the connection
// by ID.
func (c *Core) UpdateStorage(ctx context.Context, a Actor, name string, req apitypes.UpdateStorageRequest) (apitypes.Storage, error) {
	if err := a.requirePlatform(BackupsManage, "changing storage connections"); err != nil {
		return apitypes.Storage{}, err
	}
	row, s, err := c.storageByName(ctx, name)
	if err != nil {
		return apitypes.Storage{}, err
	}
	uses, err := c.storageUses(ctx)
	if err != nil {
		return apitypes.Storage{}, err
	}
	if c.regUpkeep.Migrating(row.ID) || c.backupMove.MovingTo(ctx, row.ID) {
		return apitypes.Storage{}, conflict("data is moving to or from %s; change it once the move finishes", name)
	}

	inUse := slices.Contains(uses[row.ID], "registry")
	usedBy := uses[row.ID]

	trim := func(v *string, cut string) *string {
		if v == nil {
			return nil
		}
		s := strings.TrimRight(strings.TrimSpace(*v), cut)
		return &s
	}
	old := s
	patch(&s.Endpoint, trim(req.Endpoint, "/"))
	if s.Kind != apitypes.StorageS3 {
		patch(&s.User, trim(req.User, ""))
		patch(&s.HostKey, trim(req.HostKey, ""))
	} else {
		patch(&s.Region, trim(req.Region, ""))
		patch(&s.Bucket, trim(req.Bucket, ""))
		patch(&s.PathStyle, req.PathStyle)
		patch(&s.AccessKeyID, trim(req.AccessKeyID, ""))
		patch(&s.SecretAccessKey, trim(req.SecretAccessKey, ""))
	}
	switch {
	case req.Password != nil && s.Kind != apitypes.StorageS3:
		s.Password, s.PrivateKey = *req.Password, ""
	case req.PrivateKey != nil && s.Kind == apitypes.StorageSFTP:
		s.Password, s.PrivateKey = "", strings.TrimSpace(*req.PrivateKey)
	}
	if err := s.normalize(true); err != nil {
		return apitypes.Storage{}, err
	}
	if req.TrustHostKey && req.HostKey == nil && s.Kind == apitypes.StorageSFTP {
		ctx, cancel := context.WithTimeout(ctx, storageCheckTimeout)
		defer cancel()
		ask := s
		ask.HostKey = ""
		key, err := c.sftpHostKey(ctx, ask, name)
		if err != nil {
			return apitypes.Storage{}, err
		}
		fp := storagecheck.FingerprintOf(key)
		return apitypes.Storage{}, invalid("trusting a new host key takes the key itself, so Dock never signs in to one nobody saw: the server shows %s. Compare it with your provider's, then give it as the host key (--host-key %s)", fp, storagecheck.ShortFingerprint(fp))
	}
	if len(usedBy) > 0 && (s.Endpoint != strings.TrimRight(old.Endpoint, "/") || s.Bucket != old.Bucket || s.User != old.User) {
		return apitypes.Storage{}, conflict("%s keeps its data in %s; move it elsewhere (`dock registry migrate`, `dock backup move`) before pointing it at another place", strings.Join(usedBy, " and "), name)
	}
	newName := name
	if req.Name != nil && *req.Name != name {
		newName = *req.Name
		if err := validName("storage connection", newName); err != nil {
			return apitypes.Storage{}, err
		}
		if _, err := c.store.GetStorageConnection(ctx, newName); err == nil {
			return apitypes.Storage{}, conflict("a storage connection named %s exists; pick another name", newName)
		} else if !store.IsNotFound(err) {
			return apitypes.Storage{}, err
		}
	}
	changed := s != old || req.TrustHostKey
	if !changed && newName == name {
		return c.toStorage(row, uses), nil
	}
	if changed {
		if err := c.checkStorage(ctx, &s, name); err != nil {
			return apitypes.Storage{}, err
		}
		if inUse {
			release, err := c.regUpkeep.Hold()
			if err != nil {
				return apitypes.Storage{}, err
			}
			defer release()
		}
	}
	// The keys are bound to the name (ADR 0041), so a rename seals them
	// again too.
	keys, err := c.sealKeys(s.storageKeys, newName)
	if err != nil {
		return apitypes.Storage{}, err
	}
	row, err = c.store.UpdateStorageConnection(ctx, store.UpdateStorageConnectionParams{
		Name: newName, Endpoint: s.Endpoint, Region: s.Region, Bucket: s.Bucket, PathStyle: s.PathStyle,
		Username: s.User, HostKey: s.HostKey, Credentials: keys, UpdatedAt: now(), UpdatedBy: a.Name, ID: row.ID,
	})
	if err != nil {
		return apitypes.Storage{}, err
	}
	var did []string
	if newName != name {
		did = append(did, "renamed storage "+name+" to "+newName)
	}
	if changed {
		did = append(did, "changed storage "+newName)
	}
	if s.HostKey != old.HostKey {
		k, _ := storagecheck.ParseHostKey(s.HostKey)
		did = append(did, "trusted host key "+storagecheck.Fingerprint(k))
	}
	c.audit(ctx, a.platform(), "storage.update", nil, nil, newName, strings.Join(did, "; "))
	if changed && inUse && c.reg != nil {
		b := s.bucket()
		if err := c.reg.UseStorage(ctx, &b); err != nil {
			return c.toStorage(row, uses), fmt.Errorf("saved, but the registry didn't take the change (restarting the daemon retries): %w", err)
		}
	}
	return c.toStorage(row, uses), nil
}

// RemoveStorage deletes a storage connection nothing uses. The bucket,
// server or folder and what is in it are left alone.
func (c *Core) RemoveStorage(ctx context.Context, a Actor, name string) error {
	if err := a.requirePlatform(BackupsManage, "removing storage connections"); err != nil {
		return err
	}
	row, err := c.store.GetStorageConnection(ctx, name)
	if store.IsNotFound(err) {
		return notFound("no storage connection named %s; `dock storage` lists them", name)
	}
	if err != nil {
		return err
	}

	if c.regUpkeep.Migrating(row.ID) || c.backupMove.MovingTo(ctx, row.ID) {
		return conflict("data is moving to or from %s; wait for the move to finish", name)
	}
	uses, err := c.storageUses(ctx)
	if err != nil {
		return err
	}
	switch {
	case slices.Contains(uses[row.ID], "registry"):
		return conflict("the registry keeps its images in %s; move them with `dock registry migrate --to local` (or to other storage) first", name)
	case slices.Contains(uses[row.ID], "backups"):
		return conflict("backups go to %s; move them to other storage with `dock backup move` first", name)
	}
	if err := c.store.DeleteStorageConnection(ctx, row.ID); err != nil {
		return err
	}
	c.audit(ctx, a.platform(), "storage.delete", nil, nil, name, "removed storage "+name+" (what it holds is untouched)")
	return nil
}

func (c *Core) storageByName(ctx context.Context, name string) (store.StorageConnection, storageSpec, error) {
	row, err := c.store.GetStorageConnection(ctx, name)
	if store.IsNotFound(err) {
		return row, storageSpec{}, notFound("no storage connection named %s; `dock storage` lists them", name)
	}
	if err != nil {
		return row, storageSpec{}, err
	}
	s, err := c.specOf(row)
	return row, s, err
}

func (c *Core) storageByID(ctx context.Context, id int64) (store.StorageConnection, error) {
	row, err := c.store.GetStorageConnectionByID(ctx, id)
	if store.IsNotFound(err) {
		return row, fmt.Errorf("storage connection %d is gone", id)
	}
	return row, err
}

func (c *Core) specOf(row store.StorageConnection) (storageSpec, error) {
	plain, err := c.box.Open(row.Credentials, sealedStorageKeys.AAD(row.Name))
	if err != nil {
		return storageSpec{}, fmt.Errorf("open the keys of storage %s: %w", row.Name, err)
	}
	var k storageKeys
	if err := json.Unmarshal(plain, &k); err != nil {
		return storageSpec{}, fmt.Errorf("keys of storage %s: %w", row.Name, err)
	}
	return storageSpec{
		Kind: apitypes.StorageKind(row.Kind), Endpoint: row.Endpoint, Region: row.Region, Bucket: row.Bucket,
		PathStyle: row.PathStyle, User: row.Username, HostKey: row.HostKey, storageKeys: k,
	}, nil
}

// bucketOf opens a bucket's connection, for what keeps data in buckets
// only (the registry, point-in-time restore's WAL).
func (c *Core) bucketOf(row store.StorageConnection) (s3.Bucket, error) {
	if err := needBucket(row); err != nil {
		return s3.Bucket{}, err
	}
	s, err := c.specOf(row)
	return s.bucket(), err
}

func needBucket(row store.StorageConnection) error {
	if row.Kind != string(apitypes.StorageS3) {
		return invalid("storage %s is a %s connection and this needs an S3 bucket; add one with `dock storage add`", row.Name, storageKindName(row.Kind))
	}
	return nil
}

func storageKindName(kind string) string {
	if kind == string(apitypes.StorageWebDAV) {
		return "WebDAV"
	}
	return strings.ToUpper(kind)
}

func (c *Core) sealKeys(k storageKeys, name string) ([]byte, error) {
	plain, err := json.Marshal(k)
	if err != nil {
		return nil, err
	}
	return c.box.Seal(plain, sealedStorageKeys.AAD(name))
}

func checkBucket(ctx context.Context, b s3.Bucket) error {
	if err := b.Validate(); err != nil {
		return invalid("%v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, storageCheckTimeout)
	defer cancel()
	err := (&s3.Client{Bucket: b}).Check(ctx)
	if err == nil {
		return nil
	}
	if e, ok := errors.AsType[*s3.Error](err); ok {
		switch e.Code {
		case "NoSuchBucket":
			return invalid("bucket %s doesn't exist at %s; create it in the provider's console first", b.Name, b.Endpoint)
		case "InvalidAccessKeyId", "SignatureDoesNotMatch", "AccessDenied":
			return invalid("%s refused the keys for bucket %s (%s); check the access key, the secret and the region", b.Endpoint, b.Name, e.Code)
		case "AuthorizationHeaderMalformed", "InvalidRegion", "IllegalLocationConstraintException":
			return invalid("%s wants another region for bucket %s (%s); set the region the provider names", b.Endpoint, b.Name, e.Code)
		}
	}
	return invalid("can't list bucket %s at %s: %v; check the endpoint, the bucket and whether it needs path-style addressing", b.Name, b.Endpoint, err)
}

func (c *Core) registryStorageID(ctx context.Context) (*int64, error) {
	id, err := c.store.GetRegistryStorageID(ctx)
	if store.IsNotFound(err) {
		return nil, nil
	}
	return id, err
}

func (c *Core) toStorage(r store.StorageConnection, uses map[int64][]string) apitypes.Storage {
	st := apitypes.Storage{
		Name: r.Name, Kind: apitypes.StorageKind(r.Kind), Endpoint: r.Endpoint, Region: r.Region, Bucket: r.Bucket, PathStyle: r.PathStyle,
		User: r.Username, UsedBy: append([]string{}, uses[r.ID]...), UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy,
	}
	if st.Kind == apitypes.StorageSFTP {
		k, _ := storagecheck.ParseHostKey(r.HostKey)
		st.HostKey = storagecheck.Fingerprint(k)
		st.Auth = "password"
		if s, err := c.specOf(r); err == nil && s.PrivateKey != "" {
			st.Auth = "key"
		}
	}
	return st
}

func (c *Core) storageUses(ctx context.Context) (map[int64][]string, error) {
	uses := map[int64][]string{}
	regID, err := c.registryStorageID(ctx)
	if err != nil {
		return nil, err
	}
	if regID != nil {
		uses[*regID] = append(uses[*regID], "registry")
	}
	set, err := c.store.GetBackupSettings(ctx)
	if err != nil && !store.IsNotFound(err) {
		return nil, err
	}
	if set.StorageID != nil {
		uses[*set.StorageID] = append(uses[*set.StorageID], "backups")
	}
	return uses, nil
}
