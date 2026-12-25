package core

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/oneline"
	"github.com/NordTempo/tempoDock/internal/core/repohost"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// GitHub Apps (ADR 0031, 0105), created through GitHub's manifest flow:
// a person opens a page Dock serves (GitHubManifest), which posts the
// App's manifest to github.com; GitHub redirects back with a code
// (CompleteGitHubApp), exchanged for the App's ID, private key and webhook
// secret. Installing an App on a GitHub account gives it read access to
// that account's repositories; each installation belongs to the org that
// may deploy from it. Services then connect a repository with no webhook
// or token of their own, and each App's webhook (gitAppWebhook) routes
// pushes to them.
//
// An App is the platform's or one org's. The platform's are made and
// removed by operators, who assign or move their installations; an org's
// admins install them for their own org and unassign their own
// installations (ADR 0062). An org's own App is private and made by its
// unlimited admins: its installations belong to that org, and only one on
// the App's owner account counts (recordOrgInstallation), so nothing has
// to be assigned or checked.
//
// The links into GitHub carry a state: 256 random bits, issued to an
// operator or an org's admin, single use, valid for GitHubFlowTTL. For
// the manifest the state is the authority for GitHub's redirect back. An
// install link is a person's: it opens Dock's start page, which needs
// that person's session and binds the flow to the browser with a cookie
// (BindGitHubInstall), so a link sent to someone else installs nothing
// for the org. Every later step checks the cookie. The state vouches for
// the org and the App, never for the installation ID next to it: a
// platform App with its OAuth client sends the browser on to GitHub's
// authorize page and claims the installation only if the person's token
// can access it (ADR 0066, github_app_verify.go), after the person
// confirms the org on Dock's page. An org's own App asks GitHub, as the
// App, which account the installation is on.

const (
	// GitHubFlowTTL is how long a manifest or install link stays usable,
	// and the API's install binding cookie lasts; GitHub's manifest codes
	// also expire after an hour.
	GitHubFlowTTL = time.Hour

	maxGitHubFlows = 16

	tokenRenewal = 5 * time.Minute

	maxGitHubRepos = 1000

	maxGitHubApps = 10
)

// Paths of the pages GitHub's flows pass through, served by the API
// outside Huma: GitHub's redirects back to Dock, and the install's start
// and confirm pages.
const (
	GitHubAppCallbackPath     = "/api/v1/github/app/callback"
	GitHubInstallCallbackPath = "/api/v1/github/install/callback"
	// GitHubUserCallbackPath is the App's OAuth callback, where the
	// installer comes back from GitHub's authorize page (ADR 0066).
	GitHubUserCallbackPath = "/api/v1/github/user/callback"
	// GitHubInstallStartPath is where an install link opens: it binds
	// the flow to the browser and goes on to GitHub.
	GitHubInstallStartPath = "/api/v1/github/install/start"
	// GitHubInstallConfirmPath takes the confirm page's form: the person
	// assigns the installation to the org.
	GitHubInstallConfirmPath = "/api/v1/github/install/confirm"
)

type githubAppState struct {
	mu     sync.Mutex
	flows  map[string]githubFlow
	tokens map[int64]installToken
}

type githubFlowKind int

const (
	flowManifest githubFlowKind = iota
	flowInstall
	flowVerify // checking who installed it (ADR 0066)
	flowConfirm
)

type githubFlow struct {
	kind  githubFlowKind
	actor Actor

	owner  string
	hookID string
	public bool

	org store.Org

	app int64

	binding string

	installation int64
	verifier     string
	redirect     string
	account      string
	expires      time.Time
}

func (f githubFlow) boundTo(binding string) bool {
	return f.binding != "" && subtle.ConstantTimeCompare([]byte(hashSecret(binding)), []byte(f.binding)) == 1
}

func errGitHubUnbound() error {
	return errf(apitypes.CodeUnauthorized, "this install was started in another browser, or its cookie was lost; start again from Dock with `dock github install`, in the browser you are signed in to Dock with")
}

type installToken struct {
	token   string
	expires time.Time
}

func newGitHubAppState() githubAppState {
	return githubAppState{flows: map[string]githubFlow{}, tokens: map[int64]installToken{}}
}

func (s *githubAppState) startFlow(f githubFlow) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := time.Now()
	for k, v := range s.flows {
		if t.After(v.expires) {
			delete(s.flows, k)
		}
	}
	if len(s.flows) >= maxGitHubFlows {
		oldest := ""
		for k, v := range s.flows {
			if oldest == "" || v.expires.Before(s.flows[oldest].expires) {
				oldest = k
			}
		}
		delete(s.flows, oldest)
	}
	state := randomHex(32)
	f.expires = t.Add(GitHubFlowTTL)
	s.flows[state] = f
	return state
}

func (s *githubAppState) flow(state string, kind githubFlowKind, take bool) (githubFlow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.flows[state]
	if !ok || f.kind != kind || time.Now().After(f.expires) {
		again := "`dock github app create`"
		if kind != flowManifest {
			again = "`dock github install <org>`"
		}
		return githubFlow{}, errf(apitypes.CodeUnauthorized, "this link expired or was already used; start again with %s", again)
	}
	if take {
		delete(s.flows, state)
	}
	return f, nil
}

func (s *githubAppState) bind(state string, userID int64) (binding string, app int64, err error) {
	if _, err := s.flow(state, flowInstall, false); err != nil {
		return "", 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.flows[state]
	if !ok {
		return "", 0, errf(apitypes.CodeUnauthorized, "this link was just used; start again with `dock github install <org>`")
	}
	if userID == 0 || f.actor.UserID != userID {
		return "", 0, errf(apitypes.CodeForbidden, "this install link is someone else's: only the person who asked Dock for it can use it. Sign in to Dock as yourself and run `dock github install`, or install the App on GitHub and ask an operator to assign it (`dock github assign`)")
	}
	binding, hash := newSecret("")
	f.binding = hash
	s.flows[state] = f
	return binding, f.app, nil
}

func (s *githubAppState) forgetTokens(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == 0 {
		clear(s.tokens)
		return
	}
	delete(s.tokens, id)
}

func (c *Core) hooksHost() string {
	return cmp.Or(c.cfg.Hooks.PublicHost, c.publicHost())
}

func noGitHubApp() error {
	return notFound("Dock has no GitHub App; an organization's admin creates one with `dock github app create`, an operator one for every organization with `dock github app create --platform`")
}

func appOrg(app store.GithubApp) int64 {
	if app.OrgID == nil {
		return 0
	}
	return *app.OrgID
}

func (c *Core) githubApp(ctx context.Context, id int64) (store.GithubApp, error) {
	app, err := c.store.GetGitHubApp(ctx, id)
	if store.IsNotFound(err) {
		return app, noGitHubApp()
	}
	return app, err
}

func (c *Core) appJWT(app store.GithubApp) (string, error) {
	pemBytes, err := c.box.Open(app.PrivateKey, appKeyAAD(app.HookID))
	if err != nil {
		return "", fmt.Errorf("open the private key of the GitHub App %s: %w", app.Slug, err)
	}
	key, err := repohost.ParseAppKey(pemBytes)
	if err != nil {
		return "", err
	}
	return repohost.AppJWT(app.AppID, key, time.Now())
}

func (c *Core) installationToken(ctx context.Context, appID, id int64) (string, error) {
	if token, ok := c.git.app.cachedToken(id); ok {
		return token, nil
	}
	app, err := c.githubApp(ctx, appID)
	if err != nil {
		return "", err
	}
	return c.appInstallationToken(ctx, app, id)
}

func (s *githubAppState) cachedToken(id int64) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tokens[id]
	return t.token, ok && time.Until(t.expires) > tokenRenewal
}

func (c *Core) appInstallationToken(ctx context.Context, app store.GithubApp, id int64) (string, error) {
	s := &c.git.app
	if token, ok := s.cachedToken(id); ok {
		return token, nil
	}
	jwt, err := c.appJWT(app)
	if err != nil {
		c.githubAppFailed(ctx, app, err)
		return "", err
	}
	token, expires, err := c.git.github.AccessToken(ctx, jwt, id)
	if err != nil {

		if CodeOf(err) != apitypes.CodeNotFound {
			c.githubAppFailed(ctx, app, err)
		}
		return "", err
	}
	c.connectionWorks(ctx, githubAppAlertKey(app.ID))
	s.mu.Lock()
	s.tokens[id] = installToken{token: token, expires: expires}
	s.mu.Unlock()
	return token, nil
}

func (c *Core) githubAppFailed(ctx context.Context, app store.GithubApp, err error) {
	c.connectionFailedIn(ctx, appOrg(app), githubAppAlertKey(app.ID), "github:"+app.Slug, "The GitHub App "+app.Slug+" is failing",
		fmt.Sprintf("Dock couldn't get a GitHub token for the App: %v. Deploys from GitHub and commit statuses wait until it can.", err), "dock github status")
}

func toGitHubApp(app store.GithubApp, org string) apitypes.GitHubApp {
	return apitypes.GitHubApp{
		ID: app.AppID, Slug: app.Slug, Name: app.Name, Owner: app.Owner, URL: app.HtmlUrl, Org: org,
		VerifiesInstalls: app.ClientSecret != nil, CreatedBy: app.CreatedBy, CreatedAt: app.CreatedAt,
	}
}

type assignedInstallation struct {
	org, account string
}

func (c *Core) appStatus(ctx context.Context, app store.GithubApp, org string, assigned map[int64]assignedInstallation, conns map[int64]int, all, ask bool) apitypes.GitHubAppStatus {
	out := apitypes.GitHubAppStatus{App: toGitHubApp(app, org), WebhookURL: c.hookURL(app.HookID), Installations: []apitypes.GitHubInstallation{}}
	var listed []repohost.Installation
	var err error
	if ask && (all || len(assigned) > 0) {
		var jwt string
		if jwt, err = c.appJWT(app); err == nil {
			listed, err = c.git.github.Installations(ctx, jwt)
		}
		if err != nil {
			out.InstallationsError = c.errorLine(err)
		}
	}
	seen := map[int64]bool{}
	for _, i := range listed {
		as, ok := assigned[i.ID]
		if !ok && !all {
			continue
		}
		seen[i.ID] = true
		out.Installations = append(out.Installations, apitypes.GitHubInstallation{
			ID: i.ID, Account: i.Account.Login, AccountType: i.Account.Type, Repositories: i.RepositorySelection,
			Org: as.org, Connections: conns[i.ID], Suspended: i.SuspendedAt != nil, URL: i.HTMLURL,
		})
	}
	for id, as := range assigned {
		if !seen[id] {
			out.Installations = append(out.Installations, apitypes.GitHubInstallation{
				ID: id, Account: as.account, Org: as.org, Connections: conns[id], Missing: ask && err == nil,
			})
		}
	}
	sorted.By(out.Installations, func(x, y apitypes.GitHubInstallation) int { return cmp.Compare(x.ID, y.ID) })
	return out
}

func (c *Core) installationConnections(ctx context.Context) (map[int64]int, error) {
	counts, err := c.store.CountInstallationConnections(ctx)
	conns := make(map[int64]int, len(counts))
	for _, n := range counts {
		conns[n.InstallationID] = int(n.Connections)
	}
	return conns, err
}

// GitHubStatus describes every App, where each receives pushes, and its
// installations: for the platform's Apps GitHub's list merged with Dock's
// assignments, for orgs' own the installations Dock has recorded.
// Operators only.
func (c *Core) GitHubStatus(ctx context.Context, a Actor) (apitypes.GitHubStatus, error) {
	if err := a.requirePlatform(PlatformView, "reading the GitHub App"); err != nil {
		return apitypes.GitHubStatus{}, err
	}
	out := apitypes.GitHubStatus{
		HooksHint: c.hooksHint(), CallbackURL: c.dockURL() + GitHubUserCallbackPath,
		Apps: []apitypes.GitHubAppStatus{}, Installations: []apitypes.GitHubInstallation{},
	}
	orgs, err := c.store.ListOrgSlugs(ctx)
	if err != nil {
		return out, err
	}
	out.Orgs = orgs
	apps, err := c.store.ListGitHubApps(ctx)
	if err != nil || len(apps) == 0 {
		return out, err
	}
	rows, err := c.store.ListGitHubInstallations(ctx)
	if err != nil {
		return out, err
	}
	conns, err := c.installationConnections(ctx)
	if err != nil {
		return out, err
	}
	byApp := map[int64]map[int64]assignedInstallation{}
	for _, r := range rows {
		if byApp[r.AppID] == nil {
			byApp[r.AppID] = map[int64]assignedInstallation{}
		}
		byApp[r.AppID][r.InstallationID] = assignedInstallation{org: r.OrgSlug, account: r.Account}
	}

	for _, r := range apps {
		platform := r.GithubApp.OrgID == nil
		out.Apps = append(out.Apps, c.appStatus(ctx, r.GithubApp, r.OrgSlug, byApp[r.GithubApp.ID], conns, platform, platform))
	}
	if first := out.Apps[0]; first.App.Org == "" {
		out.App, out.WebhookURL, out.Installations, out.InstallationsError = &first.App, first.WebhookURL, first.Installations, first.InstallationsError
	}
	return out, nil
}

var githubLoginRe = regexp.MustCompile(`^[A-Za-z0-9](-?[A-Za-z0-9]){0,38}$`)

// StartGitHubApp begins registering an App: the platform's (platform, for
// operators) or the actor's org's own (for its unlimited admins, always
// private). It returns the state for the page that posts the manifest to
// GitHub (GitHubManifest). Needs a public address, since GitHub delivers
// pushes there.
func (c *Core) StartGitHubApp(ctx context.Context, a Actor, platform bool, req apitypes.GitHubAppRequest) (string, error) {
	owner, err := connectionsIn(a, platform, "creating a GitHub App")
	if err != nil {
		return "", err
	}
	var org store.Org
	if owner != 0 {
		if req.Public {
			return "", invalid("an organization's own GitHub App is private: only its GitHub account installs it. An operator makes a public App for every organization with `dock github app create --platform --public`")
		}
		if org, err = c.store.GetOrg(ctx, owner); err != nil {
			return "", err
		}
	}
	login := strings.TrimSpace(req.Owner)
	if login != "" && !githubLoginRe.MatchString(login) {
		return "", invalid("%q is not a GitHub organization name", login)
	}
	if c.hooksHost() == "" {
		return "", invalid("GitHub needs a public address to send pushes to; an operator sets one with `dock address set <hostname>`")
	}
	if err := appRoom(ctx, c.store.Queries, owner); err != nil {
		return "", err
	}
	return c.git.app.startFlow(githubFlow{kind: flowManifest, actor: a, org: org, owner: login, hookID: randomHex(16), public: req.Public}), nil
}

func appRoom(ctx context.Context, q *store.Queries, owner int64) error {
	apps, err := q.ListOrgGitHubApps(ctx, &owner)
	if err != nil {
		return err
	}
	if n := len(slices.DeleteFunc(apps, func(app store.GithubApp) bool { return appOrg(app) != owner })); n >= maxGitHubApps {
		return conflict("there are already %d GitHub Apps here, the most one owner has; remove one first with `dock github app remove <slug>`", n)
	}
	return nil
}

type githubManifest struct {
	Name           string `json:"name"`
	URL            string `json:"url"`
	Description    string `json:"description"`
	HookAttributes struct {
		URL    string `json:"url"`
		Active bool   `json:"active"`
	} `json:"hook_attributes"`
	RedirectURL        string            `json:"redirect_url"`
	SetupURL           string            `json:"setup_url"`
	SetupOnUpdate      bool              `json:"setup_on_update"`
	CallbackURLs       []string          `json:"callback_urls,omitempty"`
	Public             bool              `json:"public"`
	DefaultPermissions map[string]string `json:"default_permissions"`
	DefaultEvents      []string          `json:"default_events"`
}

// GitHubManifest returns where to post the App's manifest and the
// manifest itself, for a state from StartGitHubApp. origin is the Dock
// URL the browser has open; GitHub sends it back there unless Dock has a
// public address. Only the platform's Apps get an OAuth callback: an
// org's own doesn't check who installs it.
func (c *Core) GitHubManifest(state, origin string) (string, []byte, error) {
	f, err := c.git.app.flow(state, flowManifest, false)
	if err != nil {
		return "", nil, err
	}
	hook := c.hookURL(f.hookID)
	if hook == "" {
		return "", nil, invalid("GitHub needs a public address to send pushes to; an operator sets one with `dock address set <hostname>`")
	}
	base := cmp.Or(c.publicURL(), origin)
	m := githubManifest{
		Name:        appName(cmp.Or(f.org.Slug, c.hooksHost())),
		URL:         base,
		Description: "Deploys pushes and previews pull requests with Tempo Dock.",
		RedirectURL: base + GitHubAppCallbackPath,
		SetupURL:    base + GitHubInstallCallbackPath, SetupOnUpdate: true,
		Public: f.public,
		// Pull requests: write lets previews comment (ADR 0056).
		DefaultPermissions: map[string]string{"contents": "read", "metadata": "read", "statuses": "write", "pull_requests": "write"},
		DefaultEvents:      []string{"push", "pull_request"},
	}
	if f.org.ID == 0 {
		m.CallbackURLs = []string{base + GitHubUserCallbackPath}
	}
	m.HookAttributes.URL, m.HookAttributes.Active = hook, true
	b, err := json.Marshal(m)
	if err != nil {
		return "", nil, err
	}
	action := repohost.GitHubWeb + "/settings/apps/new"
	if f.owner != "" {
		action = repohost.GitHubWeb + "/organizations/" + f.owner + "/settings/apps/new"
	}
	return action + "?state=" + url.QueryEscape(state), b, nil
}

func appName(of string) string {
	name := "Tempo Dock " + strings.ReplaceAll(of, ".", "-")
	return strings.TrimSpace(name[:min(34, len(name))])
}

// CompleteGitHubApp finishes registering an App: it exchanges the code
// GitHub redirected with for the App's credentials and stores them,
// sealed. The state is the authority (see the top of this file).
func (c *Core) CompleteGitHubApp(ctx context.Context, code, state string) (apitypes.GitHubApp, error) {
	f, err := c.git.app.flow(state, flowManifest, true)
	if err != nil {
		return apitypes.GitHubApp{}, err
	}
	if !manifestCodeRe.MatchString(code) {
		return apitypes.GitHubApp{}, invalid("GitHub's redirect has no valid code; start again with `dock github app create`")
	}
	created, err := c.git.github.ConvertManifest(ctx, code)
	if err != nil {
		return apitypes.GitHubApp{}, err
	}
	if _, err := repohost.ParseAppKey([]byte(created.PEM)); err != nil {
		return apitypes.GitHubApp{}, err
	}
	key, err := c.box.Seal([]byte(created.PEM), appKeyAAD(f.hookID))
	if err != nil {
		return apitypes.GitHubApp{}, err
	}
	secret, err := c.box.Seal([]byte(created.WebhookSecret), appWebhookSecretAAD(f.hookID))
	if err != nil {
		return apitypes.GitHubApp{}, err
	}
	var clientSecret []byte
	if f.org.ID == 0 && created.ClientID != "" && created.ClientSecret != "" {
		if clientSecret, err = c.box.Seal([]byte(created.ClientSecret), appClientSecretAAD(f.hookID)); err != nil {
			return apitypes.GitHubApp{}, err
		}
	}
	var orgID *int64
	if f.org.ID != 0 {
		orgID = &f.org.ID
	}
	var row store.GithubApp
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if err := appRoom(ctx, q, f.org.ID); err != nil {
			return err
		}
		row, err = q.CreateGitHubApp(ctx, store.CreateGitHubAppParams{
			OrgID: orgID, AppID: created.ID, HookID: f.hookID, Slug: oneline.Clean(created.Slug, 100), Name: oneline.Clean(created.Name, 100),
			Owner: oneline.Clean(created.Owner.Login, 39), OwnerID: created.Owner.ID, HtmlUrl: oneline.Clean(created.HTMLURL, 200),
			PrivateKey: key, WebhookSecret: secret, ClientID: oneline.Clean(created.ClientID, 100), ClientSecret: clientSecret,
			CreatedBy: f.actor.Name, CreatedAt: now(),
		})
		return err
	})
	switch {
	case store.IsUnique(err):
		return apitypes.GitHubApp{}, conflict("Dock already has the GitHub App %s", created.Slug)
	case CodeOf(err) == apitypes.CodeConflict:

		return apitypes.GitHubApp{}, conflict("%s. GitHub made the App %s anyway: delete it in its settings on GitHub (%s)", strings.TrimSuffix(c.errorLine(err), "."), oneline.Clean(created.Slug, 100), oneline.Clean(created.HTMLURL, 200))
	}
	if err != nil {
		return apitypes.GitHubApp{}, err
	}
	in := f.actor
	in.OrgID, in.OrgSlug = f.org.ID, f.org.Slug
	c.audit(ctx, cfAudit(in, f.org.ID), "github.app_create", nil, nil, row.Slug, fmt.Sprintf("created the GitHub App %s on %s", row.Slug, row.Owner))
	return toGitHubApp(row, f.org.Slug), nil
}

var manifestCodeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

func (c *Core) manageApp(ctx context.Context, a Actor, slug, action string) (store.GithubApp, error) {
	app, err := c.store.GetGitHubAppBySlug(ctx, strings.TrimSpace(slug))
	if err != nil && !store.IsNotFound(err) {
		return app, err
	}
	if err == nil && (app.OrgID == nil || a.Operator) {
		return app, a.requirePlatform(PlatformSettings, action)
	}
	if err := a.requireUnlimited(apitypes.ScopeAdmin, action); err != nil {
		return app, err
	}
	if err != nil || appOrg(app) != a.OrgID {
		return app, notFound("no GitHub App %q; `dock github installations` lists the organization's", slug)
	}
	return app, nil
}

// RemoveGitHubApp forgets an App and its installations' assignments.
// Services connected through it stay connected but can't fetch until they
// reconnect, or another App's installation assigned to their org delivers
// a push or pull request for their repository (adoptAppConnections). The
// App itself stays on GitHub; delete it there.
func (c *Core) RemoveGitHubApp(ctx context.Context, a Actor, slug string) error {
	app, err := c.manageApp(ctx, a, slug, "removing a GitHub App")
	if err != nil {
		return err
	}
	if err := c.store.DeleteGitHubApp(ctx, app.ID); err != nil {
		return err
	}
	c.git.app.forgetTokens(0)
	summary := "removed the GitHub App " + app.Slug
	switch org := appOrg(app); {
	case org == 0:
		c.audit(ctx, a.platform(), "github.app_remove", nil, nil, app.Slug, summary)
	case a.Operator && a.OrgID != org:
		// An operator removing an org's own App: both logs (ADR 0062).
		o, err := c.store.GetOrg(ctx, org)
		if err != nil {
			return err
		}
		c.auditBoth(ctx, a, o, "github.app_remove", summary)
	default:
		c.audit(ctx, a, "github.app_remove", nil, nil, app.Slug, summary)
	}
	c.connectionWorks(ctx, githubAppAlertKey(app.ID))
	return nil
}

// StartGitHubInstall returns the install link of an App for an org:
// Dock's start page at origin (or Dock's public address), which only a's
// person may open (BindGitHubInstall) and which goes on to the App's
// install page on GitHub. GitHub's redirect back (CompleteGitHubInstall)
// then leads to the installation being the org's. An org's unlimited
// admins install for their own org (req.Org empty or theirs); operators
// for any. req.App picks one of the Apps the org may use, and may be left
// out while there is one. A person's credential only: a token of no
// one's has no browser to finish in.
func (c *Core) StartGitHubInstall(ctx context.Context, a Actor, req apitypes.GitHubInstallRequest, origin string) (apitypes.GitHubLink, error) {
	org, err := c.installOrg(ctx, a, strings.TrimSpace(req.Org))
	if err != nil {
		return apitypes.GitHubLink{}, err
	}
	if a.UserID == 0 {
		return apitypes.GitHubLink{}, invalid("a GitHub App is installed by a person, who finishes in the browser they are signed in to Dock with; run `dock login`, then `dock github install`")
	}
	app, err := c.installApp(ctx, org, strings.TrimSpace(req.App))
	if err != nil {
		return apitypes.GitHubLink{}, err
	}
	if app.OrgID == nil && app.ClientSecret == nil && !a.Operator {
		return apitypes.GitHubLink{}, errNoAppClient()
	}
	state := c.git.app.startFlow(githubFlow{kind: flowInstall, actor: a, org: org, app: app.ID})
	return apitypes.GitHubLink{URL: cmp.Or(c.publicURL(), origin) + GitHubInstallStartPath + "?state=" + url.QueryEscape(state)}, nil
}

func (c *Core) orgApps(ctx context.Context, org int64) ([]store.GithubApp, error) {
	apps, err := c.store.ListOrgGitHubApps(ctx, &org)
	sorted.By(apps, func(x, y store.GithubApp) int {
		return cmp.Or(cmp.Compare(appOrg(y), appOrg(x)), cmp.Compare(x.ID, y.ID))
	})
	return apps, err
}

func (c *Core) installApp(ctx context.Context, org store.Org, slug string) (store.GithubApp, error) {
	apps, err := c.orgApps(ctx, org.ID)
	if err != nil {
		return store.GithubApp{}, err
	}
	if slug != "" {
		for _, app := range apps {
			if app.Slug == slug {
				return app, nil
			}
		}
		return store.GithubApp{}, notFound("org %s has no GitHub App %q; `dock github installations` lists the ones it may install", org.Slug, slug)
	}
	switch len(apps) {
	case 0:
		return store.GithubApp{}, noGitHubApp()
	case 1:
		return apps[0], nil
	}
	slugs := make([]string, len(apps))
	for i, app := range apps {
		slugs[i] = app.Slug
	}
	return store.GithubApp{}, invalid("org %s may install several GitHub Apps (%s); name one with --app", org.Slug, strings.Join(slugs, ", "))
}

// BindGitHubInstall opens an install link for a, the session of the
// browser it was opened in: if a is the person who asked for the link,
// it binds the flow to that browser and returns the App's install page on
// GitHub to go on to, and the binding for the browser's cookie. Someone
// else's link is refused, so a link sent to a GitHub account's owner
// can't install their account for the sender's org.
func (c *Core) BindGitHubInstall(ctx context.Context, a Actor, state string) (redirect, binding string, err error) {
	binding, id, err := c.git.app.bind(state, a.UserID)
	if err != nil {
		return "", "", err
	}
	app, err := c.githubApp(ctx, id)
	if err != nil {
		return "", "", err
	}
	return app.HtmlUrl + "/installations/new?state=" + url.QueryEscape(state), binding, nil
}

func (c *Core) installOrg(ctx context.Context, a Actor, slug string) (store.Org, error) {
	const action = "installing the GitHub App"
	if a.Operator && slug != "" {
		return c.orgNamed(ctx, slug)
	}
	if err := a.requireUnlimited(apitypes.ScopeAdmin, action); err != nil {
		return store.Org{}, err
	}
	if slug != "" && slug != a.OrgSlug {
		if to, _, err := c.movedSlug(ctx, slug); err != nil {
			return store.Org{}, err
		} else if to != a.OrgSlug {
			return store.Org{}, errf(apitypes.CodeForbidden, "an organization's admins install GitHub Apps for their own organization only; an operator installs one for org %s", slug)
		}
	}
	org, err := c.store.GetOrg(ctx, a.OrgID)
	if store.IsNotFound(err) {
		return org, notFound("no organization to install the GitHub App for; pass --org")
	}
	return org, err
}

func (c *Core) recordOrgInstallation(ctx context.Context, a Actor, app store.GithubApp, inst repohost.Installation) error {
	org := appOrg(app)
	if org == 0 {
		return fmt.Errorf("recordOrgInstallation: %s is the platform's App", app.Slug)
	}
	account := oneline.Clean(inst.Account.Login, 39)
	if inst.Account.ID != app.OwnerID {
		return errf(apitypes.CodeForbidden, "the GitHub App %s is installed on %s, which doesn't own it, so Dock doesn't deploy from it; install it on %s, the account that owns it", app.Slug, account, app.Owner)
	}
	if err := c.store.SetGitHubInstallation(ctx, store.SetGitHubInstallationParams{
		InstallationID: inst.ID, AppID: app.ID, OrgID: org, Account: account, AssignedBy: a.Name, AssignedAt: now(),
	}); err != nil {
		return err
	}
	in := a.InOrg(org)
	c.audit(ctx, in, "github.install_assign", nil, nil, account, fmt.Sprintf("the organization deploys from %s's repositories through its GitHub App %s (installation %d)", account, app.Slug, inst.ID))
	return nil
}

// AssignGitHubInstallation lets an org deploy from an installation of a
// platform App (req.App, or whichever has it), moving it from another
// org if needed (that org's services stop fetching from it). Operators
// only.
func (c *Core) AssignGitHubInstallation(ctx context.Context, a Actor, id int64, req apitypes.GitHubInstallRequest) error {
	if err := a.requirePlatform(PlatformSettings, "assigning a GitHub App installation"); err != nil {
		return err
	}
	if strings.TrimSpace(req.Org) == "" {
		return invalid("name the org to assign installation %d to", id)
	}
	org, err := c.orgNamed(ctx, req.Org)
	if err != nil {
		return err
	}
	app, inst, err := c.platformInstallation(ctx, id, strings.TrimSpace(req.App))
	if err != nil {
		return err
	}
	return c.assignInstallation(ctx, a, app, inst, org, true)
}

func (c *Core) platformInstallation(ctx context.Context, id int64, slug string) (store.GithubApp, repohost.Installation, error) {
	apps, err := c.orgApps(ctx, 0)
	if err != nil {
		return store.GithubApp{}, repohost.Installation{}, err
	}
	for _, app := range apps {
		if slug != "" && app.Slug != slug {
			continue
		}
		jwt, err := c.appJWT(app)
		if err != nil {
			return app, repohost.Installation{}, err
		}
		inst, err := c.git.github.Installation(ctx, jwt, id)
		if CodeOf(err) == apitypes.CodeNotFound {
			continue
		}
		return app, inst, err
	}
	if slug != "" {
		return store.GithubApp{}, repohost.Installation{}, notFound("the platform has no GitHub App %q with installation %d; see `dock github status`", slug, id)
	}
	return store.GithubApp{}, repohost.Installation{}, notFound("no GitHub App of the platform has installation %d; see `dock github status`", id)
}

func (c *Core) assignInstallation(ctx context.Context, a Actor, app store.GithubApp, inst repohost.Installation, org store.Org, move bool) error {
	if app.OrgID != nil {
		return fmt.Errorf("assignInstallation: %s is an org's App", app.Slug)
	}
	account := oneline.Clean(inst.Account.Login, 39)
	var err error
	if move {
		err = c.store.SetGitHubInstallation(ctx, store.SetGitHubInstallationParams{
			InstallationID: inst.ID, AppID: app.ID, OrgID: org.ID, Account: account, AssignedBy: a.Name, AssignedAt: now(),
		})
	} else {
		var n int64
		n, err = c.store.ClaimGitHubInstallation(ctx, store.ClaimGitHubInstallationParams{
			InstallationID: inst.ID, AppID: app.ID, OrgID: org.ID, Account: account, AssignedBy: a.Name, AssignedAt: now(),
		})
		if err == nil && n == 0 {
			err = conflict("installation %d (%s) is assigned to another org; to move it to org %s, an operator runs `dock github assign %d %s`", inst.ID, account, org.Slug, inst.ID, org.Slug)
		}
	}
	if err != nil {
		return err
	}
	in := a
	in.OrgID, in.OrgSlug = org.ID, org.Slug
	c.audit(ctx, in, "github.install_assign", nil, nil, account, fmt.Sprintf("org %s deploys from %s's repositories through the GitHub App %s (installation %d)", org.Slug, account, app.Slug, inst.ID))
	return nil
}

// UnassignGitHubInstallation stops an org deploying from an installation.
// Operators unassign any; an org's unlimited admins their own org's
// (another org's is not found for them). Audited in the org's log.
func (c *Core) UnassignGitHubInstallation(ctx context.Context, a Actor, id int64) error {
	const action = "unassigning a GitHub App installation"
	if !a.Operator {
		if err := a.requireUnlimited(apitypes.ScopeAdmin, action); err != nil {
			return err
		}
	}
	inst, err := c.store.GetGitHubInstallation(ctx, id)
	if err != nil && !store.IsNotFound(err) {
		return err
	}
	switch {
	case !a.Operator && (err != nil || inst.OrgID != a.OrgID):
		return notFound("installation %d is not assigned to this organization; `dock github installations` lists its own", id)
	case err != nil:
		return notFound("installation %d is not assigned to an org; see `dock github status`", id)
	}
	if err := c.store.DeleteGitHubInstallation(ctx, id); err != nil {
		return err
	}
	c.git.app.forgetTokens(id)
	in := a
	in.OrgID = inst.OrgID
	c.audit(ctx, in, "github.install_unassign", nil, nil, inst.Account, fmt.Sprintf("stopped deploying from %s's repositories through the GitHub App (installation %d)", inst.Account, id))
	return nil
}

// GitHubOrgStatus describes the Apps the actor's org may deploy through:
// its own, with every installation GitHub lists for each, and the
// platform's, with the org's installations of them (GitHub is asked only
// when the org has some). For the org's unlimited admins; operators see
// every installation in GitHubStatus.
func (c *Core) GitHubOrgStatus(ctx context.Context, a Actor) (apitypes.GitHubOrg, error) {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "reading the organization's GitHub App installations"); err != nil {
		return apitypes.GitHubOrg{}, err
	}
	out := apitypes.GitHubOrg{Apps: []apitypes.GitHubAppStatus{}, Installations: []apitypes.GitHubInstallation{}}
	apps, err := c.orgApps(ctx, a.OrgID)
	if err != nil || len(apps) == 0 {
		return out, err
	}
	own, err := c.store.ListOrgGitHubInstallations(ctx, a.OrgID)
	if err != nil {
		return out, err
	}
	conns, err := c.installationConnections(ctx)
	if err != nil {
		return out, err
	}
	for _, app := range apps {
		assigned := map[int64]assignedInstallation{}
		for _, r := range own {
			if r.AppID == app.ID {
				assigned[r.InstallationID] = assignedInstallation{org: a.OrgSlug, account: r.Account}
			}
		}
		org := ""
		if app.OrgID != nil {
			org = a.OrgSlug
		}
		st := c.appStatus(ctx, app, org, assigned, conns, app.OrgID != nil, true)
		out.Apps = append(out.Apps, st)
		if app.OrgID == nil && out.App == nil {
			out.App = &apitypes.GitHubOrgApp{Slug: app.Slug, Name: app.Name, Owner: app.Owner, URL: app.HtmlUrl}
			out.Installations, out.InstallationsError = st.Installations, st.InstallationsError
		}
	}
	return out, nil
}

func (c *Core) orgNamed(ctx context.Context, slug string) (store.Org, error) {
	org, err := c.orgBySlug(ctx, strings.TrimSpace(slug))
	if store.IsNotFound(err) {
		return org, notFound("no org %q; see `dock org list`", slug)
	}
	return org, err
}

// GitHubRepos lists the repositories the caller's org can connect
// through its Apps' installations, the newest push first, with the org's
// services that deploy from each. A repository two installations read is
// listed once. Scope: deploy.
func (c *Core) GitHubRepos(ctx context.Context, a Actor) (apitypes.GitHubRepos, error) {
	if err := a.require(apitypes.ScopeDeploy, "listing GitHub repositories"); err != nil {
		return apitypes.GitHubRepos{}, err
	}
	out := apitypes.GitHubRepos{Repos: []apitypes.GitHubRepo{}}
	insts, err := c.store.ListOrgGitHubInstallations(ctx, a.OrgID)
	if err != nil || len(insts) == 0 {
		return out, err
	}

	apps, err := c.orgApps(ctx, a.OrgID)
	if err != nil {
		return out, err
	}
	appOf := make(map[int64]store.GithubApp, len(apps))
	for _, app := range apps {
		appOf[app.ID] = app
	}
	seen := map[int64]bool{}
	for _, inst := range insts {
		app, ok := appOf[inst.AppID]
		if !ok {
			continue
		}
		token, err := c.appInstallationToken(ctx, app, inst.InstallationID)
		if err != nil {
			return out, err
		}
		repos, more, err := c.git.github.InstallationRepos(ctx, token, maxGitHubRepos-len(out.Repos))
		if err != nil {
			return out, err
		}
		for _, r := range repos {
			if seen[r.ID] {
				continue
			}
			seen[r.ID] = true
			out.Repos = append(out.Repos, apitypes.GitHubRepo{ID: r.ID, FullName: r.FullName, DefaultBranch: r.DefaultBranch, Private: r.Private, PushedAt: r.PushedAt})
		}
		if more || len(out.Repos) >= maxGitHubRepos {
			out.Truncated = true
			break
		}
	}
	used, err := c.store.ListOrgGitServices(ctx, a.OrgID)
	if err != nil {
		return out, err
	}
	for i, r := range out.Repos {
		out.Repos[i].UsedBy = usedBy(used, repohost.Repo{ID: r.ID, FullName: r.FullName}, nil)
	}
	sorted.By(out.Repos, func(x, y apitypes.GitHubRepo) int {
		switch {
		case x.PushedAt != nil && y.PushedAt != nil && !x.PushedAt.Equal(*y.PushedAt):
			return y.PushedAt.Compare(*x.PushedAt)
		case (x.PushedAt == nil) != (y.PushedAt == nil):
			if x.PushedAt == nil {
				return 1
			}
			return -1
		}
		return strings.Compare(strings.ToLower(x.FullName), strings.ToLower(y.FullName))
	})
	return out, nil
}

type appInstall struct {
	app, id int64
}

func (c *Core) appRepo(ctx context.Context, org store.Org, repo string) (appInstall, repohost.Repo, error) {
	apps, err := c.orgApps(ctx, org.ID)
	if err != nil {
		return appInstall{}, repohost.Repo{}, err
	}
	owner, _, _ := strings.Cut(repo, "/")
	var refused error
	for _, app := range apps {
		jwt, err := c.appJWT(app)
		if err != nil {
			return appInstall{}, repohost.Repo{}, err
		}
		inst, err := c.git.github.RepoInstallation(ctx, jwt, repo)
		if CodeOf(err) == apitypes.CodeNotFound {
			continue
		}
		if err != nil {
			return appInstall{}, repohost.Repo{}, err
		}
		assigned, err := c.store.GetGitHubInstallation(ctx, inst.ID)
		if err != nil && !store.IsNotFound(err) {
			return appInstall{}, repohost.Repo{}, err
		}
		if err != nil || assigned.OrgID != org.ID {
			if refused == nil {
				refused = c.notOrgsInstallation(app, inst, org, repo)
			}
			continue
		}
		at := appInstall{app: app.ID, id: inst.ID}
		token, err := c.installationToken(ctx, at.app, at.id)
		if err != nil {
			return appInstall{}, repohost.Repo{}, err
		}
		r, err := c.git.github.Repo(ctx, token, repo)
		if err != nil {
			return appInstall{}, repohost.Repo{}, err
		}
		if r.ID == 0 || !repoRe.MatchString(r.FullName) {
			return appInstall{}, repohost.Repo{}, fmt.Errorf("GitHub described %s without an ID or name", repo)
		}
		return at, r, nil
	}
	if refused != nil {
		return appInstall{}, repohost.Repo{}, refused
	}
	return appInstall{}, repohost.Repo{}, notFound("no GitHub App org %s may use is installed on %s; an admin of org %s installs one on %s's account (Settings > GitHub, or `dock github install`), or connect with --mode webhook", org.Slug, repo, org.Slug, owner)
}

func (c *Core) notOrgsInstallation(app store.GithubApp, inst repohost.Installation, org store.Org, repo string) error {
	account := oneline.Clean(inst.Account.Login, 39)
	if app.OrgID != nil {
		if inst.Account.ID != app.OwnerID {
			return errf(apitypes.CodeForbidden, "the GitHub App %s reads %s through an installation on %s, which doesn't own the App, so Dock doesn't deploy from it", app.Slug, repo, account)
		}
		return errf(apitypes.CodeForbidden, "Dock hasn't recorded the GitHub App %s's installation on %s yet; install it again from Dock (Settings > GitHub, or `dock github install --app %s`)", app.Slug, account, app.Slug)
	}
	return errf(apitypes.CodeForbidden, "the GitHub App %s reads %s through %s's installation, which org %s may not deploy from; an operator assigns it with `dock github assign %d %s`",
		app.Slug, repo, account, org.Slug, inst.ID, org.Slug)
}

func (c *Core) gitCred(ctx context.Context, ss svcScope, conn store.GitConnection) (repohost.Cred, error) {
	if conn.InstallationID == 0 {
		token, err := c.gitToken(conn)
		return repohost.Cred{Token: token}, err
	}
	inst, err := c.store.GetGitHubInstallation(ctx, conn.InstallationID)
	if err != nil && !store.IsNotFound(err) {
		return repohost.Cred{}, err
	}
	if err != nil || inst.OrgID != ss.project.OrgID {
		return repohost.Cred{}, errf(apitypes.CodeForbidden, "the GitHub App installation that reads %s is no longer assigned to this org; see Settings > GitHub (`dock github installations`), or reconnect with `dock git connect %s --mode webhook`", conn.Repo, conn.Repo)
	}
	token, err := c.installationToken(ctx, inst.AppID, conn.InstallationID)
	return repohost.Cred{Token: token, Kind: repohost.CredInstall}, err
}
