package core

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/oneline"
	"github.com/NordTempo/tempoDock/internal/core/repohost"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/store"
)

const gitReplayWindow = 7 * 24 * time.Hour

const gitMaxPushCommits = 2048

// GitDelivery is one webhook request from GitHub, GitLab or a Gitea, as
// the hooks listener received it.
type GitDelivery struct {
	// HookID is the last path segment of the webhook URL: a connection's
	// hook ID or the GitHub App's.
	HookID string
	// Event, ID and Signature are the X-GitHub-Event, X-GitHub-Delivery
	// and X-Hub-Signature-256 headers (a Gitea's X-Gitea-*; GitLab's
	// X-Gitlab-Event and X-Gitlab-Event-UUID). Token is GitLab's
	// X-Gitlab-Token, the webhook's secret itself.
	Event, ID, Signature, Token string
	Body                        []byte
	// Client is the address the request came from, which deliveries with
	// a wrong signature are counted by.
	Client string
}

type pushPayload struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Deleted    bool   `json:"deleted"`
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`

		PushedAt json.RawMessage `json:"pushed_at"`
	} `json:"repository"`

	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Pusher struct {
		Name  string `json:"name"`
		Login string `json:"login"`
	} `json:"pusher"`
	HeadCommit *pushCommit  `json:"head_commit"`
	Commits    []pushCommit `json:"commits"`
}

func (p pushPayload) pushedAt() (time.Time, bool) {
	raw := p.Repository.PushedAt
	if n, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		return time.Unix(n, 0), true
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

type pushCommit struct {
	ID      string `json:"id"`
	Message string `json:"message"`
	Author  struct {
		Name     string `json:"name"`
		Username string `json:"username"`
	} `json:"author"`
	Added    []string `json:"added"`
	Removed  []string `json:"removed"`
	Modified []string `json:"modified"`
}

var hookIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// GitHookExists reports not_found unless hookID is a webhook connection's
// hook or the GitHub App's. The hooks listener asks before it reads a
// body, so nobody without a webhook URL can hold its few read slots.
func (c *Core) GitHookExists(ctx context.Context, hookID string) error {
	_, _, err := c.hookTarget(ctx, hookID)
	return err
}

func (c *Core) hookTarget(ctx context.Context, hookID string) (store.GitConnection, *store.GithubApp, error) {
	if !hookIDRe.MatchString(hookID) {
		return store.GitConnection{}, nil, notFound("no such webhook")
	}
	conn, err := c.webhookConnection(ctx, hookID)
	if err == nil || !store.IsNotFound(err) && CodeOf(err) != apitypes.CodeNotFound {
		return conn, nil, err
	}
	app, err := c.store.GetGitHubAppByHook(ctx, hookID)
	switch {
	case err == nil:
		return conn, &app, nil
	case store.IsNotFound(err):
		return conn, nil, notFound("no such webhook")
	}
	return conn, nil, err
}

func (c *Core) webhookConnection(ctx context.Context, hookID string) (store.GitConnection, error) {
	conn, err := c.store.GetGitConnectionByHook(ctx, hookID)
	if err == nil && conn.InstallationID != 0 {
		return conn, notFound("no such webhook")
	}
	return conn, err
}

// GitWebhook handles a delivery: it checks the signature, ignores what
// the connection doesn't deploy and queues the rest. It returns a short
// message for GitHub's delivery log. Errors: not_found (no such webhook),
// rate_limited, unauthorized (bad or missing signature), validation.
//
// The signature is checked first and the webhook's allowance spent only
// by deliveries that pass, so a signed delivery is never refused for
// unsigned ones sent to the same address. Those have their own allowance
// (badSignature).
//
// The webhook's own secret is its authority: the release it starts acts
// as "github:<pusher>" with deploy scope on that one service. The App's
// deliveries go to gitAppWebhook.
func (c *Core) GitWebhook(ctx context.Context, d GitDelivery) (string, error) {
	conn, app, err := c.hookTarget(ctx, d.HookID)
	if err != nil {
		return "", err
	}
	if app != nil {
		return c.gitAppWebhook(ctx, *app, d)
	}
	secret, err := c.box.Open(conn.Secret, gitSecretAAD(conn.ServiceID))
	if err != nil {
		return "", fmt.Errorf("open webhook secret: %w", err)
	}
	provider := apitypes.GitProvider(conn.Provider)
	switch {
	case provider == apitypes.GitLab && subtle.ConstantTimeCompare(secret, []byte(d.Token)) != 1:
		return "", c.badSignature(d, "secret token missing or wrong; set the webhook's Secret token to the one `dock git connect` printed (or rotate it with --rotate-secret)")
	case provider != apitypes.GitLab && !validSignature(secret, d.Body, d.Signature):
		return "", c.badSignature(d, "signature missing or wrong; set the webhook's secret to the one `dock git connect` printed (or rotate it with --rotate-secret)")
	}

	if !c.git.limit.Allow(conn.HookID, time.Now()) {
		return "", errf(apitypes.CodeRateLimited, "too many deliveries for this webhook; try again in a minute")
	}
	if provider != apitypes.GitHub {
		return c.hostWebhook(ctx, conn, d)
	}
	switch d.Event {
	case "ping":
		c.gitEvent(conn.ID, "ping from GitHub: webhook works")
		return "pong", nil
	case "push", "pull_request":
	default:
		return fmt.Sprintf("ignored: %q events don't deploy; send pushes (and pull requests, for previews)", d.Event), nil
	}
	if seen, err := c.gitDelivery(ctx, d); seen != "" || err != nil {
		return seen, err
	}
	if d.Event == "pull_request" {
		return c.gitHookPullRequest(ctx, conn, d.Body)
	}
	var p pushPayload
	if err := json.Unmarshal(d.Body, &p); err != nil {
		return "", invalid("push payload is not JSON: %v; set the webhook's content type to application/json", err)
	}
	return c.queuePush(ctx, conn, nil, p)
}

func (c *Core) badSignature(d GitDelivery, msg string) error {
	if !c.git.badLimit.Allow(d.HookID+"|"+httpkit.ClientKey(d.Client), time.Now()) {
		return errf(apitypes.CodeRateLimited, "too many deliveries with a missing or wrong signature; fix the webhook's secret and try again in a minute")
	}
	return errf(apitypes.CodeUnauthorized, "%s", msg)
}

func (c *Core) gitDelivery(ctx context.Context, d GitDelivery) (string, error) {
	if !deliveryRe.MatchString(d.ID) {
		return "", invalid("X-GitHub-Delivery header missing or malformed")
	}
	h := sha256.New()
	h.Write([]byte(d.HookID + "\n"))
	h.Write(d.Body)
	t := now()
	if err := c.store.AddGitDelivery(ctx, store.AddGitDeliveryParams{DeliveryID: d.ID, BodyHash: h.Sum(nil), CreatedAt: t}); store.IsUnique(err) {
		return "ignored: delivery " + d.ID + " was already received", nil
	} else if err != nil {
		return "", err
	}
	if err := c.store.PruneGitDeliveries(ctx, t.Add(-gitReplayWindow)); err != nil {
		c.log.Warn("prune webhook deliveries", "err", err)
	}
	return "", nil
}

// gitAppWebhook handles a delivery to a GitHub App's webhook (ADR 0031,
// 0105); pull requests go to previews (ADR 0056). Pushes go to every App connection of the repository (by its
// GitHub ID, so renames don't matter), each deciding by its branch and
// directory, and to every environment following a Compose file in it
// (ADR 0108); an uninstalled App's installation is unassigned. The App's
// webhook secret is the authority, as a connection's is for its own hook.
func (c *Core) gitAppWebhook(ctx context.Context, app store.GithubApp, d GitDelivery) (string, error) {
	secret, err := c.box.Open(app.WebhookSecret, appWebhookSecretAAD(app.HookID))
	if err != nil {
		return "", fmt.Errorf("open the webhook secret of the GitHub App %s: %w", app.Slug, err)
	}
	if !validSignature(secret, d.Body, d.Signature) {
		return "", c.badSignature(d, "signature missing or wrong; the GitHub App's webhook secret must be the one Dock registered it with")
	}
	if !c.git.appLimit.Allow(app.HookID, time.Now()) {
		return "", errf(apitypes.CodeRateLimited, "too many deliveries for the GitHub App; try again in a minute")
	}
	switch d.Event {
	case "ping":
		return "pong", nil
	case "installation", "push", "pull_request":
	default:
		return fmt.Sprintf("ignored: %q events don't deploy", d.Event), nil
	}
	if seen, err := c.gitDelivery(ctx, d); seen != "" || err != nil {
		return seen, err
	}
	switch d.Event {
	case "installation":
		return c.gitAppInstallation(ctx, app, d.Body)
	case "pull_request":
		return c.gitAppPullRequest(ctx, d.Body)
	}
	var p pushPayload
	if err := json.Unmarshal(d.Body, &p); err != nil {
		return "", invalid("push payload is not JSON: %v", err)
	}
	if err := c.adoptAppConnections(ctx, p.Repository.ID, p.Installation.ID); err != nil {
		return "", err
	}
	conns, err := c.store.GetAppGitConnections(ctx, store.GetAppGitConnectionsParams{RepoID: p.Repository.ID, InstallationID: p.Installation.ID})
	if err != nil {
		return "", err
	}
	// Environments that follow a Compose file in it (ADR 0108).
	// A failure there is said in the answer; the services' pushes still
	// go, since the delivery is recorded and a redelivery is ignored.
	composed, err := c.queueComposePushes(ctx, p)
	if err != nil {
		c.log.Error("queue a push on followed Compose files", "repo", p.Repository.FullName, "err", err)
		composed = append(composed, "(Compose) not queued: "+c.errorLine(err))
	}
	if len(conns) == 0 && len(composed) == 0 {
		return "ignored: no service deploys " + oneline.Clean(p.Repository.FullName, 140), nil
	}
	msgs := make([]string, 0, len(conns)+len(composed))
	msgs = append(msgs, composed...)
	for _, conn := range conns {

		var scope *svcScope
		if ss, err := c.scopeOf(ctx, conn.ServiceID); err == nil {
			scope = &ss
		}
		msg, err := c.queuePush(ctx, conn, scope, p)
		if err != nil {
			return "", err
		}
		if scope != nil {
			msg = scope.String() + ": " + msg
		}
		msgs = append(msgs, msg)
	}
	return strings.Join(msgs, "\n"), nil
}

func (c *Core) adoptAppConnections(ctx context.Context, repoID, installationID int64) error {
	if repoID == 0 || installationID == 0 {
		return nil
	}
	n, err := c.store.AdoptAppGitConnections(ctx, store.AdoptAppGitConnectionsParams{InstallationID: installationID, RepoID: repoID})
	if n > 0 {
		c.log.Info("git connections moved to the GitHub App's current installation", "installation", installationID, "repo_id", repoID, "connections", n)
	}
	return err
}

func (c *Core) gitAppInstallation(ctx context.Context, app store.GithubApp, body []byte) (string, error) {
	var e struct {
		Action       string                `json:"action"`
		Installation repohost.Installation `json:"installation"`
		Sender       struct {
			Login string `json:"login"`
		} `json:"sender"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		return "", invalid("installation payload is not JSON: %v", err)
	}
	id := e.Installation.ID
	switch {
	case e.Action == "created" && app.OrgID != nil:
		by := Actor{Kind: "system", Name: "github:" + loginOf(e.Sender.Login)}
		if err := c.recordOrgInstallation(ctx, by, app, e.Installation); CodeOf(err) == apitypes.CodeForbidden {
			return "ignored: " + err.Error(), nil
		} else if err != nil {
			return "", err
		}
		return fmt.Sprintf("installation %d: recorded for the App's organization", id), nil
	case e.Action != "deleted":
		return fmt.Sprintf("installation %d: %s", id, oneline.Clean(e.Action, 40)), nil
	}
	if _, err := c.store.DeleteAppGitHubInstallation(ctx, store.DeleteAppGitHubInstallationParams{InstallationID: id, AppID: app.ID}); err != nil {
		return "", err
	}
	c.git.app.forgetTokens(id)
	c.log.Info("GitHub App uninstalled", "app", app.Slug, "installation", id)
	return fmt.Sprintf("installation %d removed", id), nil
}

// gitPushed records when a push to what conn deploys arrived. A failure is
// only logged: the push deploys either way.
func (c *Core) gitPushed(ctx context.Context, conn store.GitConnection, at time.Time) {
	if err := c.store.SetGitLastPush(ctx, store.SetGitLastPushParams{LastPushAt: &at, ID: conn.ID, Repo: conn.Repo, Branch: conn.Branch}); err != nil {
		c.log.Error("git last push", "connection", conn.ID, "err", err)
	}
}

var errNotPending = errors.New("the commit isn't pending any more")

func (c *Core) queuePush(ctx context.Context, conn store.GitConnection, ss *svcScope, p pushPayload) (string, error) {

	if at, ok := p.pushedAt(); ok && now().Sub(at) > gitReplayWindow {
		msg := fmt.Sprintf("push %s: ignored, it was pushed %s, longer ago than deliveries are remembered; push again to deploy it",
			repohost.ShortSHA(p.After), at.UTC().Format(time.DateOnly))
		c.gitEventIn(ss, conn.ID, msg)
		return msg, nil
	}
	// The delivery was checked against conn: it isn't for another source the
	// service got since.
	cur, err := c.store.GetGitConnectionByService(ctx, conn.ServiceID)
	disconnected := fmt.Sprintf("push %s: ignored, the service was disconnected", repohost.ShortSHA(p.After))
	if store.IsNotFound(err) || err == nil && (cur.ID != conn.ID || cur.HookID != conn.HookID || cur.InstallationID != conn.InstallationID) {
		return disconnected, nil
	}
	if err != nil {
		return "", err
	}
	conn = cur
	commit, ignored := pushDecision(conn, p)
	if ignored != "" {
		c.gitEventIn(ss, conn.ID, ignored)
		return ignored, nil
	}
	c.gitPushed(ctx, conn, now())
	// A push of the commit that is live or deploying changes nothing, unless
	// one of another commit is on its way.
	switch conn.PendingSha {
	case "":
		r, err := c.store.GetInFlightRelease(ctx, conn.ServiceID)
		is := "release %d is deploying it"
		if store.IsNotFound(err) {
			r, err = c.store.GetActiveRelease(ctx, conn.ServiceID)
			is = "already live in release %d"
		}
		if err == nil && r.CommitSha == commit.SHA {
			if err := c.dropHeldPush(ctx, conn.ServiceID, commit.SHA); err != nil {
				return "", err
			}
			msg := fmt.Sprintf("push %s: ignored, "+is, repohost.ShortSHA(commit.SHA), r.Number)
			c.gitEventIn(ss, conn.ID, msg)
			return msg, nil
		}
	case commit.SHA:
		msg := fmt.Sprintf("push %s: already queued", repohost.ShortSHA(commit.SHA))
		// Unless the worker is done with it: then its event is the last one.
		err := c.gitEventWith(ctx, ss, conn.ID, msg, func(q *store.Queries) error {
			cur, err := q.GetGitConnectionByService(ctx, conn.ServiceID)
			if err == nil && cur.PendingSha != commit.SHA {
				err = errNotPending
			}
			return err
		})
		if err != nil && !errors.Is(err, errNotPending) && !store.IsNotFound(err) {
			return "", err
		}
		c.kickGit(conn.ServiceID, true)
		return msg, nil
	}
	if why := skipReason(p.Commits, watchOf(conn)); why != "" {
		return c.skipPush(ctx, ss, conn, commit, why)
	}
	msg := fmt.Sprintf("push %s: queued", repohost.ShortSHA(commit.SHA))
	if conn.PendingSha != "" {
		msg += fmt.Sprintf(", replacing %s", repohost.ShortSHA(conn.PendingSha))
	}
	err = c.queueGit(ctx, ss, store.SetGitPendingParams{
		PendingSha: commit.SHA, PendingMessage: commit.Message, PendingAuthor: commit.Author,
		PendingBy: conn.Provider + ":" + loginOf(cmp.Or(p.Pusher.Name, p.Pusher.Login)), ID: conn.ID,
	}, msg)
	if store.IsNotFound(err) {
		return disconnected, nil
	}
	if err != nil {
		return "", err
	}
	c.kickGit(conn.ServiceID, true)
	return msg, nil
}

var deliveryRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)

func validSignature(secret, body []byte, header string) bool {
	hexSig, ok := strings.CutPrefix(header, "sha256=")
	if !ok {
		return false
	}
	sig, err := hex.DecodeString(hexSig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(sig, mac.Sum(nil))
}

func pushDecision(conn store.GitConnection, p pushPayload) (apitypes.Commit, string) {

	if conn.RepoID == 0 && !strings.EqualFold(p.Repository.FullName, conn.Repo) {
		return apitypes.Commit{}, fmt.Sprintf("ignored: push to %s, connected to %s", oneline.Clean(p.Repository.FullName, 140), conn.Repo)
	}
	if p.Ref != "refs/heads/"+conn.Branch {
		return apitypes.Commit{}, fmt.Sprintf("ignored: push to %s, deploying %s", oneline.Clean(p.Ref, 255), conn.Branch)
	}
	if p.Deleted || strings.Trim(p.After, "0") == "" {
		return apitypes.Commit{}, "ignored: branch " + conn.Branch + " was deleted"
	}
	if !repohost.ValidSHA(p.After) {
		return apitypes.Commit{}, "ignored: push has no valid commit SHA"
	}
	commit := apitypes.Commit{SHA: p.After}
	if h := p.HeadCommit; h != nil && h.ID == p.After {
		commit.Message = oneline.First(h.Message)
		commit.Author = oneline.Clean(h.Author.Username, 100)
		if commit.Author == "" {
			commit.Author = oneline.Clean(h.Author.Name, 100)
		}
	}
	return commit, ""
}

func loginOf(name string) string {
	login := strings.Map(func(r rune) rune {
		if r == '-' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, name)
	if login == "" {
		return "push"
	}
	return login[:min(39, len(login))]
}

// hostWebhook handles a GitLab or Gitea delivery whose secret checked
// out: pushes deploy as GitHub's do; merge and pull requests don't build
// previews (GitHub's only, for now), and other events are ignored.
func (c *Core) hostWebhook(ctx context.Context, conn store.GitConnection, d GitDelivery) (string, error) {
	gitlab := apitypes.GitProvider(conn.Provider) == apitypes.GitLab
	switch {
	case gitlab && d.Event == "Push Hook", !gitlab && d.Event == "push":
	case d.Event == "Merge Request Hook", d.Event == "pull_request":
		return "ignored: previews are built from GitHub pull requests only; send push events", nil
	default:
		return fmt.Sprintf("ignored: %q events don't deploy; send push events", oneline.Clean(d.Event, 60)), nil
	}
	if d.ID == "" {
		h := sha256.Sum256(d.Body)
		d.ID = "body-" + hex.EncodeToString(h[:16])
	}
	d.ID = d.HookID + "-" + d.ID
	if seen, err := c.gitDelivery(ctx, d); seen != "" || err != nil {
		return seen, err
	}
	var p pushPayload
	if gitlab {
		var g gitlabPush
		if err := json.Unmarshal(d.Body, &g); err != nil {
			return "", invalid("push payload is not JSON: %v", err)
		}
		p = g.payload()
	} else {
		var g struct {
			pushPayload
			TotalCommits int `json:"total_commits"`
		}
		if err := json.Unmarshal(d.Body, &g); err != nil {
			return "", invalid("push payload is not JSON: %v; set the webhook's content type to application/json", err)
		}
		p = g.pushPayload
		if g.TotalCommits > len(p.Commits) {
			p.Commits = nil
		}
	}
	return c.queuePush(ctx, conn, nil, p)
}

// gitlabPush is GitLab's push event, which lists at most 20 commits.
type gitlabPush struct {
	Ref          string `json:"ref"`
	After        string `json:"after"`
	UserUsername string `json:"user_username"`
	Project      struct {
		ID                int64  `json:"id"`
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"project"`
	Commits []struct {
		ID      string `json:"id"`
		Message string `json:"message"`
		Author  struct {
			Name string `json:"name"`
		} `json:"author"`
		Added    []string `json:"added"`
		Removed  []string `json:"removed"`
		Modified []string `json:"modified"`
	} `json:"commits"`
	TotalCommitsCount int `json:"total_commits_count"`
}

// payload is the push in GitHub's shape. A push with more commits than
// the event lists has its file lists left out, so a directory filter
// lets it through rather than miss a change.
func (g gitlabPush) payload() pushPayload {
	var p pushPayload
	p.Ref, p.After, p.Deleted = g.Ref, g.After, strings.Trim(g.After, "0") == ""
	p.Repository.ID, p.Repository.FullName = g.Project.ID, g.Project.PathWithNamespace
	p.Pusher.Name = g.UserUsername
	complete := g.TotalCommitsCount <= len(g.Commits)
	for _, gc := range g.Commits {
		pc := pushCommit{ID: gc.ID, Message: gc.Message}
		pc.Author.Name = gc.Author.Name
		if gc.ID == g.After {
			head := pc
			p.HeadCommit = &head
		}
		if complete {
			pc.Added, pc.Removed, pc.Modified = gc.Added, gc.Removed, gc.Modified
			p.Commits = append(p.Commits, pc)
		}
	}
	return p
}
