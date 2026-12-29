import { useQuery, useSuspenseQuery } from "@tanstack/react-query";
import { Link, Navigate, useNavigate } from "@tanstack/react-router";
import { Fragment, type ReactNode, useState } from "react";
import { useAction } from "../../data/action";
import { useIsAdmin, useSession } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { Dialog } from "../../ui/Dialog";
import { clock, day, shellArg } from "../../ui/format";
import { focusOnMount } from "../../ui/hooks";
import { Icon } from "../../ui/icons";
import {
  Act,
  Button,
  Check,
  Confirm,
  DialogFoot,
  ErrorText,
  MoreItem,
  MoreMenu,
  Page,
  PageBar,
  Panel,
  SectionHead,
  StateText,
} from "../../ui/kit";
import { checkState } from "../uptime/UptimePanel";
import {
  useAddOutsideCheck,
  useAddStatusHook,
  useCheckStatusHostname,
  useDeleteStatusPage,
  useRemoveStatusHook,
  useSetStatusComponents,
  useTestStatusHook,
  useUpdateStatusPage,
} from "./actions";
import {
  incidentState,
  type OutsideCheck,
  publishState,
  type StatusComponent,
  type StatusComponentInput,
  type StatusHook,
  type StatusPage,
  statusQueries,
  statusState,
  toInputs,
} from "./data";
import {
  NewIncidentDialog,
  ScheduleMaintenanceDialog,
  windowText,
} from "./IncidentEditor";
import { impactText, Sources } from "./parts";

/**
 * One status page in Dock (ADR 0073, editor mock E1): its incidents, its
 * components with what each is built from (private), their status now
 * and last 90 days, then the page's settings. People who deploy open and
 * update incidents; admins change the rest; members read it. The header
 * leads with New incident, or with Publish until the page is public.
 */
export function StatusPageEditor({ slug }: { slug: string }) {
  const page = useSuspenseQuery(statusQueries.page(slug)).data;
  const admin = useIsAdmin();
  const canPost = useSession()?.scope !== "read";
  const org = useOrg();
  const publish = useUpdateStatusPage(slug);
  const [editing, setEditing] = useState<number | "new" | null>(null);
  const [opening, setOpening] = useState(false);
  const [scheduling, setScheduling] = useState(false);
  const [removing, setRemoving] = useState(false);
  useShortcuts([
    ...(admin
      ? [{ key: "n", label: "add component", run: () => setEditing("new") }]
      : []),
    ...(canPost
      ? [{ key: "i", label: "new incident", run: () => setOpening(true) }]
      : []),
  ]);
  const pageState = page.published
    ? statusState[page.status]
    : publishState(false);
  if (page.slug !== slug)
    return (
      <Navigate
        to="/$org/status/$page"
        params={{ org, page: page.slug }}
        replace
      />
    );
  return (
    <>
      <PageBar
        parent={
          <Link to="/$org/status" params={{ org }} className="hover:text-fg">
            Status
          </Link>
        }
        title={page.title}
        after={<StateText state={pageState} />}
        actions={
          <>
            {page.published && page.url && (
              <a
                className="btn"
                href={page.url}
                target="_blank"
                rel="noreferrer"
              >
                Open page ↗
              </a>
            )}
            {canPost && (
              <Button primary={page.published} onClick={() => setOpening(true)}>
                New incident <kbd>I</kbd>
              </Button>
            )}
            {admin && !page.published && (
              <Act
                primary
                cli={`dock status-page publish ${slug}`}
                disabled={publish.isPending}
                onClick={() => publish.mutate({ published: true })}
              >
                Publish
              </Act>
            )}
            {canPost && (
              <MoreMenu>
                {(close) => (
                  <>
                    <MoreItem close={close} onClick={() => setScheduling(true)}>
                      Schedule maintenance…
                    </MoreItem>
                    {admin && page.published && (
                      <MoreItem
                        close={close}
                        cli={`dock status-page unpublish ${slug}`}
                        disabled={publish.isPending}
                        onClick={() => publish.mutate({ published: false })}
                      >
                        Unpublish
                        <span className="block text-2xs text-faint">
                          Its address answers 404 until you publish again
                        </span>
                      </MoreItem>
                    )}
                    {admin && (
                      <MoreItem
                        close={close}
                        danger
                        cli={`dock status-page remove ${slug}`}
                        onClick={() => setRemoving(true)}
                      >
                        Remove page…
                      </MoreItem>
                    )}
                  </>
                )}
              </MoreMenu>
            )}
          </>
        }
      />
      <Page>
        <p className="text-sec">
          {page.url ? (
            <>
              <span className="font-mono">
                {page.url.replace(/^https?:\/\//, "")}
              </span>{" "}
              {page.published
                ? "serves this page to anyone."
                : "answers 404 until the page is published."}
            </>
          ) : (
            "No address yet: the control plane's server needs a base domain (dock server update --base-domain)."
          )}
        </p>
        <ErrorText error={publish.error} />
        <Incidents page={page} />
        <Components
          page={page}
          admin={admin}
          onAdd={() => setEditing("new")}
          onEdit={setEditing}
        />
        {admin && <Hooks page={page} />}
        <Settings page={page} admin={admin} />
      </Page>
      {opening && (
        <NewIncidentDialog page={page} onClose={() => setOpening(false)} />
      )}
      {scheduling && (
        <ScheduleMaintenanceDialog
          page={page}
          onClose={() => setScheduling(false)}
        />
      )}
      {removing && (
        <RemovePage slug={page.slug} onCancel={() => setRemoving(false)} />
      )}
      {editing !== null && (
        <ComponentDialog
          page={page}
          index={editing === "new" ? null : editing}
          onClose={() => setEditing(null)}
        />
      )}
    </>
  );
}

function RemovePage({
  slug,
  onCancel,
}: {
  slug: string;
  onCancel: () => void;
}) {
  const remove = useDeleteStatusPage(slug);
  const navigate = useNavigate();
  const org = useOrg();
  return (
    <Confirm
      danger
      action={`Remove ${slug}`}
      cli={`dock status-page remove ${slug} --yes`}
      pending={remove.isPending}
      error={remove.error}
      onConfirm={() =>
        remove.mutate(undefined, {
          onSuccess: () => navigate({ to: "/$org/status", params: { org } }),
        })
      }
      onCancel={onCancel}
    >
      Its address stops answering at once and its components go. The services
      and their uptime checks stay as they are.
    </Confirm>
  );
}

function Incidents({ page }: { page: StatusPage }) {
  const org = useOrg();
  const drafts = page.incidents.filter((i) => i.state === "draft");
  const rest = page.incidents.filter((i) => i.state !== "draft");
  const open = rest.filter((i) => !i.resolved_at).length;
  const link = (id: string) => ({
    to: "/$org/status/$page/incidents/$incident" as const,
    params: { org, page: page.slug, incident: id },
  });
  return (
    <section>
      <SectionHead aside={open > 0 ? `${open} open` : undefined}>
        Incidents
      </SectionHead>
      {drafts.map((d) => (
        <div
          key={d.id}
          className="mb-2 flex flex-wrap items-center gap-x-3 gap-y-1 border-l-2 border-fail bg-fail-bg px-3 py-2"
        >
          <span className="min-w-0 flex-1">
            {d.alert ? (
              <>
                <span className="font-mono">
                  {d.alert.service ?? d.alert.title}
                </span>{" "}
                raised {d.alert.kind}.{" "}
              </>
            ) : (
              `${d.created_by} wrote a draft. `
            )}
            Draft incident <span className="font-medium">{d.title}</span> is
            ready, not public yet.
          </span>
          <Link className="btn sm" {...link(d.id)}>
            Review draft
          </Link>
        </div>
      ))}
      {rest.length === 0 ? (
        drafts.length === 0 && (
          <p className="text-mut">No incidents in the last 90 days.</p>
        )
      ) : (
        <Panel>
          <table>
            <thead>
              <tr>
                <th>Incident</th>
                <th>State</th>
                <th className="max-sm:hidden">Components</th>
                <th className="text-right max-sm:hidden">Started</th>
                <th className="max-sm:hidden" />
              </tr>
            </thead>
            <tbody>
              {rest.slice(0, 50).map((i) => (
                <tr key={i.id} className="row-link">
                  <td className="py-2 max-sm:w-full max-sm:whitespace-normal">
                    <Link
                      {...link(i.id)}
                      className="row-main font-medium hover:underline"
                    >
                      {i.title}
                    </Link>
                    {i.kind === "maintenance" && (
                      <span className="text-mut"> maintenance</span>
                    )}
                    <span className="block text-xs text-mut sm:hidden">
                      {[startedText(i), impactText(i.components)]
                        .filter(Boolean)
                        .join(" · ")}
                    </span>
                  </td>
                  <td className="max-sm:align-top">
                    <StateText state={incidentState[i.state]} />
                  </td>
                  <td className="whitespace-normal text-sec max-sm:hidden">
                    {impactText(i.components) || (
                      <span className="text-mut">none named</span>
                    )}
                  </td>
                  <td className="text-right font-mono text-sec tabular-nums max-sm:hidden">
                    {startedText(i)}
                  </td>
                  <td className="row-go max-sm:hidden" aria-hidden>
                    <Icon name="chevronRight" size={14} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </Panel>
      )}
    </section>
  );
}

const startedText = (i: StatusPage["incidents"][number]) =>
  i.kind === "maintenance" ? windowText(i) : when(i.started_at);

function Components({
  page,
  admin,
  onAdd,
  onEdit,
}: {
  page: StatusPage;
  admin: boolean;
  onAdd: () => void;
  onEdit: (index: number) => void;
}) {
  const set = useSetStatusComponents(page.slug);
  const move = (from: number, to: number) => {
    const list = toInputs(page);
    const [c] = list.splice(from, 1);
    if (c) list.splice(to, 0, c);
    set.mutate(list);
  };
  const head = (
    <SectionHead
      right={
        admin && (
          <Button small onClick={onAdd}>
            Add component <kbd>N</kbd>
          </Button>
        )
      }
    >
      Components
    </SectionHead>
  );
  if (page.components.length === 0)
    return (
      <section>
        {head}
        <p className="text-mut">
          No components. Add one for each part of your product the public relies
          on.
        </p>
      </section>
    );
  return (
    <section>
      {head}
      <Panel>
        <table>
          <thead className="max-sm:hidden">
            <tr>
              <th>Public name</th>
              <th>Shows (private)</th>
              <th>Now</th>
              <th>90 days</th>
              <th className="text-right">Uptime</th>
              {admin && <th />}
            </tr>
          </thead>
          <tbody>
            {page.components.map((c, i) => (
              <Fragment key={c.name}>
                {c.group && c.group !== page.components[i - 1]?.group && (
                  <tr>
                    <td
                      colSpan={admin ? 6 : 5}
                      className="pt-3 font-semibold text-fg"
                    >
                      {c.group}
                    </td>
                  </tr>
                )}
                <tr>
                  <td className="py-2 max-sm:w-full max-sm:whitespace-normal">
                    <span className="font-medium">{c.name}</span>
                    <span className="ml-2 sm:hidden">
                      <StateText state={statusState[c.status]} />
                    </span>
                    {c.description && (
                      <span className="text-mut max-sm:block sm:ml-2">
                        {c.description}
                      </span>
                    )}
                    <span className="mt-0.5 block font-mono text-xs [overflow-wrap:anywhere] text-sec sm:hidden">
                      <Sources component={c} />
                    </span>
                    <span className="mt-1.5 flex items-center gap-2.5 sm:hidden">
                      <DayBar days={c.days} />
                      <span className="font-mono text-xs">
                        {percent(c.uptime)}
                      </span>
                    </span>
                  </td>
                  <td className="font-mono whitespace-normal text-sec max-sm:hidden">
                    <Sources component={c} />
                  </td>
                  <td className="max-sm:hidden">
                    <StateText state={statusState[c.status]} />
                  </td>
                  <td className="max-sm:hidden">
                    <DayBar days={c.days} />
                  </td>
                  <td className="text-right font-mono tabular-nums max-sm:hidden">
                    {percent(c.uptime)}
                  </td>
                  {admin && (
                    <td className="py-1.5 text-right whitespace-nowrap max-sm:align-top">
                      <span className="inline-flex gap-1.5">
                        <Button
                          small
                          aria-label={`Move ${c.name} up`}
                          disabled={i === 0 || set.isPending}
                          onClick={() => move(i, i - 1)}
                        >
                          ↑
                        </Button>
                        <Button
                          small
                          aria-label={`Move ${c.name} down`}
                          disabled={
                            i === page.components.length - 1 || set.isPending
                          }
                          onClick={() => move(i, i + 1)}
                        >
                          ↓
                        </Button>
                        <Button small onClick={() => onEdit(i)}>
                          Edit
                        </Button>
                      </span>
                    </td>
                  )}
                </tr>
              </Fragment>
            ))}
          </tbody>
        </table>
      </Panel>
      <ErrorText error={set.error} />
      <p className="mt-2 text-xs text-mut">
        Public names are what everyone sees: pick ones that don't name your
        services or servers. Days are UTC; gray days had no probes.
      </p>
    </section>
  );
}

/**
 * The last 90 days in thin cells, by confirmed downtime (ADR 0073, as the
 * public page): red for 5 minutes or more down or an outage incident,
 * blue for maintenance, amber for less downtime or a degraded incident,
 * green without either, gray without probes.
 */
function DayBar({ days }: { days: StatusComponent["days"] }) {
  return (
    <span
      className="flex gap-px max-sm:min-w-0 max-sm:flex-1"
      role="img"
      aria-label="Last 90 days"
    >
      {days.map((d) => (
        <span
          key={d.date}
          className={`inline-block h-3.5 w-[2px] max-sm:w-auto max-sm:flex-1 ${dayColor(d)}`}
          title={`${d.date}: ${d.uptime === undefined ? "no probes" : percent(d.uptime)}${d.down_minutes ? `, ${d.down_minutes} min down` : ""}${d.incident ? `, ${d.incident}` : ""}${d.maintenance ? ", maintenance" : ""}`}
        />
      ))}
    </span>
  );
}

function dayColor(d: StatusComponent["days"][number]) {
  if (
    (d.down_minutes ?? 0) >= 5 ||
    d.impact === "major_outage" ||
    d.impact === "partial_outage"
  )
    return "bg-fail";
  if (d.maintenance) return "bg-info";
  if (d.outage || d.impact === "degraded") return "bg-warn";
  return d.uptime === undefined ? "bg-line" : "bg-ok";
}

const percent = (p: number | undefined) =>
  p === undefined
    ? "-"
    : p >= 100
      ? "100%"
      : `${Math.min(p, 99.99).toFixed(2)}%`;

function Settings({ page, admin }: { page: StatusPage; admin: boolean }) {
  const update = useUpdateStatusPage(page.slug);
  const navigate = useNavigate();
  const org = useOrg();
  const [name, setName] = useState<string | null>(null);
  const [title, setTitle] = useState<string | null>(null);
  const renamed = name?.trim() ?? "";
  return (
    <section>
      <SectionHead>Settings</SectionHead>
      <div className="flex flex-col gap-4 border-t border-line pt-3">
        <Setting label="Name">
          {name === null ? (
            <>
              <span className="font-mono">{page.slug}</span>
              {admin && (
                <Button small onClick={() => setName(page.slug)}>
                  Edit
                </Button>
              )}
            </>
          ) : (
            <form
              className="flex flex-wrap items-center gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                update.mutate(
                  { slug: renamed },
                  {
                    onSuccess: (p) => {
                      setName(null);
                      navigate({
                        to: "/$org/status/$page",
                        params: { org, page: p.slug },
                        replace: true,
                      });
                    },
                  },
                );
              }}
            >
              <input
                className="field w-64 font-mono"
                aria-label="Name"
                value={name}
                onKeyDown={(e) => e.key === "Escape" && setName(null)}
                onChange={(e) => setName(e.target.value)}
              />
              <Button small onClick={() => setName(null)}>
                Cancel
              </Button>
              <Act
                small
                primary
                type="submit"
                cli={`dock status-page rename ${page.slug} ${renamed || "<name>"}`}
                disabled={!renamed || renamed === page.slug || update.isPending}
              >
                Rename
              </Act>
              {page.address && renamed && renamed !== page.slug && (
                <span className="basis-full text-sec">
                  {`The address changes with the name; ${page.address} redirects to the new one.`}
                </span>
              )}
            </form>
          )}
        </Setting>
        <Setting label="Title">
          {title === null ? (
            <>
              <span>{page.title}</span>
              {admin && (
                <Button small onClick={() => setTitle(page.title)}>
                  Edit
                </Button>
              )}
            </>
          ) : (
            <form
              className="flex flex-wrap items-center gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                update.mutate({ title }, { onSuccess: () => setTitle(null) });
              }}
            >
              <input
                className="field w-64"
                aria-label="Title"
                value={title}
                onKeyDown={(e) => e.key === "Escape" && setTitle(null)}
                onChange={(e) => setTitle(e.target.value)}
              />
              <Button small onClick={() => setTitle(null)}>
                Cancel
              </Button>
              <Act
                small
                primary
                type="submit"
                cli={`dock status-page update ${page.slug} --title "${title}"`}
                disabled={!title.trim() || update.isPending}
              >
                Save
              </Act>
            </form>
          )}
        </Setting>
        <Setting label="Percentages">
          <Check
            label="Show uptime as a percentage"
            checked={page.show_uptime}
            disabled={!admin || update.isPending}
            onChange={(on) => update.mutate({ show_uptime: on })}
          />
          <span className="basis-full text-xs text-mut">
            The bars and statuses show either way.
          </span>
        </Setting>
        <Setting label="Custom hostname">
          <Hostname page={page} admin={admin} />
        </Setting>
        <Setting label="Drafts">
          <Check
            label="Draft an incident when a component goes down"
            checked={page.drafts}
            disabled={!admin || update.isPending}
            onChange={(on) => update.mutate({ drafts: on })}
          />
          <span className="basis-full text-xs text-mut">
            Its uptime check fails or its service crash loops. Nothing is public
            until someone publishes the draft.
          </span>
        </Setting>
        <ErrorText error={update.error} />
      </div>
    </section>
  );
}

function Setting({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid gap-x-2.5 gap-y-1 sm:grid-cols-[160px_minmax(0,1fr)]">
      <span className="text-sec sm:pt-1">{label}</span>
      <div className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1 sm:min-h-[28px]">
        {children}
      </div>
    </div>
  );
}

function Hooks({ page }: { page: StatusPage }) {
  const hooks = useQuery(statusQueries.hooks(page.slug));
  const test = useTestStatusHook(page.slug);
  const remove = useRemoveStatusHook(page.slug);
  const [adding, setAdding] = useState(false);
  const [removing, setRemoving] = useState<string | null>(null);
  return (
    <section>
      <SectionHead
        right={
          <Button small onClick={() => setAdding(true)}>
            Add hook
          </Button>
        }
      >
        Update hooks
      </SectionHead>
      <ErrorText error={hooks.error ?? test.error} />
      {hooks.data?.length === 0 && (
        <p className="text-mut">
          No hooks. A hook posts every public update to Slack, Discord or a
          webhook.
        </p>
      )}
      {hooks.data && hooks.data.length > 0 && (
        <Panel>
          <table>
            <thead className="max-sm:hidden">
              <tr>
                <th>Name</th>
                <th>Kind</th>
                <th>Posts to</th>
                <th>Last update</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {hooks.data.map((h: StatusHook) => (
                <tr key={h.name}>
                  <td className="py-2 max-sm:w-full max-sm:whitespace-normal">
                    <span className="font-medium">{h.name}</span>
                    <span className="block text-xs text-mut sm:hidden">
                      {h.kind} · <HookLast hook={h} />
                    </span>
                  </td>
                  <td className="max-sm:hidden">{h.kind}</td>
                  <td className="font-mono text-sec max-sm:hidden">
                    {h.target}
                  </td>
                  <td className="whitespace-normal max-sm:hidden">
                    <HookLast hook={h} />
                  </td>
                  <td className="py-1.5 text-right whitespace-nowrap">
                    <span className="inline-flex gap-1.5">
                      <Act
                        small
                        cli={`dock status-page hook test ${page.slug} ${h.name}`}
                        disabled={test.isPending}
                        onClick={() => test.mutate(h.name)}
                      >
                        Send test
                      </Act>
                      <Act
                        small
                        danger
                        cli={`dock status-page hook rm ${page.slug} ${h.name}`}
                        onClick={() => setRemoving(h.name)}
                      >
                        Remove
                      </Act>
                    </span>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </Panel>
      )}
      {removing !== null && (
        <Confirm
          danger
          action={`Remove ${removing}`}
          cli={`dock status-page hook rm ${page.slug} ${removing}`}
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() =>
            remove.mutate(removing, { onSuccess: () => setRemoving(null) })
          }
          onCancel={() => {
            remove.reset();
            setRemoving(null);
          }}
        >
          Updates of this page stop going there. To add it back you need its URL
          again.
        </Confirm>
      )}
      {adding && (
        <HookDialog slug={page.slug} onClose={() => setAdding(false)} />
      )}
    </section>
  );
}

function HookLast({ hook: h }: { hook: StatusHook }) {
  if (h.last_error) return <span className="text-fail">{h.last_error}</span>;
  return h.last_sent_at ? (
    <span className="text-sec">sent {when(h.last_sent_at)}</span>
  ) : (
    <span className="text-mut">nothing sent yet</span>
  );
}

const when = (iso: string) => `${day(iso)} ${clock(iso)}`;

function HookDialog({ slug, onClose }: { slug: string; onClose: () => void }) {
  const add = useAddStatusHook(slug);
  const [name, setName] = useState("");
  const [kind, setKind] = useState<StatusHook["kind"]>("slack");
  const [url, setUrl] = useState("");
  const [secret, setSecret] = useState<string | null>(null);
  if (secret !== null)
    return (
      <Dialog title="Signing secret" onClose={onClose}>
        <p className="text-sec">
          Shown once. Check each post's Dock-Signature header with it.
        </p>
        <p className="mt-3 font-mono break-all">{secret}</p>
        <DialogFoot>
          <Button primary onClick={onClose}>
            Done
          </Button>
        </DialogFoot>
      </Dialog>
    );
  return (
    <Dialog title="Add hook" onClose={onClose}>
      <form
        className="flex flex-col gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          add.mutate(
            { name, kind, url },
            {
              onSuccess: (created) =>
                created.secret ? setSecret(created.secret) : onClose(),
            },
          );
        }}
      >
        <label className="flex flex-col gap-1 text-xs text-mut">
          Name
          <input
            className="field text-sm text-fg"
            value={name}
            maxLength={40}
            placeholder="team-slack"
            onChange={(e) => setName(e.target.value)}
          />
        </label>
        <label className="flex flex-col gap-1 text-xs text-mut">
          Kind
          <select
            className="field py-1 text-sm text-fg"
            value={kind}
            onChange={(e) => setKind(e.target.value as StatusHook["kind"])}
          >
            <option value="slack">Slack incoming webhook</option>
            <option value="discord">Discord webhook</option>
            <option value="webhook">Signed JSON webhook</option>
          </select>
        </label>
        <label className="flex flex-col gap-1 text-xs text-mut">
          URL, kept encrypted; only its host is shown again
          <input
            className="field font-mono text-sm text-fg"
            value={url}
            type="url"
            placeholder="https://hooks.slack.com/services/..."
            onChange={(e) => setUrl(e.target.value)}
          />
        </label>
        <ErrorText error={add.error} />
        <DialogFoot
          cli={`dock status-page hook add ${slug} ${name || "<name>"} --${kind} -`}
        >
          <Button onClick={onClose}>Cancel</Button>
          <Button
            type="submit"
            primary
            disabled={!name.trim() || !url.trim() || add.isPending}
          >
            Add
          </Button>
        </DialogFoot>
      </form>
    </Dialog>
  );
}

function Hostname({ page, admin }: { page: StatusPage; admin: boolean }) {
  const update = useUpdateStatusPage(page.slug);
  const check = useCheckStatusHostname(page.slug);
  const [editing, setEditing] = useState<string | null>(null);
  const h = page.hostname;
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-2">
      {editing === null ? (
        <div className="flex flex-wrap items-center gap-2.5">
          {h ? (
            <>
              <span className="font-mono">{h.hostname}</span>
              <StateText
                state={
                  h.verified
                    ? { tone: "ok", glyph: "●", label: "verified" }
                    : { tone: "warn", glyph: "○", label: "waiting for DNS" }
                }
              />
            </>
          ) : (
            <span className="text-mut">none</span>
          )}
          {admin && (
            <Button small onClick={() => setEditing(h?.hostname ?? "")}>
              {h ? "Change" : "Add"}
            </Button>
          )}
          {admin && h && !h.verified && (
            <Act
              small
              cli={`dock status-page hostname ${page.slug} --check`}
              disabled={check.isPending}
              onClick={() => check.mutate()}
            >
              Check now
            </Act>
          )}
          {admin && h && (
            <Act
              small
              danger
              cli={`dock status-page hostname ${page.slug} --remove`}
              disabled={update.isPending}
              onClick={() => update.mutate({ hostname: "" })}
            >
              Remove
            </Act>
          )}
        </div>
      ) : (
        <form
          className="flex flex-wrap items-center gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            update.mutate(
              { hostname: editing },
              { onSuccess: () => setEditing(null) },
            );
          }}
        >
          <input
            className="field w-64 font-mono"
            aria-label="Custom hostname"
            placeholder="status.example.com"
            value={editing}
            onKeyDown={(e) => e.key === "Escape" && setEditing(null)}
            onChange={(e) => setEditing(e.target.value)}
          />
          <Button small onClick={() => setEditing(null)}>
            Cancel
          </Button>
          <Act
            small
            primary
            type="submit"
            cli={`dock status-page hostname ${page.slug} ${editing || "<hostname>"}`}
            disabled={!editing.trim() || update.isPending}
          >
            Save
          </Act>
        </form>
      )}
      {h?.dns && (
        <p className="text-xs text-mut">
          Dock makes its record in Cloudflare zone {h.dns.zone}: {h.dns.status}
          {h.dns.reason && ` (${h.dns.reason})`}
        </p>
      )}
      {h && h.records.length > 0 && (
        <div className="flex flex-col gap-1">
          <span className="text-xs text-mut">
            {h.verified
              ? "Point it at the page:"
              : "Add these records, then check:"}
          </span>
          {h.records.map((r) => (
            <span key={r.type} className="font-mono text-xs break-all text-sec">
              {r.type} {r.name} {r.value}
            </span>
          ))}
        </div>
      )}
      <ErrorText error={update.error ?? check.error} />
    </div>
  );
}

type StagedCheck = { url: string; expect_status: string };

/**
 * Adds a component or changes one: its public name, group, description
 * and sources, picked from the organization's services and their uptime
 * checks, and its checks of sites outside Dock (ADR 0055). A URL typed in
 * "Check a URL" is staged, ticked, and becomes an outside check when the
 * dialog saves: one commit for both.
 */
function ComponentDialog({
  page,
  index,
  onClose,
}: {
  page: StatusPage;
  index: number | null;
  onClose: () => void;
}) {
  const set = useSetStatusComponents(page.slug);
  const addOutside = useAddOutsideCheck();
  const candidates = useQuery(statusQueries.sources());
  const outside = useQuery(statusQueries.outside());
  const [staged, setStaged] = useState<StagedCheck[]>([]);
  const saving = useAction(
    async ({ next, at }: { next: StatusComponentInput[]; at: number }) => {
      let comp = c;
      for (const st of staged) {
        const made = await addOutside.mutateAsync(st);
        comp = {
          ...comp,
          sources: [...(comp.sources ?? []), { check: made.id }],
        };
        setC(comp);
        setStaged((all) => all.filter((x) => x !== st));
      }
      await set.mutateAsync(next.with(at, comp));
      onClose();
    },
    () => [],
  );
  const busy = saving.isPending;
  const pending = busy || set.isPending;
  const close = () => {
    if (!busy) onClose();
  };
  const list = toInputs(page);
  const start: StatusComponentInput =
    index === null
      ? { name: "", group: "", description: "", auto: true, sources: [] }
      : (list[index] ?? { name: "" });
  const [c, setC] = useState<StatusComponentInput>(start);
  const sources = c.sources ?? [];
  const has = (svc: string) => sources.some((s) => s.service === svc);
  const hasCheck = (id: number) => sources.some((s) => s.check === id);
  const toggle = (on: boolean, src: { service?: string; check?: number }) =>
    setC({
      ...c,
      sources: on
        ? [...sources, src]
        : sources.filter((s) =>
            src.service ? s.service !== src.service : s.check !== src.check,
          ),
    });
  const save = (next: StatusComponentInput[]) => {
    saving.reset();
    set.mutate(next, { onSuccess: onClose });
  };
  const cli = [
    ...staged.map(
      (st) =>
        `dock uptime add ${shellArg(st.url)} --outside --status ${shellArg(st.expect_status)} &&`,
    ),
    `dock status-page component add ${page.slug} "${c.name || "<name>"}"`,
    ...sources.map((s) =>
      s.check ? `--check ${s.check}` : `--service ${s.service}`,
    ),
    ...staged.map(() => "--check <its id>"),
    c.group ? `--group "${c.group}"` : "",
    c.auto === false ? "--manual" : "",
  ]
    .filter(Boolean)
    .join(" ");
  return (
    <Dialog
      title={index === null ? "Add component" : `Edit ${start.name}`}
      onClose={close}
      wide
    >
      <form
        className="flex flex-col gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          const next = [...list];
          if (index === null) next.push(c);
          else next[index] = c;
          saving.mutate({ next, at: index ?? next.length - 1 });
        }}
      >
        <fieldset disabled={busy} className="contents">
          <label className="flex flex-col gap-1 text-xs text-mut">
            Public name, what everyone sees
            <input
              className="field text-sm text-fg"
              value={c.name}
              maxLength={60}
              placeholder="API"
              onChange={(e) => setC({ ...c, name: e.target.value })}
            />
          </label>
          <div className="flex flex-wrap gap-3">
            <label className="flex flex-col gap-1 text-xs text-mut">
              Group
              <input
                className="field w-48 text-sm text-fg"
                value={c.group ?? ""}
                maxLength={40}
                placeholder="Core"
                list="status-groups"
                onChange={(e) => setC({ ...c, group: e.target.value })}
              />
              <datalist id="status-groups">
                {[
                  ...new Set(
                    page.components.map((x) => x.group).filter(Boolean),
                  ),
                ].map((g) => (
                  <option key={g} value={g} />
                ))}
              </datalist>
            </label>
            <label className="flex min-w-64 flex-1 flex-col gap-1 text-xs text-mut">
              Description, shown next to the name
              <input
                className="field text-sm text-fg"
                value={c.description ?? ""}
                maxLength={200}
                onChange={(e) => setC({ ...c, description: e.target.value })}
              />
            </label>
          </div>
          <Check
            label="Status from its checks and health"
            checked={c.auto !== false}
            onChange={(on) => setC({ ...c, auto: on })}
          />
          <div className="flex flex-col gap-1">
            <span className="text-xs text-mut">
              Shows, private. A service stands for all its uptime checks and its
              health; or pick single checks.
            </span>
            <div className="max-h-72 overflow-y-auto border-y border-line py-1.5">
              {candidates.isPending && (
                <p className="text-mut">Loading services…</p>
              )}
              <ErrorText error={candidates.error} />
              {candidates.data?.map((svc) => (
                <div key={svc.service} className="py-0.5">
                  <Check
                    label={<span className="font-mono">{svc.service}</span>}
                    checked={has(svc.service)}
                    onChange={(on) => toggle(on, { service: svc.service })}
                  />
                  {svc.checks.map((chk) => (
                    <div key={chk.id} className="pl-6">
                      <Check
                        label={
                          <span className="font-mono text-sec">{chk.url}</span>
                        }
                        checked={hasCheck(chk.id)}
                        disabled={has(svc.service)}
                        onChange={(on) => toggle(on, { check: chk.id })}
                      />
                    </div>
                  ))}
                </div>
              ))}
              {candidates.data?.length === 0 && (
                <p className="text-mut">No services yet.</p>
              )}
              <OutsideSources
                checks={outside.data ?? []}
                staged={staged}
                hasCheck={hasCheck}
                onToggle={(on, id) => toggle(on, { check: id })}
                onStage={(st) => setStaged([...staged, st])}
                onUnstage={(st) => setStaged(staged.filter((x) => x !== st))}
              />
            </div>
          </div>
          <ErrorText error={saving.error ?? set.error} />
          <DialogFoot cli={cli}>
            {index !== null && (
              <Button
                danger
                disabled={pending}
                onClick={() => save(list.filter((_, i) => i !== index))}
              >
                Remove
              </Button>
            )}
            <Button onClick={close} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" primary disabled={!c.name.trim() || pending}>
              {index === null ? "Add" : "Save"}
            </Button>
          </DialogFoot>
        </fieldset>
      </form>
    </Dialog>
  );
}

function OutsideSources({
  checks,
  staged,
  hasCheck,
  onToggle,
  onStage,
  onUnstage,
}: {
  checks: OutsideCheck[];
  staged: StagedCheck[];
  hasCheck: (id: number) => boolean;
  onToggle: (on: boolean, id: number) => void;
  onStage: (st: StagedCheck) => void;
  onUnstage: (st: StagedCheck) => void;
}) {
  const [open, setOpen] = useState(false);
  const [url, setUrl] = useState("");
  const [status, setStatus] = useState("200");
  const typed = url.trim();
  const stage = () => {
    if (!typed) return;
    onStage({ url: typed, expect_status: status.trim() || "200" });
    setUrl("");
    setOpen(false);
  };
  const keys = (e: React.KeyboardEvent) => {
    if (e.key === "Enter") {
      e.preventDefault();
      stage();
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
    }
  };
  return (
    <div className="pt-2">
      <span className="text-xs text-mut">Outside Dock</span>
      {checks.map((chk) => (
        <div key={chk.id} className="flex items-center gap-2 py-0.5 pl-6">
          <Check
            label={
              <span className="flex items-center gap-2">
                <span
                  className={
                    chk.state === "up"
                      ? "text-ok"
                      : chk.state === "down"
                        ? "text-fail"
                        : "text-mut"
                  }
                  title={checkState(chk.state).label}
                >
                  {checkState(chk.state).glyph}
                </span>
                <span className="font-mono text-sec">{chk.url}</span>
              </span>
            }
            checked={hasCheck(chk.id)}
            onChange={(on) => onToggle(on, chk.id)}
          />
          <span className="ml-auto font-mono text-xs text-mut">
            {chk.expect_status}
          </span>
        </div>
      ))}
      {staged.map((st) => (
        <div key={st.url} className="flex items-center gap-2 py-0.5 pl-6">
          <Check
            label={<span className="font-mono text-sec">{st.url}</span>}
            checked
            onChange={() => onUnstage(st)}
          />
          <span className="text-xs text-warn-text">new</span>
          <span className="ml-auto font-mono text-xs text-mut">
            {st.expect_status}
          </span>
        </div>
      ))}
      {open ? (
        <div className="flex flex-col gap-1 py-1 pl-6">
          <span className="flex items-center gap-2">
            <input
              ref={focusOnMount}
              aria-label="URL to check"
              className="field min-w-0 flex-1 py-[3px] font-mono text-sm"
              placeholder="https://status.example.com/"
              value={url}
              onChange={(e) => setUrl(e.target.value)}
              onKeyDown={keys}
            />
            <input
              aria-label="Expected status"
              title="The answer that counts as up: a code, 2xx or 3xx"
              className="field w-[64px] py-[3px] font-mono text-sm"
              value={status}
              list="outside-statuses"
              onChange={(e) => setStatus(e.target.value)}
              onKeyDown={keys}
            />
            <datalist id="outside-statuses">
              <option value="200" />
              <option value="2xx" />
              <option value="3xx" />
            </datalist>
            <Button small disabled={!typed} onClick={stage}>
              Add
            </Button>
          </span>
          <span className="text-xs text-mut">
            Public sites on ports 80 and 443, probed every minute from another
            server.
          </span>
        </div>
      ) : (
        <button
          type="button"
          className="lnk py-0.5 pl-6 text-sm"
          onClick={() => setOpen(true)}
        >
          + Check a URL
        </button>
      )}
    </div>
  );
}
