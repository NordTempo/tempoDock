package core

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/perms"
	"github.com/NordTempo/tempoDock/internal/sorted"
)

// The shadow (ADR 0080, phase 3): today's checks decide, and beside each
// the permission model computes its own answer from the same state:
// today's role, scope and limits as the grants the migration will make
// (a person's role as their seeded group at the org, a token's scope as
// its group's permissions at its limit's place). Every disagreement is
// counted and logged once, so a release can show the model agrees with
// what decides today before it decides (phase 4). Tests fail on any.

type actionKey struct {
	need   apitypes.Scope
	action string
}

var actionPerms = map[actionKey]perms.Perm{
	{apitypes.ScopeAdmin, "reading groups"}:                                     perms.MembersRead,
	{apitypes.ScopeAdmin, "managing groups"}:                                    perms.MembersManage,
	{apitypes.ScopeRead, "reading your access"}:                                 perms.EnvView,
	{apitypes.ScopeAdmin, "removing alert channels"}:                            perms.AlertsManage,
	{apitypes.ScopeAdmin, "testing alert channels"}:                             perms.AlertsManage,
	{apitypes.ScopeAdmin, "changing alert channels"}:                            perms.AlertsManage,
	{apitypes.ScopeDeploy, "editing an incident update"}:                        perms.StatusPagesPost,
	{apitypes.ScopeRead, "reading a site"}:                                      perms.AnalyticsRead,
	{apitypes.ScopeRead, "applying a project file to a new project"}:            perms.EnvView,
	{apitypes.ScopeAdmin, "adding Cloudflare connections"}:                      perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "adding DNS connections"}:                             perms.ConnectionsManage,
	{apitypes.ScopeDeploy, "adding a funnel"}:                                   perms.AnalyticsWrite,
	{apitypes.ScopeRead, "adding a funnel"}:                                     perms.AnalyticsRead,
	{apitypes.ScopeDeploy, "adding a goal"}:                                     perms.AnalyticsWrite,
	{apitypes.ScopeRead, "adding a goal"}:                                       perms.AnalyticsRead,
	{apitypes.ScopeAdmin, "adding alert channels"}:                              perms.AlertsManage,
	{apitypes.ScopeAdmin, "adding redirects"}:                                   perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "changing Cloudflare connections"}:                    perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "changing DNS connections"}:                           perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "managing agent rules"}:                               perms.AgentsManage,
	{apitypes.ScopeAdmin, "reading agent rules"}:                                perms.MembersRead,
	{apitypes.ScopeAdmin, "managing roles"}:                                     perms.RolesManage,
	{apitypes.ScopeAdmin, "reading roles"}:                                      perms.MembersRead,
	{apitypes.ScopeAdmin, "changing redirects"}:                                 perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "retrying redirects"}:                                 perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "removing an ignore in the whole organization"}:       perms.OrgSettings,
	{apitypes.ScopeDeploy, "applying a project file to a new project"}:          perms.ProjectsCreate,
	{apitypes.ScopeAdmin, "approving access requests"}:                          perms.Approve,
	{apitypes.ScopeDeploy, "changing a site"}:                                   perms.AnalyticsWrite,
	{apitypes.ScopeRead, "changing a site"}:                                     perms.AnalyticsRead,
	{apitypes.ScopeDeploy, "changing an incident"}:                              perms.StatusPagesPost,
	{apitypes.ScopeAdmin, "changing roles"}:                                     perms.MembersManage,
	{apitypes.ScopeAdmin, "deleting a project"}:                                 perms.ProjectManage,
	{apitypes.ScopeAdmin, "deleting an environment"}:                            perms.ProjectManage,
	{apitypes.ScopeDeploy, "ignoring a vulnerability"}:                          perms.ConfigWrite,
	{apitypes.ScopeRead, "ignoring a vulnerability"}:                            perms.EnvView,
	{apitypes.ScopeAdmin, "ignoring a vulnerability in the whole organization"}: perms.OrgSettings,
	{apitypes.ScopeAdmin, "installing the GitHub App"}:                          perms.ConnectionsManage,
	{apitypes.ScopeDeploy, "importing a dump"}:                                  perms.ConfigWrite,
	{apitypes.ScopeAdmin, "creating a GitHub App"}:                              perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "removing a GitHub App"}:                              perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "setting a GitHub App's client secret"}:               perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "listing Cloudflare connections"}:                     perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "listing DNS connections"}:                            perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "listing redirects"}:                                  perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "making a status page"}:                               perms.StatusPagesManage,
	{apitypes.ScopeDeploy, "opening an incident"}:                               perms.StatusPagesPost,
	{apitypes.ScopeDeploy, "posting an incident update"}:                        perms.StatusPagesPost,
	{apitypes.ScopeRead, "reading a site's analytics"}:                          perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading a site's funnels"}:                            perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading a site's goals"}:                              perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading a site's bots"}:                               perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading a site's sessions"}:                           perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading a site's journeys"}:                           perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading a site's pages"}:                              perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading a site's events"}:                             perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading a site's users"}:                              perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading a site's retention"}:                          perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading a site's tracking"}:                           perms.AnalyticsRead,
	{apitypes.ScopeAdmin, "reading alert channels"}:                             perms.AlertsManage,
	{apitypes.ScopeRead, "reading alerts"}:                                      perms.AlertsRead,
	{apitypes.ScopeRead, "reading incidents"}:                                   perms.StatusPagesRead,
	{apitypes.ScopeAdmin, "refreshing Cloudflare connections"}:                  perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "refreshing DNS connections"}:                         perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "rejecting access requests"}:                          perms.Approve,
	{apitypes.ScopeAdmin, "removing Cloudflare connections"}:                    perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "removing DNS connections"}:                           perms.ConnectionsManage,
	{apitypes.ScopeDeploy, "removing a funnel"}:                                 perms.AnalyticsWrite,
	{apitypes.ScopeRead, "removing a funnel"}:                                   perms.AnalyticsRead,
	{apitypes.ScopeDeploy, "removing a goal"}:                                   perms.AnalyticsWrite,
	{apitypes.ScopeRead, "removing a goal"}:                                     perms.AnalyticsRead,
	{apitypes.ScopeDeploy, "removing an ignore"}:                                perms.ConfigWrite,
	{apitypes.ScopeRead, "removing an ignore"}:                                  perms.EnvView,
	{apitypes.ScopeAdmin, "removing an incident"}:                               perms.StatusPagesManage,
	{apitypes.ScopeAdmin, "removing members"}:                                   perms.MembersManage,
	{apitypes.ScopeAdmin, "removing redirects"}:                                 perms.ConnectionsManage,
	{apitypes.ScopeDeploy, "resolving errors"}:                                  perms.ErrorsManage,
	{apitypes.ScopeDeploy, "ignoring errors"}:                                   perms.ErrorsManage,
	{apitypes.ScopeDeploy, "reopening errors"}:                                  perms.ErrorsManage,
	{apitypes.ScopeDeploy, "scheduling maintenance"}:                            perms.StatusPagesPost,
	{apitypes.ScopeDeploy, "turning analytics on for a service"}:                perms.AnalyticsWrite,
	{apitypes.ScopeDeploy, "moving a site"}:                                     perms.AnalyticsWrite,
	{apitypes.ScopeAdmin, "unassigning a GitHub App installation"}:              perms.ConnectionsManage,
	{apitypes.ScopeRead, "watching a site's replays"}:                           perms.AnalyticsReplays,
	{apitypes.ScopeRead, "reading a site's replays"}:                            perms.AnalyticsReplays,
	{apitypes.ScopeRead, "watching a site live"}:                                perms.AnalyticsRead,
	{apitypes.ScopeRead, "checking a site's tracking"}:                          perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading a site's public dashboard"}:                   perms.AnalyticsRead,
	{apitypes.ScopeDeploy, "adding a domain"}:                                   perms.DomainsWrite,
	// Uploaded certificates (ADR 0112) serve every project's domains, so
	// they take an org permission, held on the whole org.
	{apitypes.ScopeDeploy, "uploading a certificate"}:                                    perms.CertificatesManage,
	{apitypes.ScopeDeploy, "removing a certificate"}:                                     perms.CertificatesManage,
	{apitypes.ScopeDeploy, "listing certificates"}:                                       perms.CertificatesManage,
	{apitypes.ScopeAdmin, "adding a status page hook"}:                                   perms.StatusPagesManage,
	{apitypes.ScopeDeploy, "adding a volume"}:                                            perms.ConfigWrite,
	{apitypes.ScopeAdmin, "adding an outside uptime check"}:                              perms.StatusPagesManage,
	{apitypes.ScopeAdmin, "adding an uptime check"}:                                      perms.UptimeManage,
	{apitypes.ScopeAdmin, "adding log drains"}:                                           perms.EnvManage,
	{apitypes.ScopeAdmin, "adding uptime checks"}:                                        perms.UptimeManage,
	{apitypes.ScopeDeploy, "applying a project file"}:                                    perms.ConfigWrite,
	{apitypes.ScopeRead, "applying a project file"}:                                      perms.EnvView,
	{apitypes.ScopeDeploy, "applying staged changes"}:                                    perms.ConfigWrite,
	{apitypes.ScopeAdmin, "applying staged changes that archive a service"}:              perms.EnvManage,
	{apitypes.ScopeAdmin, "archiving a project"}:                                         perms.ProjectManage,
	{apitypes.ScopeAdmin, "renaming a service"}:                                          perms.EnvManage,
	{apitypes.ScopeAdmin, movingServices}:                                                perms.EnvManage,
	{apitypes.ScopeDeploy, movingServices}:                                               perms.ConfigWrite,
	{apitypes.ScopeAdmin, "archiving a service"}:                                         perms.EnvManage,
	{apitypes.ScopeAdmin, "archiving services a project file leaves out (--prune)"}:      perms.EnvManage,
	{apitypes.ScopeAdmin, "changing a status page"}:                                      perms.StatusPagesManage,
	{apitypes.ScopeAdmin, "changing a status page's components"}:                         perms.StatusPagesManage,
	{apitypes.ScopeAdmin, "changing alert settings"}:                                     perms.AlertsManage,
	{apitypes.ScopeAdmin, "changing an outside uptime check"}:                            perms.StatusPagesManage,
	{apitypes.ScopeAdmin, "changing an uptime check"}:                                    perms.UptimeManage,
	{apitypes.ScopeDeploy, "changing database settings"}:                                 perms.ConfigWrite,
	{apitypes.ScopeDeploy, "changing service settings"}:                                  perms.ConfigWrite,
	{apitypes.ScopeAdmin, "changing the analytics defaults"}:                             perms.AnalyticsManage,
	{apitypes.ScopeAdmin, "changing the organization's lock settings"}:                   perms.OrgSettings,
	{apitypes.ScopeAdmin, "changing the organization's environments"}:                    perms.OrgSettings,
	{apitypes.ScopeAdmin, "seeing the organization's servers"}:                           perms.OrgSettings,
	{apitypes.ScopeAdmin, "changing the organization's sign-in policy"}:                  perms.OrgSettings,
	{apitypes.ScopeAdmin, "changing when an environment sleeps"}:                         perms.EnvManage,
	{apitypes.ScopeDeploy, "changing who can open a service"}:                            perms.ConfigWrite,
	{apitypes.ScopeDeploy, "checking a domain"}:                                          perms.DomainsWrite,
	{apitypes.ScopeAdmin, "checking a status page's hostname"}:                           perms.StatusPagesManage,
	{apitypes.ScopeAdmin, "checking access requests"}:                                    perms.Approve,
	{apitypes.ScopeDeploy, "cloning an environment"}:                                     perms.EnvironmentsCreate,
	{apitypes.ScopeRead, "cloning an environment"}:                                       perms.EnvView,
	{apitypes.ScopeDeploy, "closing a preview"}:                                          perms.Deploy,
	{apitypes.ScopeDeploy, "refreshing a preview's data"}:                                perms.Deploy,
	{apitypes.ScopeDeploy, "connecting a GitHub repository"}:                             perms.ConfigWrite,
	{apitypes.ScopeDeploy, "changing watch paths"}:                                       perms.ConfigWrite,
	{apitypes.ScopeDeploy, "following a Compose file"}:                                   perms.ConfigWrite,
	{apitypes.ScopeAdmin, "staging archives for services a followed Compose file drops"}: perms.EnvManage,
	{apitypes.ScopeRead, "connecting to a service"}:                                      perms.EnvView,
	{apitypes.ScopeAdmin, "copying values into a clone"}:                                 perms.VariablesReadSecret,
	{apitypes.ScopeDeploy, "creating a project"}:                                         perms.ProjectsCreate,
	{apitypes.ScopeDeploy, "creating a service"}:                                         perms.ConfigWrite,
	{apitypes.ScopeDeploy, "using a template"}:                                           perms.ConfigWrite,
	{apitypes.ScopeAdmin, "saving an organization template"}:                             perms.OrgSettings,
	{apitypes.ScopeRead, "saving an organization template"}:                              perms.EnvView,
	{apitypes.ScopeAdmin, "removing an organization template"}:                           perms.OrgSettings,
	{apitypes.ScopeRead, "using a template"}:                                             perms.EnvView,
	{apitypes.ScopeRead, "reading templates"}:                                            perms.EnvView,
	{apitypes.ScopeDeploy, "creating an environment"}:                                    perms.EnvironmentsCreate,
	{apitypes.ScopeDeploy, "deleting a snapshot"}:                                        perms.ConfigWrite,
	{apitypes.ScopeAdmin, "deleting the organization"}:                                   perms.OrgSettings,
	{apitypes.ScopeDeploy, "canceling a deploy"}:                                         perms.Deploy,
	{apitypes.ScopeDeploy, "deploying"}:                                                  perms.Deploy,
	{apitypes.ScopeDeploy, "discarding staged changes"}:                                  perms.ConfigWrite,
	{apitypes.ScopeDeploy, "disconnecting a GitHub repository"}:                          perms.ConfigWrite,
	{apitypes.ScopeRead, "exporting a project"}:                                          perms.EnvView,
	{apitypes.ScopeRead, "following events"}:                                             perms.EnvView,
	{apitypes.ScopeAdmin, "ignoring a vulnerability for good"}:                           perms.OrgSettings,
	{apitypes.ScopeAdmin, "inviting people"}:                                             perms.MembersManage,
	{apitypes.ScopeRead, "leaving the organization"}:                                     perms.EnvView,
	{apitypes.ScopeDeploy, "listing Cloudflare zones"}:                                   perms.DomainsWrite,
	{apitypes.ScopeDeploy, "listing DNS zones"}:                                          perms.DomainsWrite,
	{apitypes.ScopeDeploy, "listing GitHub repositories"}:                                perms.ConfigWrite,
	{apitypes.ScopeDeploy, "listing a repository's branches"}:                            perms.ConfigWrite,
	{apitypes.ScopeDeploy, "listing a repository's directories"}:                         perms.ConfigWrite,
	{apitypes.ScopeRead, "listing a service's jobs"}:                                     perms.EnvView,
	{apitypes.ScopeRead, "reading the deploy queue"}:                                     perms.EnvView,
	{apitypes.ScopeRead, "listing a service's runs"}:                                     perms.EnvView,
	{apitypes.ScopeRead, "listing access requests"}:                                      perms.RequestsRead,
	{apitypes.ScopeRead, "listing backups"}:                                              perms.EnvView,
	{apitypes.ScopeRead, "listing domains"}:                                              perms.DomainsRead,
	{apitypes.ScopeRead, "listing environments"}:                                         perms.EnvView,
	{apitypes.ScopeAdmin, "listing invites"}:                                             perms.MembersManage,
	{apitypes.ScopeRead, "listing log drains"}:                                           perms.EnvView,
	{apitypes.ScopeRead, "listing organization variables"}:                               perms.VariablesRead,
	{apitypes.ScopeRead, "listing projects"}:                                             perms.EnvView,
	{apitypes.ScopeRead, "reading projects traffic"}:                                     perms.EnvView,
	{apitypes.ScopeAdmin, "listing registry credentials"}:                                perms.ConnectionsManage,
	{apitypes.ScopeRead, "listing releases"}:                                             perms.EnvView,
	{apitypes.ScopeRead, "listing services"}:                                             perms.EnvView,
	{apitypes.ScopeRead, "listing sites"}:                                                perms.AnalyticsRead,
	{apitypes.ScopeRead, "listing snapshots"}:                                            perms.EnvView,
	{apitypes.ScopeRead, "listing uptime checks"}:                                        perms.EnvView,
	{apitypes.ScopeRead, "listing domains without an uptime check"}:                      perms.EnvView,
	{apitypes.ScopeRead, "listing variables"}:                                            perms.VariablesRead,
	{apitypes.ScopeRead, "listing volumes"}:                                              perms.EnvView,
	{apitypes.ScopeAdmin, "locking an environment"}:                                      perms.EnvManage,
	{apitypes.ScopeAdmin, "managing tokens"}:                                             perms.AgentsManage,
	{apitypes.ScopeAdmin, "managing users"}:                                              perms.MembersManage,
	{apitypes.ScopeRead, "moving a site"}:                                                perms.AnalyticsRead,

	{apitypes.ScopeRead, "opening "}:                                             perms.EnvView,
	{apitypes.ScopeRead, "opening an incident"}:                                  perms.StatusPagesRead,
	{apitypes.ScopeDeploy, "pinning charts"}:                                     perms.ConfigWrite,
	{apitypes.ScopeDeploy, "putting an environment to sleep"}:                    perms.ServiceOperate,
	{apitypes.ScopeRead, "reading SBOMs"}:                                        perms.EnvView,
	{apitypes.ScopeDeploy, "reading a backup's log"}:                             perms.ConfigWrite,
	{apitypes.ScopeRead, "reading a job's runs"}:                                 perms.EnvView,
	{apitypes.ScopeRead, "reading a move"}:                                       perms.EnvView,
	{apitypes.ScopeRead, "reading a preview"}:                                    perms.EnvView,
	{apitypes.ScopeRead, "reading a project"}:                                    perms.EnvView,
	{apitypes.ScopeDeploy, "reading a run's output"}:                             perms.Run,
	{apitypes.ScopeRead, "reading a service"}:                                    perms.EnvView,
	{apitypes.ScopeDeploy, "reading a snapshot's log"}:                           perms.ConfigWrite,
	{apitypes.ScopeAdmin, "reading a status page's hooks"}:                       perms.StatusPagesManage,
	{apitypes.ScopeRead, "reading alert settings"}:                               perms.AlertsRead,
	{apitypes.ScopeRead, "reading an access request"}:                            perms.RequestsRead,
	{apitypes.ScopeRead, "reading an environment"}:                               perms.EnvView,
	{apitypes.ScopeRead, "reading app metrics"}:                                  perms.EnvView,
	{apitypes.ScopeRead, "reading backup settings"}:                              perms.EnvView,
	{apitypes.ScopeRead, "reading build logs"}:                                   perms.LogsRead,
	{apitypes.ScopeRead, "reading data access"}:                                  perms.EnvView,
	{apitypes.ScopeRead, "reading diagnoses"}:                                    perms.LogsRead,
	{apitypes.ScopeRead, "reading errors"}:                                       perms.LogsRead,
	{apitypes.ScopeRead, "reading ignores"}:                                      perms.EnvView,
	{apitypes.ScopeAdmin, "connecting a project to a shared database"}:           perms.DatabasesManage,
	{apitypes.ScopeAdmin, "disconnecting a project from a shared database"}:      perms.DatabasesManage,
	{apitypes.ScopeAdmin, "creating a shared database"}:                          perms.DatabasesManage,
	{apitypes.ScopeRead, "reading a shared database"}:                            perms.EnvView,
	{apitypes.ScopeAdmin, "giving a project a new password"}:                     perms.DatabasesManage,
	{apitypes.ScopeDeploy, "giving a project a new password"}:                    perms.VariablesWrite,
	{apitypes.ScopeAdmin, "restoring a project's data in a shared database"}:     perms.DatabasesManage,
	{apitypes.ScopeDeploy, "restoring a project's data in a shared database"}:    perms.VariablesWrite,
	{apitypes.ScopeAdmin, "deleting data of a shared database"}:                  perms.DatabasesManage,
	{apitypes.ScopeRead, "deleting data of a shared database"}:                   perms.EnvView,
	{apitypes.ScopeDeploy, "connecting a project to a shared database"}:          perms.VariablesWrite,
	{apitypes.ScopeDeploy, "disconnecting a project from a shared database"}:     perms.VariablesWrite,
	{apitypes.ScopeRead, "listing databases"}:                                    perms.EnvView,
	{apitypes.ScopeRead, "reading images"}:                                       perms.EnvView,
	{apitypes.ScopeRead, "reading logs"}:                                         perms.LogsRead,
	{apitypes.ScopeRead, "reading preview settings"}:                             perms.EnvView,
	{apitypes.ScopeRead, "reading previews"}:                                     perms.EnvView,
	{apitypes.ScopeRead, "reading releases"}:                                     perms.EnvView,
	{apitypes.ScopeRead, "reading service statistics"}:                           perms.EnvView,
	{apitypes.ScopeRead, "reading service traffic"}:                              perms.EnvView,
	{apitypes.ScopeRead, "reading outgoing requests"}:                            perms.EnvView,
	{apitypes.ScopeRead, "reading status pages"}:                                 perms.StatusPagesRead,
	{apitypes.ScopeRead, "reading the GitHub source"}:                            perms.EnvView,
	{apitypes.ScopeRead, "reading the analytics defaults"}:                       perms.AnalyticsRead,
	{apitypes.ScopeRead, "reading the audit log"}:                                perms.ActivityRead,
	{apitypes.ScopeRead, "reading the organization"}:                             perms.EnvView,
	{apitypes.ScopeAdmin, "reading the organization's GitHub App installations"}: perms.ConnectionsManage,
	{apitypes.ScopeRead, "reading the organization's lock settings"}:             perms.EnvView,
	{apitypes.ScopeRead, "listing the organization's environments"}:              perms.EnvView,
	{apitypes.ScopeRead, "reading traces"}:                                       perms.LogsRead,
	{apitypes.ScopeRead, "reading vulnerabilities"}:                              perms.EnvView,
	{apitypes.ScopeRead, "reading who can open a service"}:                       perms.EnvView,
	{apitypes.ScopeDeploy, "redeploying"}:                                        perms.Deploy,
	{apitypes.ScopeDeploy, "removing a domain"}:                                  perms.DomainsWrite,
	{apitypes.ScopeDeploy, "removing a job"}:                                     perms.ConfigWrite,
	{apitypes.ScopeAdmin, "removing a status page"}:                              perms.StatusPagesManage,
	{apitypes.ScopeAdmin, "removing a status page hook"}:                         perms.StatusPagesManage,
	{apitypes.ScopeAdmin, "removing an outside uptime check"}:                    perms.StatusPagesManage,
	{apitypes.ScopeAdmin, "removing an uptime check"}:                            perms.UptimeManage,
	{apitypes.ScopeAdmin, "removing log drains"}:                                 perms.EnvManage,
	{apitypes.ScopeAdmin, "removing organization variables"}:                     perms.OrgVariables,
	{apitypes.ScopeAdmin, "removing registry credentials"}:                       perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "renaming an environment"}:                             perms.ProjectManage,
	{apitypes.ScopeAdmin, "renaming a project"}:                                  perms.ProjectManage,
	{apitypes.ScopeAdmin, "renaming the organization"}:                           perms.OrgSettings,
	{apitypes.ScopeDeploy, "resolving alerts"}:                                   perms.AlertsResolve,
	{apitypes.ScopeDeploy, "restarting"}:                                         perms.ServiceOperate,
	{apitypes.ScopeDeploy, "restoring a backup"}:                                 perms.ConfigWrite,
	{apitypes.ScopeDeploy, "restoring a snapshot"}:                               perms.ConfigWrite,
	{apitypes.ScopeAdmin, "revealing secret values"}:                             perms.VariablesReadSecret,
	{apitypes.ScopeAdmin, "revoking invites"}:                                    perms.MembersManage,
	{apitypes.ScopeDeploy, "rolling back"}:                                       perms.ServiceOperate,
	{apitypes.ScopeDeploy, "running a backup"}:                                   perms.ConfigWrite,
	{apitypes.ScopeDeploy, "running a command"}:                                  perms.Run,
	{apitypes.ScopeAdmin, actionShell}:                                           perms.Shell,
	{apitypes.ScopeDeploy, "running a job"}:                                      perms.Run,
	{apitypes.ScopeDeploy, "scanning images"}:                                    perms.Deploy,
	{apitypes.ScopeDeploy, "checking for a newer image"}:                         perms.Deploy,
	{apitypes.ScopeDeploy, "changing image updates"}:                             perms.Deploy,
	{apitypes.ScopeRead, "scheduling maintenance"}:                               perms.StatusPagesRead,
	{apitypes.ScopeDeploy, "setting a job"}:                                      perms.ConfigWrite,
	{apitypes.ScopeAdmin, "setting organization variables"}:                      perms.OrgVariables,
	{apitypes.ScopeAdmin, "setting registry credentials"}:                        perms.ConnectionsManage,
	{apitypes.ScopeAdmin, "setting up previews"}:                                 perms.ProjectManage,
	{apitypes.ScopeDeploy, "setting variables"}:                                  perms.VariablesWrite,
	{apitypes.ScopeDeploy, "starting a service"}:                                 perms.ServiceOperate,
	{apitypes.ScopeDeploy, "stopping a service"}:                                 perms.ServiceOperate,
	{apitypes.ScopeDeploy, "switching references"}:                               perms.VariablesWrite,
	{apitypes.ScopeDeploy, "taking a snapshot"}:                                  perms.ConfigWrite,
	{apitypes.ScopeAdmin, "testing a status page hook"}:                          perms.StatusPagesManage,
	{apitypes.ScopeAdmin, "testing log drains"}:                                  perms.EnvManage,
	{apitypes.ScopeDeploy, "turning a job on or off"}:                            perms.ConfigWrite,
	{apitypes.ScopeDeploy, "turning analytics off for a service"}:                perms.AnalyticsWrite,
	{apitypes.ScopeRead, "unlocking an environment"}:                             perms.EnvView,
	{apitypes.ScopeRead, "using the database panel"}:                             perms.EnvView,
	{apitypes.ScopeRead, "viewing staged changes"}:                               perms.EnvView,
	{apitypes.ScopeRead, "waiting for an access request"}:                        perms.RequestsRead,
	{apitypes.ScopeRead, "waking an environment"}:                                perms.EnvView,
}

var actionPrefixes = []struct {
	need   apitypes.Scope
	prefix string
	perm   perms.Perm
}{
	{apitypes.ScopeRead, "opening ", perms.EnvView},
}

func permFor(key actionKey) (perms.Perm, bool) {
	if p, ok := actionPerms[key]; ok {
		return p, true
	}
	for _, x := range actionPrefixes {
		if x.need == key.need && strings.HasPrefix(key.action, x.prefix) {
			return x.perm, true
		}
	}
	return 0, false
}

var shadowRecord struct {
	mu     sync.Mutex
	counts map[string]int64
}

var shadowLog atomic.Pointer[slog.Logger]

func recordShadow(a Actor, key actionKey, place string, old, model bool, why string) {
	k := fmt.Sprintf("%s %s: %q at %s: today %s, the model %s%s", a.Kind, key.need, key.action, place, verdict(old), verdict(model), why)
	shadowRecord.mu.Lock()
	if shadowRecord.counts == nil {
		shadowRecord.counts = map[string]int64{}
	}
	shadowRecord.counts[k]++
	first := shadowRecord.counts[k] == 1
	shadowRecord.mu.Unlock()
	if l := shadowLog.Load(); first && l != nil {
		l.Warn("access model disagrees with today's check (ADR 0080 shadow)", "check", k)
	}
}

func permOf(a Actor, key actionKey, place string) (perms.Perm, bool) {
	if p, ok := permFor(key); ok {
		return p, true
	}
	k := fmt.Sprintf("%s %s: %q at %s: no permission names this check (unmapped; people are refused)", a.Kind, key.need, key.action, place)
	shadowRecord.mu.Lock()
	if shadowRecord.counts == nil {
		shadowRecord.counts = map[string]int64{}
	}
	shadowRecord.counts[k]++
	first := shadowRecord.counts[k] == 1
	shadowRecord.mu.Unlock()
	if l := shadowLog.Load(); first && l != nil {
		l.Error("a permission check names no permission, so people are refused it: add it to actionPerms (ADR 0080)", "check", k)
	}
	return 0, false
}

func verdict(ok bool) string {
	if ok {
		return "allows"
	}
	return "refuses"
}

// ShadowReport is every disagreement seen since the daemon started, most
// frequent first: empty means the model agreed with every check.
func ShadowReport() []apitypes.AccessDisagreement {
	shadowRecord.mu.Lock()
	defer shadowRecord.mu.Unlock()
	out := make([]apitypes.AccessDisagreement, 0, len(shadowRecord.counts))
	for k, n := range shadowRecord.counts {
		out = append(out, apitypes.AccessDisagreement{Check: k, Count: n})
	}
	sorted.By(out, func(x, y apitypes.AccessDisagreement) int {
		if x.Count != y.Count {
			return int(y.Count - x.Count)
		}
		if x.Check < y.Check {
			return -1
		}
		return 1
	})
	return out
}

type grantEntry struct {
	project, env int64

	kinds uint8
	perms perms.Set
}

func (a Actor) modelAccess() grantEntry {
	return grantEntry{project: a.ProjectID, env: a.EnvironmentID, kinds: uint8(perms.AllKinds), perms: perms.OfScope(a.Scope)}
}

func (a Actor) shadowed() bool {
	return a.Kind != "system" && !a.platformOnly && a.OrgID != 0 && !a.hasGrants
}

func modelAllows(g grantEntry, perm perms.Perm, project, env int64, kind uint8) bool {
	if !g.perms.Has(perm) {
		return false
	}
	inProject := g.project == 0 || g.project == project
	every := g.kinds == uint8(perms.AllKinds)
	switch {
	case perm.Level() == perms.AtOrg || perm.Level() == perms.AtProject && project == 0:
		return g.project == 0 && g.env == 0 && every
	case perm.Level() == perms.AtProject:
		return inProject && g.env == 0 && every
	case project == 0:
		return true
	case env == 0:
		return inProject && (perm.Read() || g.env == 0 && every)
	}
	return inProject && (g.env == 0 || g.env == env) && g.kinds&kind != 0
}

func placeOf(project, env int64) string {
	switch {
	case env != 0:
		return "an environment"
	case project != 0:
		return "a project"
	}
	return "the org"
}

func (a Actor) shadow(need apitypes.Scope, action string, project, env int64, kind uint8, old bool) {
	if !a.shadowed() {
		return
	}
	key := actionKey{need, action}
	place := placeOf(project, env)
	perm, ok := permOf(a, key, place)
	if !ok {
		return
	}
	model := false
	if a.watchGrants {
		for _, g := range a.grants {
			if modelAllows(g, perm, project, env, kind) {
				model = true
				break
			}
		}
	} else {
		model = modelAllows(a.modelAccess(), perm, project, env, perms.Other)
	}
	if model != old {
		recordShadow(a, key, place, old, model, " ("+perm.String()+")")
	}
}

// AccessDisagreements is ShadowReport for an operator (platform.view):
// whether the permission model agreed with every check since the daemon
// started, before it decides (ADR 0080, phase 3).
func (c *Core) AccessDisagreements(_ context.Context, a Actor) ([]apitypes.AccessDisagreement, error) {
	if err := a.requirePlatform(PlatformView, "reading the permission model's disagreements"); err != nil {
		return nil, err
	}
	return ShadowReport(), nil
}
