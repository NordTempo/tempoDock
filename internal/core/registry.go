package core

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/images"
	"github.com/NordTempo/tempoDock/internal/core/registryupkeep"
	"github.com/NordTempo/tempoDock/internal/s3"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Registry is the platform registry as core uses it (ADR 0014 section 4
// and its amendment): CNCF Distribution on the control plane, which every
// server reaches as Host() (127.0.0.1:5000, through the node link on
// remote servers). Core mints a token per pull and push; no server holds
// registry credentials. registry.Platform implements it; nil in
// Options.Registry means there is no registry, and single-server installs
// build and run images locally as before.
type Registry interface {
	// Host is the registry's host:port in image references, the same on
	// every server.
	Host() string
	// Token mints a short-lived token for one repository, for subject
	// (e.g. "server homelab"): push and pull access for a build's push
	// (valid for registry.PushTokenTTL), else pull only.
	Token(subject, repo string, push bool) string
	// Digest returns the manifest digest (sha256:...) repo:tag points at.
	Digest(ctx context.Context, repo, tag string) (string, error)
	// Prune deletes the manifests whose digest isn't in keep and returns
	// how many it deleted, and the tags or manifests it skipped because
	// it couldn't read or delete them (each error names one); err only
	// when it couldn't prune at all.
	Prune(ctx context.Context, keep []string) (deleted int, skipped []error, err error)
	// GarbageCollect removes blobs no manifest references any more. The
	// registry is stopped while it runs, so core calls it only when no
	// build or pull uses the registry, and ends ctx when one waits: it
	// stops early (what it left goes next time) and returns once the
	// registry answers again.
	GarbageCollect(ctx context.Context) error
	// Stored returns the size of the registry's blobs, on disk or in its
	// bucket.
	Stored(ctx context.Context) (int64, error)
	// UseStorage points the registry at bucket (nil: the control plane's
	// disk), rewriting its config and restarting it if that changed.
	UseStorage(ctx context.Context, bucket *s3.Bucket) error
	// Migrate copies the registry's images to to (nil: the disk) while it
	// serves them read-only, calls commit once the copy is checked, and
	// then switches the registry over. Before commit, a failure leaves
	// the registry as it was. The source is left for Drop. owner (the
	// install ID) marks the copy in a bucket, so a later migration can
	// tell its own leftovers from another Dock's registry.
	Migrate(ctx context.Context, to *s3.Bucket, owner string, commit func() error) (objects int, bytes int64, err error)
	// Drop deletes the registry's data from storage it no longer uses.
	Drop(ctx context.Context, storage *s3.Bucket) error
	// PushStarted marks a build's push to the registry as running until
	// done is called: meanwhile the storage gateway reports blobs stuck in
	// the bucket missing, so the push uploads them again (ADR 0084).
	PushStarted() (done func())
	// Bucket is the bucket's health and the spool pushes land in, nil
	// when the images are on the control plane's disk (ADR 0084).
	Bucket() *apitypes.RegistryBucket
}

// GetRegistry describes the platform registry for the console: its size,
// how pruning went since the daemon started, and the services keeping
// images in it, in one query. Operators only.
func (c *Core) GetRegistry(ctx context.Context, a Actor) (apitypes.Registry, error) {
	if err := a.requirePlatform(PlatformView, "reading the registry"); err != nil {
		return apitypes.Registry{}, err
	}
	return c.registryInfo(ctx)
}

func (c *Core) registryInfo(ctx context.Context) (apitypes.Registry, error) {
	if c.reg == nil {
		return apitypes.Registry{Services: []apitypes.RegistryService{}}, nil
	}
	rows, err := c.store.ListRegistryServices(ctx, int64(c.images.KeepReleases()))
	if err != nil {
		return apitypes.Registry{}, err
	}

	bucket := c.reg.Bucket()
	var stored int64
	if bucket == nil || bucket.State != "failing" {
		sctx, cancel := context.WithTimeout(ctx, storedTimeout)
		stored, err = c.reg.Stored(sctx)
		cancel()
		if err != nil {
			c.log.Debug("registry size", "err", err)
		}
	}
	out := apitypes.Registry{
		Enabled:      true,
		Host:         c.reg.Host(),
		StoredBytes:  stored,
		Bucket:       bucket,
		KeepReleases: c.images.KeepReleases(),
		Services:     make([]apitypes.RegistryService, len(rows)),
	}
	for i, r := range rows {
		out.Services[i] = apitypes.RegistryService{
			Project: r.Project, Environment: r.Environment, Service: r.Service,
			Repository: fmt.Sprintf("%s%d_e%d_s%d", images.TagPrefix, r.ProjectID, r.EnvironmentID, r.ServiceID),
			Archived:   r.ArchivedAt != nil,
			Kept:       int(r.Kept),
			Newest:     r.Newest,
			Active:     r.ActiveNumber,
		}
	}
	c.regUpkeep.Report(&out)

	if out.Storage, err = c.registryStorageName(ctx); err != nil {
		return apitypes.Registry{}, err
	}
	return out, nil
}

// PruneRegistry starts a registry prune now, whenever the last one ran:
// the images no release keeps are deleted and their layers collected
// (the registry stops for those seconds). It answers with the registry,
// pruning; registry.pruned or registry.prune_failed is audited when it
// ends. Refused while builds or pulls use the registry. Operators only.
func (c *Core) PruneRegistry(ctx context.Context, a Actor) (apitypes.Registry, error) {
	if err := a.requirePlatform(RegistryManage, "pruning the registry"); err != nil {
		return apitypes.Registry{}, err
	}
	if c.reg == nil {
		return apitypes.Registry{}, invalid("this Dock has no registry; images stay on the server that built them")
	}
	var info apitypes.Registry
	var infoErr error
	if err := c.regUpkeep.Prune(func() {
		c.audit(ctx, a.platform(), "registry.prune", nil, nil, "registry", "started a registry prune")
		info, infoErr = c.registryInfo(ctx)
	}); err != nil {
		return apitypes.Registry{}, err
	}
	return info, infoErr
}

// MigrateRegistry moves the registry's images to other storage (ADR
// 0034): to "local" is the control plane's disk, to "s3" a storage
// connection (req.Storage, or the only one). It answers with the
// registry, migrating, and copies in the background: the registry serves
// the images read-only meanwhile, and builds and pulls wait for it, like
// they do for a prune. registry.migrated or registry.migrate_failed is
// audited when it ends; the old copy is deleted once the registry runs
// on the new one. Refused while builds or pulls use the registry.
// Operators only.
func (c *Core) MigrateRegistry(ctx context.Context, a Actor, req apitypes.MigrateRegistryRequest) (apitypes.Registry, error) {
	if err := a.requirePlatform(RegistryManage, "moving the registry's images"); err != nil {
		return apitypes.Registry{}, err
	}
	if c.reg == nil {
		return apitypes.Registry{}, invalid("this Dock has no registry; images stay on the server that built them")
	}
	var to registryupkeep.End
	switch req.To {
	case "local":
		to = registryupkeep.End{Name: "local"}
	case "s3":
		row, err := c.pickStorage(ctx, req.Storage)
		if err != nil {
			return apitypes.Registry{}, err
		}
		b, err := c.bucketOf(row)
		if err != nil {
			return apitypes.Registry{}, err
		}
		to = registryupkeep.End{Name: row.Name, ID: &row.ID, Bucket: &b}
	default:
		return apitypes.Registry{}, invalid("to must be local or s3")
	}

	var info apitypes.Registry
	var infoErr error
	if err := c.regUpkeep.Migrate(ctx, to, a.Name, func(from registryupkeep.End) {
		c.audit(ctx, a.platform(), "registry.migrate", nil, nil, "registry", fmt.Sprintf("started moving the registry's images from %s to %s", from.Name, to.Name))
		info, infoErr = c.registryInfo(ctx)
	}); err != nil {
		return apitypes.Registry{}, err
	}
	return info, infoErr
}

const registryBucketRoot = "dock-registry"

func (c *Core) registryEnd(ctx context.Context, id *int64) (registryupkeep.End, error) {
	if id == nil {
		return registryupkeep.End{Name: "local"}, nil
	}
	rows, err := c.store.ListStorageConnections(ctx)
	if err != nil {
		return registryupkeep.End{}, err
	}
	for _, r := range rows {
		if r.ID == *id {
			b, err := c.bucketOf(r)
			return registryupkeep.End{Name: r.Name, ID: id, Bucket: &b}, err
		}
	}
	return registryupkeep.End{}, fmt.Errorf("the registry's storage connection %d is gone", *id)
}

func (c *Core) pickStorage(ctx context.Context, name string) (store.StorageConnection, error) {
	if name != "" {
		row, err := c.store.GetStorageConnection(ctx, name)
		if store.IsNotFound(err) {
			return row, notFound("no storage connection named %s; `dock storage` lists them", name)
		}
		if err == nil {
			err = needBucket(row)
		}
		return row, err
	}
	rows, err := c.store.ListStorageConnections(ctx)
	if err != nil {
		return store.StorageConnection{}, err
	}
	rows = slices.DeleteFunc(rows, func(r store.StorageConnection) bool { return r.Kind != string(apitypes.StorageS3) })
	switch len(rows) {
	case 0:
		return store.StorageConnection{}, invalid("there is no S3 bucket connection yet; add the bucket with `dock storage add` first")
	case 1:
		return rows[0], nil
	}
	return store.StorageConnection{}, invalid("there are %d bucket connections; name one with --storage", len(rows))
}

func (c *Core) registryStorageName(ctx context.Context) (string, error) {
	id, err := c.registryStorageID(ctx)
	if err != nil || id == nil {
		return "local", err
	}
	end, err := c.registryEnd(ctx, id)
	return end.Name, err
}

// RegistryBucket returns the bucket the registry keeps its images in, nil
// while they are on the control plane's disk. `dock admin
// registry-config` renders the registry's config with it.
func (c *Core) RegistryBucket(ctx context.Context) (*s3.Bucket, error) {
	id, err := c.registryStorageID(ctx)
	if err != nil {
		return nil, err
	}
	end, err := c.registryEnd(ctx, id)
	return end.Bucket, err
}

func (c *Core) applyRegistryStorage(ctx context.Context) {
	if c.reg == nil {
		return
	}
	b, err := c.RegistryBucket(ctx)
	if err == nil {
		err = c.reg.UseStorage(ctx, b)
	}
	if err != nil {
		c.log.Error("registry storage", "err", err)
	}
}

// InstallRegistryStorage is install.sh's way to keep a new registry's
// images in a bucket (`dock admin registry-storage`): it saves the
// connection (adding it, or updating the one with the same name) and
// points the registry at it. Images already on disk would be left
// behind, so install.sh only calls it while the storage dir is empty; a
// registry already using another connection is refused. The daemon
// applies it when it starts.
func (c *Core) InstallRegistryStorage(ctx context.Context, a Actor, req apitypes.CreateStorageRequest) (apitypes.Storage, error) {
	if err := a.requirePlatform(RegistryManage, "setting the registry's storage"); err != nil {
		return apitypes.Storage{}, err
	}
	regID, err := c.registryStorageID(ctx)
	if err != nil {
		return apitypes.Storage{}, err
	}
	row, err := c.store.GetStorageConnection(ctx, req.Name)
	var st apitypes.Storage
	switch {
	case regID != nil && (err != nil || *regID != row.ID):
		if err == nil || store.IsNotFound(err) {
			err = conflict("the registry already keeps its images in another storage connection; move them with `dock registry migrate`")
		}
	case store.IsNotFound(err):
		st, err = c.AddStorage(ctx, a, req)
	case err != nil:
	default:
		st, err = c.UpdateStorage(ctx, a, req.Name, apitypes.UpdateStorageRequest{
			Endpoint: &req.Endpoint, Region: &req.Region, Bucket: &req.Bucket, PathStyle: req.PathStyle,
			AccessKeyID: &req.AccessKeyID, SecretAccessKey: &req.SecretAccessKey,
		})
	}
	if err != nil {
		return apitypes.Storage{}, err
	}
	row, err = c.store.GetStorageConnection(ctx, req.Name)
	if err != nil {
		return apitypes.Storage{}, err
	}
	if regID == nil || *regID != row.ID {

		b, err := c.bucketOf(row)
		if err != nil {
			return apitypes.Storage{}, err
		}
		used, err := (&s3.Client{Bucket: b}).HasPrefix(ctx, registryBucketRoot+"/")
		if err != nil {
			return apitypes.Storage{}, invalid("can't list bucket %s: %v", b.Name, err)
		}
		if used {
			return apitypes.Storage{}, conflict("bucket %s already holds registry data under %s/, maybe another Dock's; use another bucket, or empty that folder", b.Name, registryBucketRoot)
		}
		if err := c.store.SetRegistryStorage(ctx, store.SetRegistryStorageParams{RegistryStorageID: &row.ID, UpdatedBy: a.Name, UpdatedAt: now()}); err != nil {
			return apitypes.Storage{}, err
		}
		c.audit(ctx, a.platform(), "registry.storage", nil, nil, "registry", "the registry keeps its images in "+req.Name)
	}
	st.UsedBy = []string{"registry"}
	return st, nil
}

const storedTimeout = 5 * time.Second

// RegistryBucketChanged raises, updates or resolves the platform alert
// for the registry's bucket when the storage gateway's view of it
// changes (ADR 0084). No timer checks it; the gateway calls this on its
// transitions.
func (c *Core) RegistryBucketChanged(ctx context.Context, b *apitypes.RegistryBucket) {
	c.regUpkeep.BucketChanged(ctx, b)
}

// upkeepHost is core as registryupkeep.Host.
type upkeepHost struct{ c *Core }

var _ registryupkeep.Host = upkeepHost{}

func (h upkeepHost) Storage(ctx context.Context) (registryupkeep.End, error) {
	id, err := h.c.registryStorageID(ctx)
	if err != nil {
		return registryupkeep.End{}, err
	}
	return h.c.registryEnd(ctx, id)
}

func (h upkeepHost) ConnectionFailing(ctx context.Context, key, conn, title, msg, command string) {
	h.c.connectionFailed(ctx, key, conn, title, msg, command)
}

func (h upkeepHost) ConnectionWorks(ctx context.Context, key string) { h.c.connectionWorks(ctx, key) }

func (h upkeepHost) Audit(ctx context.Context, action, summary string) {
	h.c.audit(ctx, System, action, nil, nil, "registry", summary)
}
