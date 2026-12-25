import { Fragment, useState } from "react";
import type { AuditEvent } from "../../data/types";
import { clockSec, day } from "../../ui/format";
import { Actor, Long, Panel, Scroll } from "../../ui/kit";
import { AuditDetail } from "./AuditDetail";
import { AuditLogLink } from "./LogLink";

const words: Record<string, readonly [label: string, past: string]> = {
  "access_model.enforce": [
    "enforce permission model",
    "switched the permission model to enforce",
  ],
  "access_model.shadow": [
    "shadow permission model",
    "switched the permission model to shadow",
  ],
  "access.grant": ["give a one-off grant", "gave"],
  "access.revoke": ["end a grant", "ended"],
  "agent.grant": ["grant to token", "gave a role to"],
  "agents.bypass": [
    "agent rules bypass",
    "changed whether the agent rules apply to",
  ],
  "agents.rules": ["change agent rules", "changed"],
  "agents.settings": [
    "change agent settings",
    "changed what their agents may do:",
  ],
  "alert.channel_add": ["add alert channel", "added"],
  "alert.channel_email": ["move email channel", "moved onto Dock's email:"],
  "alert.channel_remove": ["remove alert channel", "removed"],
  "alert.channel_set": ["change alert channel", "changed"],
  "alert.channel_test": ["test alert channel", "sent a test alert to"],
  "alert.resolve": ["resolve alert", "resolved"],
  "alerts.vulns": [
    "change vulnerability alerts",
    "changed vulnerability alerts for",
  ],
  "analytics.defaults": ["change analytics defaults", "changed"],
  "analytics.disable": ["turn off analytics", "turned off analytics for"],
  "analytics.enable": ["turn on analytics", "turned on analytics for"],
  "analytics.funnel_add": ["add funnel", "added a funnel to"],
  "analytics.funnel_remove": ["remove funnel", "removed a funnel from"],
  "analytics.goal_add": ["add goal", "added a goal to"],
  "analytics.goal_remove": ["remove goal", "removed a goal from"],
  "analytics.move": ["move analytics store", "started moving analytics to"],
  "analytics.move_failed": [
    "analytics move failed",
    "failed to move analytics to",
  ],
  "analytics.moved": ["analytics store moved", "moved analytics to"],
  "analytics.off": ["turn off Dock Analytics", "turned off"],
  "analytics.on": ["turn on Dock Analytics", "turned on"],
  "analytics.replay_view": ["watch replay", "watched a replay of"],
  "analytics.server": ["place analytics store", "put the analytics store on"],
  "analytics.site": ["change site", "changed"],
  "analytics.site_move": ["move site", "moved"],
  "backup.check": ["start backup check", "started checking"],
  "backup.check_failed": ["backup check failed", "failed the check of"],
  "backup.checked": ["backups checked", "checked"],
  "backup.configure": ["configure backups", "configured"],
  "backup.drill": ["restore drill done", "drilled a restore of"],
  "backup.drill_failed": [
    "restore drill failed",
    "failed the restore drill of",
  ],
  "backup.drill_start": ["start restore drill", "started a restore drill of"],
  "backup.failed": ["backup failed", "failed to back up"],
  "backup.move": ["move backups", "started moving"],
  "backup.move_copied": ["copy backups", "copied"],
  "backup.move_failed": ["backup move failed", "failed to move"],
  "backup.moved": ["backups moved", "moved"],
  "backup.pitr": ["point-in-time restore", "changed point-in-time restore of"],
  "backup.restore": ["start restore", "started restoring"],
  "backup.restore_failed": ["restore failed", "failed to restore"],
  "backup.restored": ["restore done", "restored"],
  "backup.run": ["start backup", "started a backup of"],
  "backup.schedule": [
    "change backup schedule",
    "changed the backup schedule of",
  ],
  "backup.succeeded": ["backup done", "backed up"],
  "builder.add": ["add builder", "made a builder of"],
  "builder.remove": ["remove builder", "stopped building on"],
  "builder.update": ["update builder", "changed the builder"],
  "certificate.issue": ["issue certificate", "issued the certificate for"],
  "certificate.remove": ["remove certificate", "removed the certificate for"],
  "certificate.renew": ["renew certificate", "renewed the certificate for"],
  "certificate.upload": ["upload certificate", "uploaded a certificate for"],
  "changes.apply": ["apply changes", "applied changes in"],
  "changes.discard": ["discard changes", "discarded changes in"],
  "changes.restage": ["restage changes", "restaged changes for"],
  "changes.stage_file": ["stage project file", "staged a project file in"],
  "cloudflare.connection_add": [
    "add Cloudflare connection",
    "added Cloudflare connection",
  ],
  "cloudflare.connection_refresh": [
    "refresh Cloudflare connection",
    "refreshed",
  ],
  "cloudflare.connection_remove": [
    "remove Cloudflare connection",
    "removed Cloudflare connection",
  ],
  "cloudflare.connection_share": ["share Cloudflare connection", "shared"],
  "cloudflare.connection_update": [
    "update Cloudflare connection",
    "updated Cloudflare connection",
  ],
  "cloudflare.redirect_add": ["add redirect", "added a redirect on"],
  "cloudflare.redirect_remove": ["remove redirect", "removed a redirect on"],
  "cloudflare.redirect_update": ["change redirect", "changed a redirect on"],
  "compose.follow": ["follow Compose file", "followed a Compose file in"],
  "compose.sync": ["sync Compose file", "synced the Compose file of"],
  "compose.unfollow": [
    "stop following Compose",
    "stopped following a Compose file in",
  ],
  "control_plane.recovered": ["recovery finished", "finished recovering the"],
  "control_plane.recovery": ["start recovery", "started recovering the"],
  "control_plane.recovery_ended": [
    "end recovery mode",
    "ended recovery mode on the",
  ],
  "control_plane.restore": [
    "restore control plane",
    "restored the control plane from",
  ],
  "data.approve": ["approve data changes", "approved data changes to"],
  "data.browse": ["browse data", "browsed"],
  "data.cancel": ["cancel query", "cancelled a query on"],
  "data.commit": ["commit data changes", "committed data changes to"],
  "data.connect": ["open tunnel", "opened a tunnel to"],
  "data.disconnect": ["close tunnel", "closed a tunnel to"],
  "data.insights": ["look at database health", "looked at the health of"],
  "data.policy": ["change data access", "changed data access of"],
  "data.propose": ["propose data changes", "proposed data changes to"],
  "data.query": ["run SQL", "ran SQL on"],
  "data.reject": ["reject data changes", "rejected data changes to"],
  "data.reveal": ["reveal data", "revealed data in"],
  "data.setup": ["set up data access", "set up data access for"],
  "data.stats_reset": ["reset query stats", "reset the query stats of"],
  "data.terminate": ["end session", "ended a session on"],
  "database.connect": ["connect to a shared database", "connected"],
  "database.create": ["create shared database", "created the shared database"],
  "database.delete_data": ["delete a database's data", "deleted data from"],
  "database.disconnect": ["disconnect from a shared database", "disconnected"],
  "database.end_password": [
    "end an old password for a shared database",
    "ended the old database password of",
  ],
  "database.import": ["import dump", "imported a dump into"],
  "database.import_failed": ["import failed", "failed to import a dump into"],
  "database.move": ["move a database", "moved the data of"],
  "database.password": [
    "new password for a shared database",
    "gave a new database password to",
  ],
  "dns.connection_add": ["add DNS connection", "added DNS connection"],
  "dns.connection_refresh": ["refresh DNS connection", "refreshed"],
  "dns.connection_remove": ["remove DNS connection", "removed DNS connection"],
  "dns.connection_share": ["share DNS connection", "shared"],
  "dns.connection_update": ["update DNS connection", "updated DNS connection"],
  "domain.add": ["add domain", "added a domain to"],
  "domain.lost": ["lose domain", "lost a domain of"],
  "domain.path": ["send path", "sent a path to"],
  "domain.path_remove": ["remove path", "removed a path from"],
  "domain.remove": ["remove domain", "removed a domain from"],
  "domain.verify": ["verify domain", "verified a domain of"],
  "environment.clone": ["clone environment", "cloned an environment into"],
  "environment.create": ["create environment", "created"],
  "environment.delete": ["delete environment", "deleted environment"],
  "environment.lock": ["lock environment", "locked"],
  "environment.move": ["move environment", "started moving"],
  "environment.move_failed": ["environment move failed", "failed to move"],
  "environment.moved": ["environment moved", "moved"],
  "environment.previews": ["set previews", "set the previews cloned from"],
  "environment.rename": ["rename environment", "renamed an environment to"],
  "environment.sleep": ["put to sleep", "put to sleep"],
  "environment.sleep_settings": [
    "change sleep setting",
    "changed the sleep setting of",
  ],
  "environment.unlock": ["unlock environment", "unlocked"],
  "environment.wake": ["wake environment", "woke"],
  "error.ignore": ["ignore error", "ignored an error in"],
  "error.reopen": ["reopen error", "reopened an error in"],
  "error.resolve": ["resolve error", "resolved an error in"],
  "error.unignore": ["stop ignoring error", "stopped ignoring an error in"],
  "git.connect": ["connect repository", "connected a repository to"],
  "git.deploy": ["queue deploy from git", "queued a deploy of"],
  "git.disconnect": ["disconnect repository", "disconnected the repository of"],
  "git.update": [
    "change repository source",
    "changed the repository source of",
  ],
  "github.app_client": ["set GitHub App secret", "set the client secret of"],
  "github.app_create": ["create GitHub App", "created GitHub App"],
  "github.app_remove": ["remove GitHub App", "removed GitHub App"],
  "github.install_assign": [
    "connect GitHub account",
    "connected GitHub account",
  ],
  "github.install_unassign": [
    "disconnect GitHub account",
    "disconnected GitHub account",
  ],
  "group.add": ["add to group", "added"],
  "group.add_agent": ["add token to group", "added a token to"],
  "group.create": ["create group", "created"],
  "group.delete": ["remove group", "removed"],
  "group.grant": ["give a group a role", "gave"],
  "group.remove": ["take out of group", "took out"],
  "group.remove_agent": ["take token out of group", "took a token out of"],
  "group.rename": ["rename group", "renamed"],
  "heartbeat.remove": ["remove outside heartbeat", "removed the outside"],
  "heartbeat.set": ["set outside heartbeat", "set the outside"],
  "heartbeat.test": [
    "test outside heartbeat",
    "sent a test ping to the outside",
  ],
  "incident.delete": ["delete incident", "deleted an incident on"],
  "incident.draft": ["draft incident", "drafted an incident on"],
  "incident.edit": ["edit incident", "edited an incident on"],
  "incident.edit_update": [
    "edit incident update",
    "edited an incident update on",
  ],
  "incident.open": ["open incident", "opened an incident on"],
  "incident.publish": ["publish incident", "published an incident on"],
  "incident.resolve": ["resolve incident", "resolved an incident on"],
  "incident.update": ["post incident update", "posted an incident update on"],
  "job.apply": ["apply project file jobs", "applied project file jobs to"],
  "job.disable": ["disable job", "disabled job"],
  "job.enable": ["enable job", "enabled job"],
  "job.remove": ["remove job", "removed job"],
  "job.run": ["run job now", "ran job"],
  "job.set": ["set job", "set job"],
  "job.sync": ["sync dock.toml jobs", "synced dock.toml jobs for"],
  "log_drain.add": ["add log drain", "added"],
  "log_drain.remove": ["remove log drain", "removed"],
  "maintenance.cancel": ["cancel maintenance", "cancelled maintenance on"],
  "maintenance.complete": ["end maintenance", "ended maintenance on"],
  "maintenance.edit": ["edit maintenance", "edited maintenance on"],
  "maintenance.schedule": ["schedule maintenance", "scheduled maintenance on"],
  "maintenance.start": ["start maintenance", "started maintenance on"],
  "maintenance.update": [
    "post maintenance update",
    "posted a maintenance update on",
  ],
  "org.create": ["create organization", "created organization"],
  "org.delete": ["delete organization", "deleted organization"],
  "org.environment_remove": [
    "remove environment from the organization",
    "removed from the organization's environments",
  ],
  "org.environment_set": [
    "change where an environment runs",
    "changed where new environments run for",
  ],
  "org.invite": ["invite member", "invited"],
  "org.invite_revoke": ["revoke invite", "revoked the invite of"],
  "org.join": ["join organization", "joined the organization as"],
  "org.leave": ["leave organization", "left the organization as"],
  "org.lock_settings": ["change lock settings", "changed the lock settings of"],
  "org.member_add": ["add member", "added a member to"],
  "org.member_remove": ["remove member", "removed"],
  "org.member_role": ["change role", "changed the role of"],
  "org.operator_join": ["operator joins", "joined as an operator"],
  "org.operator_leave": ["operator leaves", "left as an operator"],
  "org.registry_credential_remove": [
    "remove registry login",
    "removed the registry login for",
  ],
  "org.registry_credential_set": [
    "set registry login",
    "set the registry login for",
  ],
  "org.rename": ["rename organization", "renamed the organization to"],
  "org.require_two_factor": [
    "change two-factor rule",
    "changed the two-factor rule of",
  ],
  "org.slug": ["change address", "changed the address of"],
  "org.stop_services": ["stop all services", "stopped every service of"],
  "org.suspend": ["suspend organization", "suspended"],
  "org.unsuspend": ["resume organization", "resumed"],
  "org.variable_set": ["set org variable", "set org variable"],
  "org.variable_unset": ["remove org variable", "removed org variable"],
  "org.variables_reveal": [
    "reveal org variables",
    "revealed the org variables of",
  ],
  "platform.address_removed": ["remove address", "removed the address"],
  "platform.address_set": ["set address", "set the address to"],
  "platform.email_clear": ["turn email off", "turned off"],
  "platform.email_set": ["set up email", "set"],
  "platform.email_test": ["test email", "sent a test to"],
  "platform.invite_only": ["change sign-up", "changed"],
  "platform.operators_two_factor": [
    "change operator sign-in",
    "changed the operator",
  ],
  "platform.password_sign_in": ["change password sign-in", "changed"],
  "platform.sso_provider_add": ["add identity provider", "added"],
  "platform.sso_provider_remove": ["remove identity provider", "removed"],
  "platform.sso_provider_update": ["change identity provider", "changed"],
  "platform.update_channel": [
    "change update channel",
    "changed the update channel of",
  ],
  "platform.update_failed": ["update failed", "failed to update"],
  "platform.update_started": ["start update", "started updating"],
  "platform.updated": ["update done", "updated"],
  "preview.close": ["close preview", "closed the preview"],
  "preview.create": ["open preview", "opened the preview"],
  "preview.data": ["copy preview data", "copied data into the preview"],
  "preview.refresh_data": [
    "refresh preview data",
    "refreshed the preview's data",
  ],
  "preview.seed": ["seed preview", "seeded the preview"],
  "preview.update": ["update preview", "updated the preview"],
  "previews.disable": ["turn off previews", "turned off previews for"],
  "project.archive": ["archive project", "archived project"],
  "project.create": ["create project", "created project"],
  "project.delete": ["delete project", "deleted project"],
  "project.pin": ["pin project", "pinned the environments of"],
  "project.rename": ["rename project", "renamed a project to"],
  "project.unpin": ["unpin project", "unpinned the environments of"],
  "reconcile.drift": ["fix drift", "fixed drift in"],
  "registry.migrate": ["move registry", "started moving the"],
  "registry.migrate_failed": ["registry move failed", "failed to move the"],
  "registry.migrated": ["registry moved", "moved the"],
  "registry.prune": ["prune registry", "started pruning the"],
  "registry.prune_failed": ["registry prune failed", "failed to prune the"],
  "registry.pruned": ["registry pruned", "pruned the"],
  "registry.storage": ["change registry storage", "changed the storage of the"],
  "release.cancel": ["cancel deploy", "canceled a deploy of"],
  "release.deploy": ["deploy", "deployed"],
  "release.promote": ["promote", "promoted to"],
  "release.restart": ["restart", "restarted"],
  "release.rollback": ["roll back", "rolled back"],
  "request.approve": ["approve request", "approved"],
  "request.create": ["request access", "opened"],
  "request.reject": ["reject request", "rejected"],
  "request.replace": ["replace request", "replaced an older request with"],
  "role.create": ["make role", "made"],
  "role.delete": ["remove role", "removed"],
  "role.update": ["change role", "changed"],
  "scanning.import": [
    "import vulnerability database",
    "imported the vulnerability database on",
  ],
  "server.add": ["add server", "added"],
  "server.container.logs": [
    "read container logs",
    "read a container's logs on",
  ],
  "server.container.remove": ["remove container", "removed a container on"],
  "server.container.restart": ["restart container", "restarted a container on"],
  "server.container.start": ["start container", "started a container on"],
  "server.container.stop": ["stop container", "stopped a container on"],
  "server.drain": ["drain server", "started draining"],
  "server.drain_cancelled": ["cancel drain", "cancelled the drain of"],
  "server.drain_paused": ["pause drain", "paused the drain of"],
  "server.drained": ["server drained", "finished draining"],
  "server.host_check": ["check host", "checked the host of"],
  "server.host_finding_dismiss": [
    "dismiss host finding",
    "dismissed a host check finding on",
  ],
  "server.host_finding_restore": [
    "restore host finding",
    "restored a host check finding on",
  ],
  "server.join": ["server joined", "joined"],
  "server.prune": ["prune server", "pruned"],
  "server.remove": ["remove server", "removed"],
  "server.rename": ["rename server", "renamed"],
  "server.revoke": ["revoke server", "revoked"],
  "server.rotate_key": ["rotate server key", "rotated the key of"],
  "server.shell": ["open root shell", "opened a root shell on"],
  "server.tunnel_adopt": ["adopt tunnel", "adopted the tunnel of"],
  "server.tunnel_create": ["create tunnel", "created a tunnel for"],
  "server.update": ["update server", "updated"],
  "server.update_failed": ["server update failed", "failed to update"],
  "server.updated": ["server updated", "updated"],
  "service.access": ["change access", "changed who can open"],
  "service.archive": ["archive service", "archived"],
  "service.auto_update": ["set image updates", "set the image updates of"],
  "service.auto_update_skipped": [
    "skip image update",
    "skipped the image update of",
  ],
  "service.charts": ["pin charts", "changed the pinned charts of"],
  "service.create": ["create service", "created"],
  "service.database": ["set database", "set the database of"],
  "service.exec": ["open shell", "opened a shell in"],
  "service.health_restart": ["restart unhealthy", "restarted unhealthy"],
  "service.move": ["move services", "started moving"],
  "service.move_failed": ["service move failed", "failed to move"],
  "service.moved": ["services moved", "moved"],
  "service.previews": ["set previews", "set what previews do with"],
  "service.rename": ["rename service", "renamed a service to"],
  "service.run": ["run command", "ran a command in"],
  "service.scan": ["scan image", "scanned the image of"],
  "service.start": ["start service", "started"],
  "service.stop": ["stop service", "stopped"],
  "service.switch_references": [
    "switch references",
    "pointed variable references at",
  ],
  "service.update": ["stage settings", "staged settings for"],
  "snapshot.create": ["take snapshot", "took a snapshot of"],
  "snapshot.created": ["snapshot taken", "took a snapshot of"],
  "snapshot.delete": ["delete snapshot", "deleted a snapshot of"],
  "snapshot.failed": ["snapshot failed", "failed to snapshot"],
  "snapshot.pruned": ["prune snapshots", "pruned snapshots of"],
  "snapshot.restore": ["restore snapshot", "started restoring a snapshot of"],
  "snapshot.restore_failed": [
    "snapshot restore failed",
    "failed to restore a snapshot of",
  ],
  "snapshot.restored": ["snapshot restored", "restored a snapshot of"],
  "status_page.components": ["change components", "changed the components of"],
  "status_page.create": ["create status page", "created status page"],
  "status_page.delete": ["delete status page", "deleted status page"],
  "status_page.hook_add": ["add update hook", "added an update hook to"],
  "status_page.hook_remove": [
    "remove update hook",
    "removed an update hook from",
  ],
  "status_page.publish": ["publish status page", "published status page"],
  "status_page.rename": ["rename status page", "renamed status page"],
  "status_page.unpublish": ["unpublish status page", "unpublished status page"],
  "status_page.update": ["change status page", "changed status page"],
  "status_page.verify": ["verify hostname", "verified the hostname of"],
  "storage.create": ["add storage", "added storage"],
  "storage.delete": ["remove storage", "removed storage"],
  "storage.update": ["update storage", "updated storage"],
  "template.remove": ["remove template", "removed the template"],
  "template.save": ["save template", "saved the template"],
  "template.use": ["use template", "created from a template"],
  "token.cli_login": ["approve dock login", "approved a dock login as"],
  "token.cli_login_denied": ["deny dock login", "denied a dock login as"],
  "token.create": ["create token", "created"],
  "token.revoke": ["revoke token", "revoked"],
  "token.split": ["split legacy token", "split"],
  "tracing.disable": ["turn off tracing", "turned off"],
  "tracing.enable": ["turn on tracing", "turned on"],
  "tracing.rotate_key": ["rotate the trace key", "rotated the trace key"],
  "uptime.add": ["add uptime check", "added an uptime check to"],
  "uptime.remove": ["remove uptime check", "removed an uptime check from"],
  "uptime.update": ["change uptime check", "changed an uptime check of"],
  "user.2fa_add": ["add second factor", "added a second factor for"],
  "user.2fa_remove": ["remove second factor", "removed a second factor of"],
  "user.2fa_reset": ["reset two-factor", "reset the two-factor sign-in of"],
  "user.bootstrap": ["create first user", "created the first user"],
  "user.create": ["create user", "created user"],
  "user.delete": ["delete user", "deleted user"],
  "user.disable": ["disable user", "disabled user"],
  "user.email_requests": ["change email", "changed the optional email of"],
  "user.enable": ["enable user", "enabled user"],
  "user.login": ["sign in", "signed in as"],
  "user.login_failed": ["failed sign-in", "failed to sign in as"],
  "user.name": ["change name", "changed the name of"],
  "user.operator": ["change platform role", "changed the platform role of"],
  "user.passkey_cloned": ["cloned passkey", "used a cloned passkey as"],
  "user.password": ["change password", "changed the password of"],
  "user.password_failed": [
    "failed password change",
    "failed to change the password of",
  ],
  "user.password_reset": [
    "reset password by email",
    "set a new password by email for",
  ],
  "user.password_reset_sent": [
    "email reset link",
    "emailed a password reset link to",
  ],
  "user.reauth_failed": ["failed confirmation", "failed to confirm as"],
  "user.recovery_code_used": ["use recovery code", "used a recovery code as"],
  "user.recovery_codes": ["new recovery codes", "made new recovery codes for"],
  "user.reset_password": ["reset password", "reset the password of"],
  "user.sso_link": ["link identity", "linked an identity to"],
  "user.sso_refused": ["refused sign-in", "was refused a sign-in through"],
  "user.sso_takeover": [
    "take over invited account",
    "took over the invited account",
  ],
  "user.update": ["update user", "updated user"],
  "variable.set": ["set variable", "set a variable for"],
  "variables.set": ["stage variables", "staged variables for"],
  "volume.add": ["stage volume", "staged a volume for"],
  "vulns.ignore": ["ignore vulnerability", "ignored a vulnerability in"],
  "vulns.unignore": [
    "stop ignoring vulnerability",
    "stopped ignoring a vulnerability in",
  ],
};

/** "lock environment" for environment.lock; the raw key if unknown. */
export const actionLabel = (action: string) => words[action]?.[0] ?? action;

/** "locked" for environment.lock, to put before its target; raw if unknown. */
export const pastLabel = (action: string) => words[action]?.[1] ?? action;

/**
 * An action in the log's words, or its raw key in faint mono when the UI
 * doesn't know it yet. `past` picks the sentence form.
 */
export function ActionText({
  action,
  past,
}: {
  action: string;
  past?: boolean;
}) {
  const w = words[action];
  if (!w) return <span className="font-mono text-xs text-faint">{action}</span>;
  return <>{past ? w[1] : w[0]}</>;
}

/** Today shows the time, older rows the date too. */
export function when(iso: string) {
  return new Date(iso).toDateString() === new Date().toDateString()
    ? clockSec(iso)
    : `${day(iso)} ${clockSec(iso).slice(0, 5)}`;
}

function dayHead(iso: string) {
  const d = new Date(iso);
  const today = new Date();
  const yesterday = new Date(today);
  yesterday.setDate(today.getDate() - 1);
  if (d.toDateString() === today.toDateString()) return "Today";
  if (d.toDateString() === yesterday.toDateString()) return "Yesterday";
  return d.getFullYear() === today.getFullYear()
    ? day(iso)
    : d.toLocaleDateString("en", {
        day: "numeric",
        month: "short",
        year: "numeric",
      });
}

/**
 * Audit events, newest first, under a line for each day. A row's time
 * opens the event: every field with the raw action key, and the SQL of
 * data events.
 */
export function AuditTable({
  events,
  compact,
}: {
  events: AuditEvent[];
  /** Time, actor and a sentence; for short lists inside other pages. */
  compact?: boolean;
}) {
  const [open, setOpen] = useState<number | null>(null);
  if (events.length === 0) return <p className="py-2 text-mut">No events.</p>;
  if (compact) {
    return (
      <Scroll>
        <table>
          <tbody>
            {events.map((e) => (
              <tr key={e.id}>
                <td
                  className="font-mono text-mut"
                  title={new Date(e.created_at).toLocaleString()}
                >
                  {when(e.created_at)}
                </td>
                <td>
                  <Long className="max-w-[clamp(160px,20vw,220px)]">
                    <Actor name={e.actor} kind={e.actor_kind} />
                  </Long>
                </td>
                <td className="whitespace-normal wrap-anywhere">
                  <ActionText action={e.action} past />{" "}
                  <span className="font-mono">{e.target}</span>{" "}
                  <span className="text-mut" title={e.summary}>
                    {shortDigests(e.summary)}
                  </span>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </Scroll>
    );
  }
  return (
    <Panel className="@container">
      <table>
        <thead>
          <tr>
            <th className="w-[104px]">Time</th>
            <th>
              <span className="@max-[960px]:hidden">Actor</span>
              <span className="@min-[960px]:hidden">Event</span>
            </th>
            <th className="@max-[960px]:hidden">Action</th>
            <th className="@max-[960px]:hidden">Target</th>
            <th className="@max-[960px]:hidden">Detail</th>
          </tr>
        </thead>
        <tbody>
          {events.map((e, i) => {
            const opened = open === e.id;
            const head = dayHead(e.created_at);
            const prev = events[i - 1];
            const newDay = !prev || dayHead(prev.created_at) !== head;
            return (
              <Fragment key={e.id}>
                {newDay && (
                  <tr>
                    <th
                      colSpan={5}
                      scope="colgroup"
                      className="pt-4 text-xs font-semibold text-sec"
                    >
                      {head}
                    </th>
                  </tr>
                )}
                <tr className={opened ? "bg-sel" : undefined}>
                  <td className="font-mono text-mut">
                    <button
                      type="button"
                      aria-expanded={opened}
                      title={new Date(e.created_at).toLocaleString()}
                      className="-my-[2px] min-h-[24px] hover:text-fg"
                      onClick={() => setOpen(opened ? null : e.id)}
                    >
                      <span aria-hidden className="text-faint">
                        {opened ? "▾" : "▸"}
                      </span>{" "}
                      {clockSec(e.created_at)}
                    </button>
                  </td>
                  <td className="@max-[960px]:w-full @max-[960px]:wrap-anywhere @max-[960px]:whitespace-normal">
                    <Long className="max-w-[clamp(160px,21cqw,240px)] @max-[960px]:w-auto @max-[960px]:max-w-none">
                      <Actor name={e.actor} kind={e.actor_kind} />
                    </Long>
                    <span className="block @min-[960px]:hidden">
                      <ActionText action={e.action} past />{" "}
                      <span className="font-mono">{e.target}</span>
                    </span>
                    <span className="block text-xs text-mut @min-[960px]:hidden">
                      {shortDigests(e.summary)} <AuditLogLink event={e} />
                    </span>
                  </td>
                  <td className="@max-[960px]:hidden">
                    <ActionText action={e.action} />
                  </td>
                  <td className="font-mono @max-[960px]:hidden">
                    <Long className="max-w-[clamp(160px,32.3cqw,380px)]">
                      {e.target}
                    </Long>
                  </td>
                  <td className="whitespace-normal wrap-anywhere text-mut @max-[960px]:hidden">
                    <span title={e.summary}>{shortDigests(e.summary)}</span>{" "}
                    <AuditLogLink event={e} />
                  </td>
                </tr>
                {opened && (
                  <tr>
                    <td colSpan={5} className="pb-3 whitespace-normal">
                      <AuditDetail event={e} />
                    </td>
                  </tr>
                )}
              </Fragment>
            );
          })}
        </tbody>
      </table>
    </Panel>
  );
}

const shortDigests = (text: string) =>
  text.replace(/@sha256:([0-9a-f]{7})[0-9a-f]+/g, "@$1");
