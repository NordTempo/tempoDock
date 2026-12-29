package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/oneline"
	"github.com/NordTempo/tempoDock/internal/core/repohost"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/store"
)

// GitHub push-to-deploy (ADR 0018). A service connects a repository,
// branch and optional subdirectory. GitHub posts every push to the
// connection's webhook (git_hook.go); a push to the branch is queued on
// the connection (pending_*), replacing any older queued push, and the
// service's git worker turns it into a source release: it fetches the
// commit's tarball from GitHub (git_github.go), re-roots it at the
// subdirectory (git_tar.go) and hands it to the same pipeline as `dock
// deploy`. A running deploy is never cancelled; the push waits for it.
//
// A connection either has its own webhook and optional token (mode
// webhook), or goes through the install's GitHub App (mode app, ADR 0031,
// github_app.go): the App's one webhook delivers every push and its
// installation tokens read the repository.

const gitHookPath = "/hooks/github/"

// hostHookPath is where GitLab and Gitea deliver: the same listener, by
// a name that doesn't say GitHub.
const hostHookPath = "/hooks/git/"

const (
	gitRetryDelay = 10 * time.Second

	// gitFetchTimeout bounds reading a commit's archive.
	gitFetchTimeout = 10 * time.Minute
)

type gitState struct {
	mu      sync.Mutex
	workers map[int64]*gitWorker

	eventMu sync.Mutex

	limit    *httpkit.Limiter
	appLimit *httpkit.Limiter
	badLimit *httpkit.Limiter
	github   repohost.GitHub
	app      githubAppState
	// hosts guards hostClient, which reads GitLab and Gitea hosts.
	hosts      egress.Guard
	hostClient *http.Client

	statusMu   sync.Mutex
	statusTail map[int64]chan struct{}
}

type gitWorker struct {
	again bool

	sha    string
	cancel context.CancelFunc
}

func newGitState() gitState {
	return gitState{
		workers:    map[int64]*gitWorker{},
		statusTail: map[int64]chan struct{}{},

		limit:    httpkit.NewLimiter(30, 2*time.Second),
		appLimit: httpkit.NewLimiter(120, 500*time.Millisecond),
		badLimit: httpkit.NewLimiter(10, 6*time.Second),
		app:      newGitHubAppState(),
	}
}

var (
	repoRe   = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$`)
	branchRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,255}$`)
	dirRe    = regexp.MustCompile(`^[A-Za-z0-9._ @+-]+(/[A-Za-z0-9._ @+-]+)*$`)
)

func validGitTarget(repo, branch, dir string) (string, string, string, error) {
	repo = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(repo), "https://github.com/"), ".git")
	if !repoRe.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
		return "", "", "", invalid("%q is not a GitHub repository; use owner/name, e.g. acme/shop", repo)
	}
	branch, dir, err := validBranchDir(branch, dir)
	return repo, branch, dir, err
}

func validBranchDir(branch, dir string) (string, string, error) {
	branch = strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/")
	if !branchRe.MatchString(branch) || strings.Contains(branch, "..") || strings.HasPrefix(branch, "/") ||
		strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".lock") {
		return "", "", invalid("%q is not a valid branch name", branch)
	}
	dir = strings.Trim(strings.TrimSpace(dir), "/")
	if dir == "." {
		dir = ""
	}
	if dir != "" {
		if !dirRe.MatchString(dir) {
			return "", "", invalid("%q is not a valid subdirectory; use a relative path like apps/web", dir)
		}
		for part := range strings.SplitSeq(dir, "/") {
			if part == "." || part == ".." {
				return "", "", invalid("subdirectory %q may not contain . or ..", dir)
			}
		}
	}
	return branch, dir, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// GitStatus returns a service's GitHub source, if any. Scope: read.
func (c *Core) GitStatus(ctx context.Context, a Actor, ref ServiceRef) (apitypes.GitSource, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "reading the GitHub source")
	if err != nil {
		return apitypes.GitSource{}, err
	}
	out := apitypes.GitSource{HooksReady: c.hooksHost() != "", SameRepo: []apitypes.GitSibling{}, Skipped: []apitypes.GitSkip{}}
	insts, err := c.store.ListOrgGitHubInstallations(ctx, ss.project.OrgID)
	if err != nil {
		return out, err
	}
	out.AppReady = len(insts) > 0
	conn, err := c.store.GetGitConnectionByService(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	gc := c.toGitConnection(conn)
	out.Connection = &gc
	skips, err := c.store.ListGitSkips(ctx, conn.ID)
	if err != nil {
		return out, err
	}
	out.Skipped = toGitSkips(skips)

	out.HooksHint = c.hooksHint()
	conns, err := c.store.ListEnvGitConnections(ctx, ss.env.ID)
	if err != nil {
		return out, err
	}
	svcs, err := c.store.ListServices(ctx, ss.env.ID)
	if err != nil {
		return out, err
	}
	for _, other := range conns {
		i := slices.IndexFunc(svcs, func(s store.Service) bool { return s.ID == other.ServiceID })
		same := (conn.RepoID != 0 && other.RepoID == conn.RepoID) ||
			(strings.EqualFold(other.Repo, conn.Repo) && other.Provider == conn.Provider && other.HostUrl == conn.HostUrl)
		if other.ServiceID != conn.ServiceID && same && i >= 0 && svcs[i].ArchivedAt == nil {
			out.SameRepo = append(out.SameRepo, apitypes.GitSibling{Service: svcs[i].Name, Branch: other.Branch, Dir: other.Dir})
		}
	}
	return out, nil
}

func (c *Core) hooksHint() string {
	if c.hooksHost() != "" {
		return ""
	}
	return "No public address for pushes to be delivered to: set Dock's public address with `dock address set <hostname>` (or [hooks] public_host in config.toml)."
}

func (c *Core) toGitConnection(conn store.GitConnection) apitypes.GitConnection {
	out := apitypes.GitConnection{
		Mode: apitypes.GitModeWebhook, Provider: apitypes.GitProvider(conn.Provider), Host: cmp.Or(conn.HostUrl, "https://github.com"), Repo: conn.Repo, Branch: conn.Branch, Dir: conn.Dir, Watch: watchList(conn.Watch), TokenSet: len(conn.Token) > 0, Status: conn.PostStatus,
		WebhookURL: c.connHookURL(conn), LastEvent: conn.LastEvent, LastEventAt: conn.LastEventAt, LastPushAt: conn.LastPushAt,
		CreatedBy: conn.CreatedBy, CreatedAt: conn.CreatedAt,
	}
	if conn.InstallationID != 0 {
		out.Mode, out.WebhookURL = apitypes.GitModeApp, ""
	}
	if conn.PendingSha != "" {
		out.Pending = &apitypes.Commit{SHA: conn.PendingSha, Message: conn.PendingMessage, Author: conn.PendingAuthor}
	}
	return out
}

func (c *Core) hookURL(hookID string) string { return c.hookAt(gitHookPath, hookID) }

// connHookURL is where a webhook connection's host delivers: GitLab and
// Gitea to /hooks/git/, which the same listener serves.
func (c *Core) connHookURL(conn store.GitConnection) string {
	if apitypes.GitProvider(conn.Provider) != apitypes.GitHub {
		return c.hookAt(hostHookPath, conn.HookID)
	}
	return c.hookURL(conn.HookID)
}

func (c *Core) hookAt(path, hookID string) string {
	host := c.hooksHost()
	if host == "" {
		return ""
	}
	return c.controlURL(host) + path + hookID
}

// GitConnect connects a service to a repository and branch on GitHub,
// GitLab or a Gitea or Forgejo (parseGitRepo), or changes its
// connection. Through the GitHub App, the repository must be readable by
// an installation assigned to the service's org. With a webhook, a new
// connection (or RotateSecret, a switch from the App or to another host)
// gets a new webhook URL and secret, returned once. Scope: deploy.
func (c *Core) GitConnect(ctx context.Context, a Actor, ref ServiceRef, req apitypes.GitConnectRequest) (apitypes.GitConnectResult, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "connecting a GitHub repository")
	if err != nil {
		return apitypes.GitConnectResult{}, err
	}
	return c.connectGit(ctx, a, ss, req, nil)
}

type appRepoTarget struct {
	installationID int64
	repo           repohost.Repo

	branch string
}

func (c *Core) connectGit(ctx context.Context, a Actor, ss svcScope, req apitypes.GitConnectRequest, pre *appRepoTarget) (apitypes.GitConnectResult, error) {
	if ss.svc.ArchivedAt != nil {
		return apitypes.GitConnectResult{}, invalid("service %s is archived", ss)
	}
	old, err := c.store.GetGitConnectionByService(ctx, ss.svc.ID)
	exists := err == nil
	if err != nil && !store.IsNotFound(err) {
		return apitypes.GitConnectResult{}, err
	}
	var prev *store.GitConnection
	if exists {
		prev = &old
	}
	where, err := c.parseGitRepo(req, prev)
	if err != nil {
		return apitypes.GitConnectResult{}, err
	}
	var repo, branch, dir string
	if where.provider == apitypes.GitHub {
		repo, branch, dir, err = validGitTarget(where.repo, req.Branch, req.Dir)
	} else {
		repo = where.repo
		branch, dir, err = validBranchDir(req.Branch, req.Dir)
	}
	if err != nil {
		return apitypes.GitConnectResult{}, err
	}
	watch := old.Watch
	if req.Watch != nil {
		w, err := validWatch(*req.Watch)
		if err != nil {
			return apitypes.GitConnectResult{}, err
		}
		watch = strings.Join(w, "\n")
	}
	mode, err := c.gitMode(ctx, ss, req.Mode, old, exists)
	if where.provider != apitypes.GitHub {
		if req.Mode == apitypes.GitModeApp {
			return apitypes.GitConnectResult{}, invalid("the GitHub App reads only GitHub repositories; GitLab and Gitea connect through a webhook")
		}
		mode, err = apitypes.GitModeWebhook, nil
	}
	if err != nil {
		return apitypes.GitConnectResult{}, err
	}
	// Another host is a new webhook to set up: like a first connection.
	moved := exists && (old.Provider != string(where.provider) || old.HostUrl != where.host)
	wasApp := exists && old.InstallationID != 0
	t := gitTargetChange{token: old.Token, status: old.PostStatus, hookID: old.HookID, secret: old.Secret}
	if mode == apitypes.GitModeApp {
		switch {
		case req.Token != nil && *req.Token != "":
			err = invalid("the GitHub App reads the repository, so it needs no token; drop the token, or connect with --mode webhook")
		case pre == nil:
			pre, err = c.resolveAppTarget(ctx, ss.project.OrgID, repo, branch, dir)
		}
		if err == nil {
			err = c.appTarget(ss, req, *pre, &repo, &t, !wasApp)
		}
	} else {
		fresh := !exists || wasApp || moved
		if !fresh && len(old.Token) > 0 && req.Token == nil && !strings.EqualFold(old.Repo, repo) {

			err = invalid("%s's token was given for %s, so it isn't used for %s; pass a token for the new repository (--token-stdin), or an empty one to connect without", ss, old.Repo, repo)
		} else {
			err = c.webhookTarget(ss.svc.ID, where.provider, req, &t, fresh)
		}
	}
	if err == nil && len(t.token) > 0 && strings.HasPrefix(where.host, "http://") && !c.cleartextTokens() {
		err = invalid("a token is sent only over https; use the host's https address, or connect without a token")
	}
	if err != nil {
		return apitypes.GitConnectResult{}, err
	}
	var conn store.GitConnection
	if exists {
		retargeted := moved || !strings.EqualFold(old.Repo, repo) || old.Branch != branch
		conn, err = c.store.UpdateGitConnection(ctx, store.UpdateGitConnectionParams{
			Repo: repo, Branch: branch, Dir: dir, Token: t.token, PostStatus: t.status, HookID: t.hookID, Secret: t.secret,
			InstallationID: t.installationID, RepoID: t.repoID, Provider: string(where.provider), HostUrl: where.host, Watch: watch, ID: old.ID,
			NewSource: retargeted || old.HookID != t.hookID || wasApp != (t.installationID != 0),
		})
		if err == nil && moved && old.PendingSha != "" {
			_, err = c.store.ClearGitPending(ctx, store.ClearGitPendingParams{ID: old.ID, PendingSha: old.PendingSha})
		}
		if err == nil && retargeted {
			err = c.store.ClearGitSkips(ctx, old.ID)
		}
	} else {
		conn, err = c.store.CreateGitConnection(ctx, store.CreateGitConnectionParams{
			ServiceID: ss.svc.ID, HookID: t.hookID, Repo: repo, Branch: branch, Dir: dir, Secret: t.secret, Token: t.token,
			PostStatus: t.status, InstallationID: t.installationID, RepoID: t.repoID, CreatedBy: a.Name,
			Provider: string(where.provider), HostUrl: where.host, Watch: watch,
		})
	}
	if err != nil {
		return apitypes.GitConnectResult{}, err
	}
	action, summary := "git.connect", fmt.Sprintf("connected %s", gitTarget(conn))
	if exists {
		action, summary = "git.update", fmt.Sprintf("source is now %s", gitTarget(conn))
	}
	summary += "; " + t.change
	if t.status {
		summary += "; commit statuses on"
	}
	c.audit(ctx, a, action, &ss.project, &ss.env, ss.String(), summary)
	res := apitypes.GitConnectResult{Connection: c.toGitConnection(conn), Created: !exists, Secret: t.newSecret}
	if mode == apitypes.GitModeWebhook {
		res.HooksHint = c.hooksHint()
	}
	return res, nil
}

func (c *Core) gitMode(ctx context.Context, ss svcScope, asked apitypes.GitMode, old store.GitConnection, exists bool) (apitypes.GitMode, error) {
	switch {
	case asked == apitypes.GitModeApp || asked == apitypes.GitModeWebhook:
		return asked, nil
	case asked != "":
		return "", invalid("mode %q is not app or webhook", asked)
	case exists && old.InstallationID != 0:
		return apitypes.GitModeApp, nil
	case exists:
		return apitypes.GitModeWebhook, nil
	}
	insts, err := c.store.ListOrgGitHubInstallations(ctx, ss.project.OrgID)
	if err != nil {
		return "", err
	}
	if len(insts) > 0 {
		return apitypes.GitModeApp, nil
	}
	return apitypes.GitModeWebhook, nil
}

type gitTargetChange struct {
	token          []byte
	status         bool
	hookID         string
	secret         []byte
	installationID int64
	repoID         int64

	newSecret, change string
}

func (c *Core) resolveAppTarget(ctx context.Context, orgID int64, repo, branch, dir string) (*appRepoTarget, error) {
	org, err := c.store.GetOrg(ctx, orgID)
	if err != nil {
		return nil, err
	}
	inst, r, err := c.appRepo(ctx, org, repo)
	if err != nil {
		return nil, err
	}
	if branch == "" {
		if _, branch, _, err = validGitTarget(r.FullName, r.DefaultBranch, dir); err != nil {
			return nil, err
		}
	}
	token, err := c.installationToken(ctx, inst.app, inst.id)
	if err != nil {
		return nil, err
	}
	if err := c.checkAppTarget(ctx, token, r.FullName, branch, dir); err != nil {
		return nil, err
	}
	return &appRepoTarget{installationID: inst.id, repo: r, branch: branch}, nil
}

func (c *Core) appTarget(ss svcScope, req apitypes.GitConnectRequest, target appRepoTarget, repo *string, t *gitTargetChange, fresh bool) error {
	inst, r := target.installationID, target.repo
	var err error
	if t.hookID == "" {

		if t.secret, err = c.box.Seal([]byte(randomHex(32)), gitSecretAAD(ss.svc.ID)); err != nil {
			return err
		}
		t.hookID = randomHex(16)
	}
	*repo = r.FullName
	t.token, t.installationID, t.repoID = nil, inst, r.ID
	switch {
	case req.Status != nil:
		t.status = *req.Status
	case fresh:
		t.status = true
	}
	t.change = "through the GitHub App"
	return nil
}

func (c *Core) webhookTarget(serviceID int64, provider apitypes.GitProvider, req apitypes.GitConnectRequest, t *gitTargetChange, fresh bool) error {
	t.installationID, t.repoID = 0, 0
	t.change = "token unchanged"
	if fresh {
		t.token, t.change = nil, "no token"
		if req.Status == nil {
			t.status = false
		}
	}
	if req.Token != nil {
		switch tok := strings.TrimSpace(*req.Token); {
		case tok == "":
			t.token, t.change = nil, "token removed"
		case len(tok) > 512 || strings.ContainsAny(tok, " \t\r\n"):
			return invalid("the token must be a single token with no spaces")
		default:
			sealed, err := c.box.Seal([]byte(tok), gitTokenAAD(serviceID))
			if err != nil {
				return err
			}
			t.token, t.change = sealed, "token set"
		}
	}
	if req.Status != nil {
		t.status = *req.Status
	}
	if t.status && len(t.token) == 0 {
		return invalid("commit statuses need %s; pass one (--token-stdin) or turn statuses off", statusTokenText[provider])
	}
	if fresh || req.RotateSecret {
		t.hookID, t.newSecret = randomHex(16), randomHex(32)
		sealed, err := c.box.Seal([]byte(t.newSecret), gitSecretAAD(serviceID))
		if err != nil {
			return err
		}
		t.secret = sealed
		if !fresh {
			t.change += "; webhook secret rotated"
		}
	}
	return nil
}

var statusTokenText = map[apitypes.GitProvider]string{
	apitypes.GitHub: "a GitHub token with Commit statuses write access",
	apitypes.GitLab: "a GitLab access token with the api scope",
	apitypes.Gitea:  "an access token with repository write access",
}

func gitTarget(conn store.GitConnection) string {
	s := conn.Repo + "@" + conn.Branch
	if conn.HostUrl != "" {
		s = strings.TrimPrefix(strings.TrimPrefix(conn.HostUrl, "https://"), "http://") + "/" + s
	}
	if conn.Dir != "" {
		s += " in " + conn.Dir + "/"
	}
	if conn.Watch != "" {
		s += " watching " + watchText(conn)
	}
	return s
}

// GitDisconnect removes a service's GitHub source, with its token and any
// queued push. A release already started keeps going. Scope: deploy.
func (c *Core) GitDisconnect(ctx context.Context, a Actor, ref ServiceRef) error {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "disconnecting a GitHub repository")
	if err != nil {
		return err
	}
	conn, err := c.store.GetGitConnectionByService(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return notFound("service %s has no repository source", ss)
	}
	if err != nil {
		return err
	}
	// Its pull request builds stop too, so connecting it again later
	// doesn't silently preview again (ADR 0077).
	if err := c.store.Tx(ctx, func(q *store.Queries) error {
		if err := q.DeleteGitConnection(ctx, ss.svc.ID); err != nil {
			return err
		}
		return q.StopServicePreviewBuilds(ctx, ss.svc.ID)
	}); err != nil {
		return err
	}
	c.kickGit(ss.svc.ID, true)
	c.audit(ctx, a, "git.disconnect", &ss.project, &ss.env, ss.String(), "disconnected "+gitTarget(conn))
	return nil
}

// GitDeploy queues a commit of the connected repository (default: the
// branch's head) as if it had been pushed, without the "already deployed"
// check: it is also how to retry a failed push. Scope: deploy.
func (c *Core) GitDeploy(ctx context.Context, a Actor, ref ServiceRef, req apitypes.GitDeployRequest) (apitypes.GitDeployResult, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "deploying")
	if err != nil {
		return apitypes.GitDeployResult{}, err
	}
	if ss.svc.ArchivedAt != nil {
		return apitypes.GitDeployResult{}, invalid("service %s is archived", ss)
	}
	conn, err := c.store.GetGitConnectionByService(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return apitypes.GitDeployResult{}, notFound("service %s has no repository source; connect one with `dock git connect owner/repo --branch main`", ss)
	}
	if err != nil {
		return apitypes.GitDeployResult{}, err
	}
	at := strings.TrimSpace(req.Ref)
	if at == "" {
		at = conn.Branch
	}
	if !branchRe.MatchString(at) || strings.Contains(at, "..") {
		return apitypes.GitDeployResult{}, invalid("%q is not a commit, branch or tag", at)
	}
	cred, err := c.gitCred(ctx, ss, conn)
	if err != nil {
		return apitypes.GitDeployResult{}, err
	}
	commit, err := c.hostOf(conn).Commit(ctx, conn.Repo, at, cred)
	if err != nil {
		return apitypes.GitDeployResult{}, err
	}
	if err := c.queueApproved(ctx, ss, store.SetGitPendingParams{
		PendingSha: commit.SHA, PendingMessage: commit.Message, PendingAuthor: commit.Author, PendingBy: a.Name, ID: conn.ID,
	}, fmt.Sprintf("deploy %s by %s: queued", repohost.ShortSHA(commit.SHA), a.Name)); err != nil {
		return apitypes.GitDeployResult{}, err
	}
	if err := c.store.DeleteGitSkip(ctx, store.DeleteGitSkipParams{ConnectionID: conn.ID, Sha: commit.SHA}); err != nil {
		return apitypes.GitDeployResult{}, err
	}
	c.audit(ctx, a, "git.deploy", &ss.project, &ss.env, ss.String(), fmt.Sprintf("queued %s %s from %s", repohost.ShortSHA(commit.SHA), commit.Message, conn.Repo))
	c.kickGit(ss.svc.ID, true)
	return apitypes.GitDeployResult{Commit: commit}, nil
}

// queueApproved queues a deploy that needs no approval in ss's environment,
// as long as ss is still there. msg is the event that says so.
func (c *Core) queueApproved(ctx context.Context, ss svcScope, p store.SetGitPendingParams, msg string) error {
	p.PendingForce, p.PendingApproved = true, 1
	err := c.gitEventWith(ctx, nil, p.ID, msg, func(q *store.Queries) error {
		svc, err := q.GetService(ctx, ss.svc.ID)
		if err != nil {
			return err
		}
		if err := stillIn(ss, svc); err != nil {
			return err
		}
		return q.SetGitPending(ctx, p)
	})
	if store.IsNotFound(err) {
		return conflict("%s was disconnected from its repository or deleted meanwhile", ss)
	}
	return err
}

func (c *Core) gitToken(conn store.GitConnection) (string, error) {
	if len(conn.Token) == 0 {
		return "", nil
	}
	b, err := c.box.Open(conn.Token, gitTokenAAD(conn.ServiceID))
	if err != nil {
		return "", fmt.Errorf("open GitHub token: %w", err)
	}
	return string(b), nil
}

func (c *Core) gitEvent(connID int64, msg string) { c.gitEventIn(nil, connID, msg) }

func (c *Core) gitEventIn(ss *svcScope, connID int64, msg string) {
	if err := c.gitEventWith(c.ctx, ss, connID, msg, nil); err != nil {
		c.log.Error("record git event", "err", err)
	}
}

// queueGit queues p's commit together with msg, the event that says so. The
// worker sees both or neither, so what it writes comes later.
func (c *Core) queueGit(ctx context.Context, ss *svcScope, p store.SetGitPendingParams, msg string) error {
	return c.gitEventWith(ctx, ss, p.ID, msg, func(q *store.Queries) error { return q.SetGitPending(ctx, p) })
}

// gitEventWith records msg as the connection's last event together with what
// do writes, if anything, and publishes it. An error of do keeps the event
// it had; a connection that is gone is store.IsNotFound.
func (c *Core) gitEventWith(ctx context.Context, ss *svcScope, connID int64, msg string, do func(*store.Queries) error) error {
	c.git.eventMu.Lock()
	defer c.git.eventMu.Unlock()
	t := now()
	var conn store.GitConnection
	if err := c.store.Tx(ctx, func(q *store.Queries) (err error) {
		if do != nil {
			if err := do(q); err != nil {
				return err
			}
		}
		conn, err = q.SetGitLastEvent(ctx, store.SetGitLastEventParams{LastEvent: oneline.Clean(msg, 500), LastEventAt: &t, ID: connID})
		return err
	}); err != nil {
		return err
	}
	if ss == nil {
		s, err := c.scopeOf(c.ctx, conn.ServiceID)
		if err != nil {
			c.log.Error("publish git event", "err", err)
			return nil
		}
		ss = &s
	}
	gc := c.toGitConnection(conn)
	c.publish(*ss, apitypes.Event{Type: apitypes.EventGit, Git: &gc})
	return nil
}

func commitOf(r store.Release) *apitypes.Commit {
	if r.CommitSha == "" {
		return nil
	}
	return &apitypes.Commit{SHA: r.CommitSha, Message: r.CommitMessage, Author: r.CommitAuthor}
}

func (c *Core) resumeGit(ctx context.Context) error {
	ids, err := c.store.ListGitPendingServices(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		c.kickGit(id, false)
	}
	return nil
}

func (c *Core) kickGit(serviceID int64, newer bool) {
	c.git.mu.Lock()
	defer c.git.mu.Unlock()
	if c.ctx.Err() != nil {
		return
	}
	if w := c.git.workers[serviceID]; w != nil {
		w.again = true
		if newer && w.cancel != nil {
			w.cancel()
		}
		return
	}
	w := &gitWorker{}
	c.git.workers[serviceID] = w
	c.wg.Add(1)
	c.goCaught("handling a push", func() { c.gitWork(serviceID, w) })
}

type gitStep int

const (
	gitDone gitStep = iota
	gitAgain
	gitRetry
)

func (c *Core) gitWork(serviceID int64, w *gitWorker) {
	defer c.wg.Done()
	for {
		c.git.mu.Lock()
		w.again = false
		c.git.mu.Unlock()

		step, _ := caught(c.log, "handling a push", func() (gitStep, error) { return c.gitStep(serviceID, w), nil })
		c.git.mu.Lock()
		if step == gitAgain || w.again {
			c.git.mu.Unlock()
			continue
		}
		delete(c.git.workers, serviceID)
		c.git.mu.Unlock()
		if step == gitRetry {
			c.afterCaught(gitRetryDelay, "retrying a push", func() { c.kickGit(serviceID, false) })
		}
		return
	}
}

func (c *Core) gitStep(serviceID int64, w *gitWorker) gitStep {
	ctx := c.ctx
	conn, err := c.store.GetGitConnectionByService(ctx, serviceID)
	if err != nil {
		if !store.IsNotFound(err) && ctx.Err() == nil {
			c.log.Error("git worker", "service", serviceID, "err", err)
		}
		return gitDone
	}
	if conn.PendingSha == "" {
		return gitDone
	}
	sha := conn.PendingSha
	commit := &apitypes.Commit{SHA: sha, Message: conn.PendingMessage, Author: conn.PendingAuthor}
	finish := func(msg string) gitStep {
		if _, err := c.store.ClearGitPending(ctx, store.ClearGitPendingParams{ID: conn.ID, PendingSha: sha}); err != nil {
			c.log.Error("clear queued push", "service", serviceID, "err", err)
			return gitDone
		}
		c.gitEvent(conn.ID, msg)
		return gitAgain
	}
	ss, err := c.scopeOf(ctx, serviceID)
	if err != nil {
		c.log.Error("git worker", "service", serviceID, "err", err)
		return gitDone
	}
	if ss.svc.ArchivedAt != nil {
		return finish(fmt.Sprintf("push %s: %s, the service is archived", repohost.ShortSHA(sha), apitypes.GitNotDeployed))
	}
	if _, err := c.store.GetInFlightRelease(ctx, serviceID); err == nil {
		return gitDone
	}
	// The end of a move to another project goes on with it, there.
	if m, moves, err := c.moveOf(ctx, ss); err != nil || moves && m.ToEnvironmentID != nil {
		return gitDone
	}
	if !conn.PendingForce {
		if active, err := c.store.GetActiveRelease(ctx, serviceID); err == nil && active.CommitSha == sha {
			if err := c.dropHeldPush(ctx, serviceID, sha); err != nil {
				c.log.Error("end a held push", "service", serviceID, "err", err)
				return gitDone
			}
			return finish(fmt.Sprintf("push %s: already live in release %d", repohost.ShortSHA(sha), active.Number))
		}
	}
	// A push waits for an approver only in an environment locked for
	// people too (a full freeze): a plain lock is for agents, and a push
	// is a person's merge (ADR 0044, amended 2026-11-26).
	if lockHolds(ss.env, now()) && ss.env.LockPeople && conn.PendingApproved == 0 {
		id, err := c.holdPush(ctx, ss, conn)
		if err != nil {
			c.log.Error("hold push", "service", serviceID, "err", err)
			return gitDone
		}
		if conn.PostStatus {
			c.postGitStatus(ss, conn, store.Release{}, "pending", fmt.Sprintf("Waiting for approval in Dock (access request #%d)", id))
		}
		return finish(fmt.Sprintf("push %s: %s is locked; waits for approval as access request #%d", repohost.ShortSHA(sha), ss.envScope, id))
	}
	cred, err := c.gitCred(ctx, ss, conn)
	if err != nil {
		if ctx.Err() != nil {
			return gitDone
		}
		return finish(fmt.Sprintf("push %s: %s: %s", repohost.ShortSHA(sha), apitypes.GitNotDeployed, c.errorLine(err)))
	}

	fctx, cancel := context.WithTimeout(ctx, gitFetchTimeout)
	defer cancel()
	c.git.mu.Lock()
	w.sha, w.cancel = sha, cancel
	c.git.mu.Unlock()
	defer func() {
		c.git.mu.Lock()
		w.sha, w.cancel = "", nil
		c.git.mu.Unlock()
	}()

	cur, err := c.store.GetGitConnectionByService(ctx, serviceID)
	if err != nil {
		if !store.IsNotFound(err) && ctx.Err() == nil {
			c.log.Error("git worker", "service", serviceID, "err", err)
		}
		return gitDone
	}
	if cur.PendingSha != sha {
		return gitAgain
	}
	actor := Actor{Kind: "system", Name: conn.PendingBy, Scope: apitypes.ScopeDeploy}
	open := func() (io.ReadCloser, error) { return c.hostOf(conn).Tarball(fctx, conn.Repo, sha, cred, conn.Dir) }

	rel, err := caught(c.log, "deploying a push", func() (store.Release, error) {
		return c.deploySource(fctx, actor, ss, open, int64(c.cfg.MaxUploadMB)<<20, releaseSpec{commit: commit})
	})
	switch {
	case err == nil:

		if _, err := c.store.ClearGitPending(ctx, store.ClearGitPendingParams{ID: conn.ID, PendingSha: sha}); err != nil {
			c.log.Error("clear queued push", "service", serviceID, "err", err)
		}
		c.audit(ctx, actor, "release.deploy", &ss.project, &ss.env, ss.String(),
			fmt.Sprintf("release %d from %s %s (%s@%s)", rel.Number, repohost.ShortSHA(sha), commit.Message, conn.Repo, conn.Branch))
		return gitDone
	case ctx.Err() != nil:
		return gitDone
	case errors.Is(fctx.Err(), context.Canceled):
		return gitAgain
	case CodeOf(err) == apitypes.CodeDeployInProgress || CodeOf(err) == apitypes.CodeConflict:
		if _, err := c.store.GetInFlightRelease(ctx, serviceID); err == nil {
			return gitDone
		}
		return gitRetry
	}
	if conn.PostStatus {
		c.postGitStatus(ss, conn, store.Release{}, "error", c.errorLine(err))
	}
	return finish(fmt.Sprintf("push %s: %s: %s", repohost.ShortSHA(sha), apitypes.GitNotDeployed, c.errorLine(err)))
}

func (c *Core) gitDeployStart(ss svcScope, rel store.Release) {
	if rel.Source != string(apitypes.SourceUpload) {
		return
	}
	conn, err := c.store.GetGitConnectionByService(c.ctx, ss.svc.ID)
	if err != nil {
		if !store.IsNotFound(err) {
			c.log.Error("git at deploy start", "service", ss.String(), "err", err)
		}
		return
	}
	if conn.PostStatus {
		c.postGitStatus(ss, conn, rel, "pending", fmt.Sprintf("Deploying release %d", rel.Number))
	}
	if conn.PendingSha != rel.CommitSha {
		return
	}

	n, err := c.store.ClearGitPending(c.ctx, store.ClearGitPendingParams{ID: conn.ID, PendingSha: rel.CommitSha})
	if err != nil {
		c.log.Error("clear queued push", "service", ss.String(), "err", err)
		return
	}
	if n == 1 {
		c.gitEvent(conn.ID, fmt.Sprintf("push %s: release %d", repohost.ShortSHA(rel.CommitSha), rel.Number))
	}
}

func (c *Core) gitDeployDone(ss svcScope, rel store.Release, deployErr error) {
	if c.ctx.Err() != nil {
		return
	}
	conn, err := c.store.GetGitConnectionByService(c.ctx, ss.svc.ID)
	if err != nil {
		if !store.IsNotFound(err) {
			c.log.Error("git after deploy", "service", ss.String(), "err", err)
		}
		return
	}
	if conn.PostStatus && rel.CommitSha != "" && rel.Source == string(apitypes.SourceUpload) {
		state, desc := "success", fmt.Sprintf("Release %d is live", rel.Number)
		if _, canceled := errors.AsType[*canceledError](deployErr); canceled {
			// GitHub has no canceled state; error is the one that isn't
			// "the change failed" (ADR 0086).
			state, desc = "error", fmt.Sprintf("Release %d %s", rel.Number, deployErr)
		} else if deployErr != nil {
			state, desc = "failure", fmt.Sprintf("Release %d failed: %s", rel.Number, c.errorLine(deployErr))
		}
		c.postGitStatus(ss, conn, rel, state, desc)
	}
	if conn.PendingSha != "" {
		c.kickGit(ss.svc.ID, false)
	}
}

func (c *Core) gitDeployInterrupted(ctx context.Context, ss svcScope, rel store.Release, msg string) {
	if rel.CommitSha == "" || rel.Source != string(apitypes.SourceUpload) {
		return
	}
	conn, err := c.store.GetGitConnectionByService(ctx, ss.svc.ID)
	if err != nil {
		if !store.IsNotFound(err) {
			c.log.Error("git after an interrupted deploy", "service", ss.String(), "err", err)
		}
		return
	}
	if conn.PostStatus {
		c.postGitStatus(ss, conn, rel, "failure", fmt.Sprintf("Release %d failed: %s", rel.Number, msg))
	}
}

func (c *Core) postGitStatus(ss svcScope, conn store.GitConnection, rel store.Release, state, desc string) {
	if conn.InstallationID == 0 && len(conn.Token) == 0 {
		return
	}
	sha := rel.CommitSha
	if sha == "" {
		sha = conn.PendingSha
	}
	st := repohost.Status{State: state, Description: desc, Context: "dock/" + ss.String()}

	if ui := c.uiURL(); ui != "" && rel.Number != 0 {
		if org, err := c.store.GetOrg(c.ctx, ss.project.OrgID); err == nil {
			st.TargetURL = fmt.Sprintf("%s/%s/%s/releases/%d", ui, org.Slug, ss.String(), rel.Number)
		}
	}
	id, done := ss.svc.ID, make(chan struct{})
	c.git.statusMu.Lock()
	prev := c.git.statusTail[id]
	c.git.statusTail[id] = done
	c.git.statusMu.Unlock()
	c.wg.Add(1)
	c.goCaught("posting a commit status", func() {
		defer c.wg.Done()
		defer func() {
			close(done)
			c.git.statusMu.Lock()
			if c.git.statusTail[id] == done {
				delete(c.git.statusTail, id)
			}
			c.git.statusMu.Unlock()
		}()
		if prev != nil {
			select {
			case <-prev:
			case <-c.ctx.Done():
				return
			}
		}
		ctx, cancel := context.WithTimeout(c.ctx, repohost.CallTimeout)
		defer cancel()
		cred, err := c.gitCred(ctx, ss, conn)
		if err == nil {
			err = c.hostOf(conn).Status(ctx, conn.Repo, sha, cred, st)
		}
		if err != nil {
			c.log.Warn("post commit status", "service", ss.String(), "commit", repohost.ShortSHA(sha), "err", err)
		}
	})
}
