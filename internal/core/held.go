package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/images"
	"github.com/NordTempo/tempoDock/internal/core/repohost"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Deploys into a locked environment wait for approval (ADR 0044). They
// can't be stored as calls: a source upload streams, a GitHub push
// isn't a token's call at all, and an image's tag can move before the
// approval. An image deploy keeps the registry digest its tag named
// when it was asked, and what it would take from the service's staged
// changes (holdImage); approving deploys that digest, and refuses if
// the staged changes differ. A token's `dock deploy` keeps its checked
// archive in the requests directory; a push into an environment locked
// for people too becomes a request naming its commit (a plain lock lets
// pushes through: it is for agents). A newer upload or push of the service replaces the one
// waiting. Approving deploys it like any other.

type heldDeploy struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`

	Upload   string `json:"upload,omitempty"`
	Bytes    int64  `json:"bytes,omitempty"`
	DockToml bool   `json:"dock_toml,omitempty"`

	SHA     string `json:"sha,omitempty"`
	Message string `json:"message,omitempty"`
	Author  string `json:"author,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Branch  string `json:"branch,omitempty"`

	Image         string `json:"image,omitempty"`
	ImageDigest   string `json:"image_digest,omitempty"`
	StagedChanges string `json:"staged_changes,omitempty"`
}

func (h heldDeploy) ref() ServiceRef { return ServiceRef{h.Project, h.Environment, h.Service} }

func (c *Core) requestsDir() string { return filepath.Join(c.cfg.DataDir, "requests") }

func (c *Core) dropUpload(name string) {
	if name == "" {
		return
	}
	if err := os.Remove(filepath.Join(c.requestsDir(), filepath.Base(name))); err != nil && !errors.Is(err, os.ErrNotExist) {
		c.log.Warn("remove held upload", "upload", name, "err", err)
	}
}

func (c *Core) sweepUploads(ctx context.Context) error {
	entries, err := os.ReadDir(c.requestsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	held, err := c.store.ListHeldUploads(ctx)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, h := range held {
		keep[h] = true
	}
	for _, e := range entries {
		if !keep[e.Name()] {
			c.dropUpload(e.Name())
		}
	}
	return nil
}

func (c *Core) holdSource(ctx context.Context, a Actor, le *LockedError, ref ServiceRef, body io.Reader, maxBytes int64) error {
	ss, err := c.loadService(ctx, a.OrgID, ref)
	if err != nil {
		return err
	}
	if ss.svc.ArchivedAt != nil {
		return invalid("service %s is archived", ss)
	}
	done, err := c.beginUpload(ss)
	if err != nil {
		return err
	}
	defer done()
	path, repo, err := c.saveUpload(body, maxBytes)
	if err != nil {
		return err
	}
	st, err := os.Stat(path)
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	if err := os.MkdirAll(c.requestsDir(), 0o700); err != nil {
		_ = os.Remove(path)
		return err
	}
	name := filepath.Base(path)
	if err := os.Rename(path, filepath.Join(c.requestsDir(), name)); err != nil {
		_ = os.Remove(path)
		return err
	}
	args, err := json.Marshal(heldDeploy{Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name,
		Upload: name, Bytes: st.Size(), DockToml: repo != nil})
	if err != nil {
		c.dropUpload(name)
		return err
	}
	r, err := c.fileRequest(ctx, a, le, Call{Via: "source", Op: "deploy-source", Title: "Deploy source", Args: args,
		Reason: reasonOf(ctx), Key: "service " + strconv.FormatInt(ss.svc.ID, 10), Upload: name})
	if err != nil {
		c.dropUpload(name)
		return err
	}
	return le.withRequest(r.ID)
}

func (c *Core) replaySource(ctx context.Context, a Actor, _ string, raw json.RawMessage) (json.RawMessage, error) {
	var h heldDeploy
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, err
	}
	ss, err := c.serviceFor(ctx, a, h.ref(), apitypes.ScopeDeploy, "deploying")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(c.requestsDir(), filepath.Base(h.Upload))
	open := func() (io.ReadCloser, error) { return os.Open(path) }
	rel, err := c.deploySource(ctx, a, ss, open, int64(c.cfg.MaxUploadMB)<<20, releaseSpec{})
	if err != nil {
		return nil, err
	}
	c.audit(ctx, a, "release.deploy", &ss.project, &ss.env, ss.String(), fmt.Sprintf("release %d from source upload", rel.Number))
	out, err := c.toRelease(ctx, ss, rel, false)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func (c *Core) holdPush(ctx context.Context, ss svcScope, conn store.GitConnection) (int64, error) {
	pusher := Actor{Kind: "system", Name: conn.PendingBy, OrgID: ss.project.OrgID}
	if pusher.Name == "" {
		pusher.Name = "github"
	}
	args, err := json.Marshal(heldDeploy{Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name,
		SHA: conn.PendingSha, Message: conn.PendingMessage, Author: conn.PendingAuthor, Repo: conn.Repo, Branch: conn.Branch})
	if err != nil {
		return 0, err
	}
	le := pusher.lockedErr(ss.project, ss.env, "deploying a push")
	call := heldPushCall(ss.svc.ID)
	call.Args = args
	r, err := c.fileRequest(ctx, pusher, le, call)
	return r.ID, err
}

func heldPushCall(serviceID int64) Call {
	return Call{Via: "git", Op: "deploy-commit", Title: "Deploy a push", Key: "service " + strconv.FormatInt(serviceID, 10)}
}

// dropHeldPush ends the request a push of a service waits as, if one does:
// its branch went back to sha, which runs already.
func (c *Core) dropHeldPush(ctx context.Context, serviceID int64, sha string) error {
	ss, err := c.scopeOf(ctx, serviceID)
	if err != nil {
		return err
	}
	call := heldPushCall(serviceID)
	r, err := c.store.GetPendingAccessRequest(ctx, requestFingerprint(Actor{}, call, ss.env.ID, call.Key))
	if err == nil {
		r, err = c.store.SupersedeAccessRequest(ctx, store.SupersedeAccessRequestParams{FinishedAt: new(now()), Comment: "the branch went back to " + repohost.ShortSHA(sha), ID: r.ID})
	}
	if store.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	c.endedRequests(ctx, []store.AccessRequest{r})
	return nil
}

func (c *Core) endHeldPush(ctx context.Context, r store.AccessRequest, why string) {
	if r.Via != "git" {
		return
	}
	raw, err := c.box.Open(r.Args, sealedRequestArgs.AAD(r.Nonce))
	if err != nil {
		c.log.Error("held push status", "request", r.ID, "err", err)
		return
	}
	var h heldDeploy
	if err := json.Unmarshal(raw, &h); err != nil {
		c.log.Error("held push status", "request", r.ID, "err", err)
		return
	}
	es, err := c.requestScope(ctx, r)
	if err != nil {
		return
	}
	ss, err := c.serviceFor(ctx, System.InOrg(r.OrgID), ServiceRef{es.project.Name, es.env.Name, h.Service}, apitypes.ScopeDeploy, "deploying")
	if err != nil {
		return
	}
	conn, err := c.store.GetGitConnectionByService(ctx, ss.svc.ID)
	if err != nil || !conn.PostStatus || conn.Repo != h.Repo {
		return
	}
	c.postGitStatus(ss, conn, store.Release{CommitSha: h.SHA}, "failure", "Not deployed: "+why)
}

func (c *Core) replayGit(ctx context.Context, a Actor, _ string, raw json.RawMessage) (json.RawMessage, error) {
	var h heldDeploy
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, err
	}
	ss, err := c.serviceFor(ctx, a, h.ref(), apitypes.ScopeDeploy, "deploying")
	if err != nil {
		return nil, err
	}
	conn, err := c.store.GetGitConnectionByService(ctx, ss.svc.ID)
	if store.IsNotFound(err) || (err == nil && (conn.Repo != h.Repo || conn.Branch != h.Branch)) {
		return nil, conflict("%s's GitHub source changed since the push; deploy again from the service's page", ss)
	}
	if err != nil {
		return nil, err
	}
	if err := c.queueApproved(ctx, ss, store.SetGitPendingParams{
		PendingSha: h.SHA, PendingMessage: h.Message, PendingAuthor: h.Author, PendingBy: a.Name, ID: conn.ID,
	}); err != nil {
		return nil, err
	}
	c.gitEvent(conn.ID, fmt.Sprintf("push %s: approved, queued", repohost.ShortSHA(h.SHA)))
	c.audit(ctx, a, "git.deploy", &ss.project, &ss.env, ss.String(), fmt.Sprintf("queued %s %s from %s", repohost.ShortSHA(h.SHA), h.Message, h.Repo))
	c.kickGit(ss.svc.ID, true)
	return json.Marshal(map[string]string{"queued": h.SHA})
}

const digestLookupWait = 20 * time.Second

// holdImage pins a deploy of image (the service's image setting, as its
// staged changes leave it, when empty) into a locked environment before
// it is filed: the returned
// LockedError carries the call FileRequest files instead of the refused
// one, with the digest the image's registry names now and the service's
// staged changes the deploy would take along.
func (c *Core) holdImage(ctx context.Context, le *LockedError, ss svcScope, image string) error {
	if image == "" {
		next, err := pendingSettings(ss.svc)
		if err != nil {
			return err
		}
		image = ss.svc.Image
		if next != nil {
			image = next.Image
		}
	}
	if image == "" {
		return invalid("no image given and service %s has no image setting", ss)
	}
	if err := images.ValidateRef(image, c.images.Registry(), &c.pulls); err != nil {
		return err
	}
	image, digest, pinned := strings.Cut(image, "@")
	if !pinned {
		var err error
		if digest, err = c.imageDigest(ctx, ss, image); err != nil {
			return err
		}
	}
	staged, err := stagedFor(ctx, c.store.Queries, ss.svc)
	if err != nil {
		return err
	}
	args, err := json.Marshal(heldDeploy{Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name,
		Image: image, ImageDigest: digest, StagedChanges: staged})
	if err != nil {
		return err
	}
	held := *le
	held.held = args
	return &held
}

func (c *Core) imageDigest(ctx context.Context, ss svcScope, image string) (string, error) {
	srv, err := c.store.GetServer(ctx, ss.env.ServerID)
	if err != nil {
		return "", err
	}
	rt, err := c.runtimeFor(srv.ID)
	if err != nil {
		return "", err
	}
	opts, err := c.pullOptionsFor(ctx, ss.project.OrgID, image, srv)
	if err != nil {
		return "", err
	}
	lctx, cancel := context.WithTimeout(ctx, digestLookupWait)
	defer cancel()
	digest, err := rt.RemoteDigest(lctx, image, opts)
	if err == nil {
		err = images.ValidateRef(image+"@"+digest, "", &c.pulls)
	}
	if err != nil {
		return "", conflict("%s waits for approval as the exact image %s names now, and its registry didn't say which that is (%v); nothing was asked. "+
			"Deploy it by digest (--image name@sha256:...), or, if it is private, an admin adds credentials for its registry with `dock registry login`", ss.envScope, image, err)
	}
	return digest, nil
}

// stagedFor sums up the staged changes a deploy of svc takes along (its
// own: applyPending with only): "none", or their count and a
// fingerprint that changes with any of them.
func stagedFor(ctx context.Context, q *store.Queries, svc store.Service) (string, error) {
	h, n := sha256.New(), 0
	if svc.Staged == "create" {
		n++
		_, _ = fmt.Fprint(h, "create\x00")
	}
	if svc.PendingSettings != nil {
		n++
		_, _ = fmt.Fprintf(h, "settings %s\x00", *svc.PendingSettings)
	}
	vars, err := q.ListVariables(ctx, svc.EnvironmentID)
	if err != nil {
		return "", err
	}
	for _, v := range vars {
		if v.Pending != "" && v.ServiceID != nil && *v.ServiceID == svc.ID {
			n++
			_, _ = fmt.Fprintf(h, "variable %d %s %s %x\x00", v.ID, v.Key, v.Pending, v.PendingValue)
		}
	}
	vols, err := q.ListVolumes(ctx, svc.ID)
	if err != nil {
		return "", err
	}
	for _, v := range vols {
		if v.Pending {
			n++
			_, _ = fmt.Fprintf(h, "volume %d %s %s\x00", v.ID, v.Name, v.MountPath)
		}
	}
	if n == 0 {
		return "none", nil
	}
	return fmt.Sprintf("%d (%x)", n, h.Sum(nil)[:6]), nil
}

func sameStaged(ctx context.Context, q *store.Queries, ss svcScope, want string) error {
	got, err := stagedFor(ctx, q, ss.svc)
	if err != nil || got == want {
		return err
	}
	return conflict("%s's staged changes are not the ones the deploy was asked with, and approving it would take them live; nothing ran. Deploy again to ask anew", ss)
}

func (c *Core) replayImage(ctx context.Context, a Actor, _ string, raw json.RawMessage) (json.RawMessage, error) {
	var h heldDeploy
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, err
	}
	if ss, err := c.loadService(ctx, a.OrgID, h.ref()); err == nil {
		if err := sameStaged(ctx, c.store.Queries, ss, h.StagedChanges); err != nil {
			return nil, err
		}
	}
	ss, err := c.serviceFor(ctx, a, h.ref(), apitypes.ScopeDeploy, "deploying")
	if err != nil {
		return nil, err
	}
	rel, err := c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourceImage, imageRef: h.Image + "@" + h.ImageDigest, staged: h.StagedChanges})
	if err != nil {
		return nil, err
	}
	c.audit(ctx, a, "release.deploy", &ss.project, &ss.env, ss.String(), fmt.Sprintf("release %d from image %s", rel.Number, rel.ImageRef))
	out, err := c.toRelease(ctx, ss, rel, false)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

type reasonKey struct{}

// WithReason returns ctx carrying the caller's reason for its changes.
func WithReason(ctx context.Context, reason string) context.Context {
	return context.WithValue(ctx, reasonKey{}, reason)
}

func reasonOf(ctx context.Context) string {
	r, _ := ctx.Value(reasonKey{}).(string)
	return r
}
