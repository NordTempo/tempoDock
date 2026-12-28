package apitypes

import (
	"strings"
	"time"
)

// Commit is the git commit a release was built from (ADR 0018).
type Commit struct {
	SHA string `json:"sha" doc:"Full commit SHA"`
	// Message is the commit message's first line, at most 200 characters.
	Message string `json:"message"`
	Author  string `json:"author" doc:"GitHub login of the author, else their name"`
}

// GitSource is a service's push-to-deploy state.
type GitSource struct {
	// Connection is nil when the service has no repository source.
	Connection *GitConnection `json:"connection,omitempty"`
	// HooksReady is false while the server has neither a public address
	// nor [hooks] public_host: GitHub has nowhere to deliver pushes.
	// HooksHint says how to fix it, for a service with a connection only:
	// one without has no pushes to deliver.
	HooksReady bool   `json:"hooks_ready"`
	HooksHint  string `json:"hooks_hint,omitempty"`
	// AppReady says the org can connect through the GitHub App (ADR 0031):
	// one of the App's installations is assigned to it.
	AppReady bool `json:"app_ready"`
	// SameRepo are the environment's other services that deploy from
	// the same repository, by name, with the directory they build: one
	// monorepo, several services.
	SameRepo []GitSibling `json:"same_repo"`
	// Skipped are the newest pushes (at most 20) that changed nothing the
	// connection watches, newest first.
	Skipped []GitSkip `json:"skipped"`
}

// GitSkip is a push to the connected branch that deployed nothing because
// it changed no watched path. Deploying its commit by hand removes it.
type GitSkip struct {
	Commit Commit    `json:"commit"`
	Reason string    `json:"reason" example:"changed README.md and docs/setup.md, none watched"`
	At     time.Time `json:"at"`
}

// GitSibling is another service deploying from the same repository.
type GitSibling struct {
	Service string `json:"service"`
	Branch  string `json:"branch"`
	Dir     string `json:"dir,omitempty"`
}

// GitMode is how a service connects to GitHub (ADR 0031).
type GitMode string

const (
	// GitModeApp reads the repository and receives pushes through the
	// install's GitHub App: no webhook or token per service.
	GitModeApp GitMode = "app"
	// GitModeWebhook has its own webhook and, optionally, token (ADR 0018).
	GitModeWebhook GitMode = "webhook"
)

// GitProvider is what a repository's host runs (ADR 2026-12-15-git-hosts).
type GitProvider string

const (
	// GitHub: github.com, through the GitHub App or a webhook.
	GitHub GitProvider = "github"
	// GitLab: gitlab.com or a GitLab of one's own, through a webhook and
	// an access token.
	GitLab GitProvider = "gitlab"
	// Gitea: a Gitea or Forgejo (codeberg.org, gitea.com, one's own),
	// through a webhook and an access token.
	Gitea GitProvider = "gitea"
)

// GitConnection is a service's connected repository, branch and
// directory. The webhook secret and the token are never returned.
type GitConnection struct {
	Mode GitMode `json:"mode" enum:"app,webhook"`
	// Provider and Host say where the repository lives: Host is the
	// host's address, like https://gitlab.com.
	Provider GitProvider `json:"provider" enum:"github,gitlab,gitea"`
	Host     string      `json:"host" example:"https://github.com"`
	Repo     string      `json:"repo" doc:"owner/name; a GitLab project's path may have subgroups"`
	Branch   string      `json:"branch"`
	Dir      string      `json:"dir,omitempty" doc:"Subdirectory used as the build context; empty for the repository root"`
	// Watch are the paths a push must change to deploy: globs from the
	// repository root, "!" in front to exclude. Empty watches Dir (the
	// whole repository without one).
	Watch []string `json:"watch" example:"[\"apps/web/**\",\"packages/ui/**\",\"!**/*.md\"]"`
	// TokenSet says whether a GitHub token is stored (it never leaves the
	// server).
	TokenSet bool `json:"token_set"`
	// Status posts commit statuses (pending, success, failure) to GitHub;
	// a webhook connection needs a token for it.
	Status bool `json:"status"`
	// WebhookURL is the Payload URL to set on GitHub; empty for an App
	// connection, and while the server has no public address.
	WebhookURL string `json:"webhook_url"`
	// Pending is a push waiting for the current deploy to finish.
	Pending *Commit `json:"pending,omitempty"`
	// LastEvent says what happened to the latest delivery or manual deploy,
	// e.g. "push abc1234: queued" or "push to refs/heads/dev: ignored".
	LastEvent   string     `json:"last_event,omitempty"`
	LastEventAt *time.Time `json:"last_event_at,omitempty"`
	// LastPushAt is when a push to Branch last arrived, for a preview the
	// pull request's last commits. Absent while none has: the webhook is new
	// or not set up, or Branch is a tag, whose pushes don't count.
	LastPushAt *time.Time `json:"last_push_at,omitempty" doc:"When a push to the branch last arrived; absent while none has, and always for a tag"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
}

// GitNotDeployed is in the LastEvent of a push or manual deploy that ended
// before it started a release.
const GitNotDeployed = "not deployed"

// NotDeployed says whether the latest push or manual deploy ended before it
// started a release; LastEvent says why.
func (c GitConnection) NotDeployed() bool {
	return c.LastEventAt != nil && strings.Contains(c.LastEvent, ": "+GitNotDeployed)
}

// GitConnectRequest connects a service to a repository on GitHub,
// GitLab or a Gitea or Forgejo, or changes an existing connection.
type GitConnectRequest struct {
	// Mode is app or webhook. Omitted keeps an existing connection's mode;
	// a new connection uses the App when the org has an installation.
	// GitLab and Gitea connections are webhooks.
	Mode GitMode `json:"mode,omitempty" enum:"app,webhook"`
	// Repo is owner/name (a GitLab path may have subgroups), or the
	// repository's address, which also gives the host.
	Repo string `json:"repo" minLength:"3" maxLength:"400" doc:"owner/name, or the repository's address like https://gitlab.com/acme/shop"`
	// Provider is what the host runs; Dock knows github.com, gitlab.com,
	// codeberg.org and gitea.com. Omitted keeps an existing connection's
	// when the host doesn't change.
	Provider GitProvider `json:"provider,omitempty" enum:"github,gitlab,gitea" doc:"What the host runs; needed for a host Dock doesn't know"`
	// Host is the host's address, for one served under a path (or with
	// owner/name in Repo); a repository address in Repo gives it.
	Host   string `json:"host,omitempty" maxLength:"300" doc:"The host's address, like https://git.example.com; default the repository address's, else github.com"`
	Branch string `json:"branch" minLength:"1" maxLength:"255"`
	Dir    string `json:"dir,omitempty" maxLength:"255" doc:"Subdirectory to build; empty for the repository root"`
	// Watch replaces the watch paths; omitted keeps them, empty goes
	// back to watching Dir.
	Watch *[]string `json:"watch,omitempty" maxItems:"50" doc:"Paths a push must change to deploy: globs from the repository root like apps/web/** or packages/ui/**, ! in front to exclude like !**/*.md; empty watches dir"`
	// Token sets a webhook connection's token: omitted keeps the stored
	// one, "" removes it. On GitHub a fine-grained token with Contents
	// read (and Commit statuses write for Status); on GitLab an access
	// token with read_api (api for Status); on Gitea and Forgejo one with
	// repository read (write for Status).
	Token *string `json:"token,omitempty" maxLength:"512"`
	// Status turns commit statuses on or off; omitted keeps the setting
	// (for a new connection: on through the App, off with a webhook).
	Status *bool `json:"status,omitempty"`
	// RotateSecret replaces the webhook URL and secret of an existing
	// webhook connection. New ones, and ones switched from the App, always
	// get new ones.
	RotateSecret bool `json:"rotate_secret,omitempty"`
}

// GitConnectResult is the connection and, when it was created or rotated,
// the webhook secret: shown once, then never again.
type GitConnectResult struct {
	Connection GitConnection `json:"connection"`
	Created    bool          `json:"created"`
	// Secret is the webhook secret, only when new (never for the App).
	Secret string `json:"secret,omitempty"`
	// HooksHint says how to give the server a public webhook address, when
	// it has none yet.
	HooksHint string `json:"hooks_hint,omitempty"`
}

// GitDeployRequest deploys a commit of the connected branch now.
type GitDeployRequest struct {
	Ref string `json:"ref,omitempty" maxLength:"255" doc:"Commit SHA, branch or tag; default the connected branch's head"`
}

// GitDeployResult is the commit queued for deployment. Its release starts
// as soon as no other deploy of the service is running.
type GitDeployResult struct {
	Commit Commit `json:"commit"`
}
