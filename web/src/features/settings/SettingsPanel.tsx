import { Link, useLocation, useNavigate } from "@tanstack/react-router";
import { Fragment, type ReactNode, useRef, useState } from "react";
import { api, body } from "../../api/client";
import type { components } from "../../api/schema";
import {
  staging,
  useAction,
  useDiscardChanges,
  useStageSettings,
} from "../../data/mutations";
import {
  envPath,
  isDatabase,
  keys,
  listenPort,
  servicePath,
  useChanges,
  useEnvironment,
  useIsAdmin,
  useReleases,
  useService,
  useSession,
  useVolumes,
} from "../../data/queries";
import type {
  Service,
  ServiceRef,
  SettingChange,
  SettingsPatch,
  Volume,
} from "../../data/types";
import { useOrg } from "../../shell/location";
import { useLinkedTarget } from "../../ui/hooks";
import { Act, Button, Check, ErrorText } from "../../ui/kit";
import { ServiceAnalyticsPanel } from "../analytics/ServiceAnalyticsPanel";
import { BackupsPanel } from "../backups/BackupsPanel";
import { autofocus } from "../create/form";
import { engineNames } from "../databases/list";
import { SourceSection } from "../git/SourceSection";
import { EnvServer } from "../servers/parts";
import { ArchiveConfirm } from "../service/ArchiveConfirm";
import { useDiagnosis } from "../service/Diagnosis";
import { DomainsPanel } from "../service/DomainsPanel";
import { imageSetting } from "../service/releases";
import { limitText } from "../service/Usage";
import { HealthOnServer, UptimeChecks } from "../uptime/UptimePanel";
import { ImageUpdatesRow } from "./ImageUpdates";
import { OpenValue } from "./OpenValue";
import { LineBody, SettingsLine } from "./SettingsLine";
import { serviceSettingSections } from "./sections";
import {
  editPlaceholder,
  editText,
  type FlagSettingKey,
  formatSetting,
  isDefaultSetting,
  isSettingKey,
  parseSetting,
  type SettingKey,
  settingLabel,
  type TextSettingKey,
} from "./settings";
import { summaries } from "./summaries";

type KeyedChange = SettingChange & { key: SettingKey };

function sectionOf(key: SettingKey) {
  if (key === "security_headers") return "domains";
  if (key === "image" || key === "dockerfile_path" || key === "build_command")
    return "source";
  if (key.startsWith("health_check")) return "health";
  if (key.startsWith("pre_deploy")) return "deploys";
  return "running";
}

/** The section a link into Settings points at: #domains, or a backup in one (#backup-12). */
const sectionOfHash = (hash: string) =>
  hash.startsWith("backup-") ? "backups" : hash;

/**
 * A service's Settings tab: a line per section (serviceSettingSections)
 * that says what it is set to and opens in place. Links (settings#domains)
 * and search open theirs; closing that line takes it out of the address,
 * so the same link opens it again. In it, one setting per row: a label and the
 * value, dimmed while it is the default; the value opens its editor. Edits are staged
 * like variables and go live together with Apply in the header. `edit`
 * opens one setting's editor (a link that points at a fix, ?edit=port).
 */
export function SettingsPanel({
  serviceRef: ref,
  edit,
}: {
  serviceRef: ServiceRef;
  edit?: TextSettingKey;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const view = useService(ref);
  const { service } = view;
  const { environment } = useEnvironment(ref);
  const volumes = useVolumes(ref);
  const pending = useChanges(ref);
  const isAdmin = useIsAdmin();
  const [archiving, setArchiving] = useState(false);
  const changes = pending.settings.flatMap((c) =>
    c.service === ref.service && isSettingKey(c.field)
      ? [{ ...c, key: c.field }]
      : [],
  );

  const change = (key: SettingKey) => changes.find((c) => c.key === key);
  const portFix = usePortFix(ref, service, change("port"));
  const waiting = new Set<string>(changes.map((c) => sectionOf(c.key)));
  if (volumes.some((v) => v.pending)) waiting.add("running");
  const database = isDatabase(service);
  const countable = view.domains.length > 0 || !database;
  // A row a link brought up stays, and what is typed in it.
  const [named, setNamed] = useState<ReadonlySet<string>>(new Set());
  const nameOf = (key: TextSettingKey) => `${service.id}:${key}`;
  if (edit && !named.has(nameOf(edit)))
    setNamed(new Set([...named, nameOf(edit)]));
  const shows = (key: TextSettingKey) =>
    named.has(nameOf(key)) ||
    !!change(key) ||
    !isDefaultSetting(key, service[key]);
  const hash = useLocation({ select: (l) => l.hash });
  const linked = edit ? sectionOf(edit) : sectionOfHash(hash);
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set([linked]));
  const [shown, setShown] = useState(linked);
  if (linked !== shown) {
    setShown(linked);
    setOpen(new Set([...open, linked]));
  }
  const stay = {
    to: ".",
    replace: true,
    resetScroll: false,
    hashScrollIntoView: false,
  } as const;
  // BackupsPanel brings one backup into view itself.
  useLinkedTarget(!edit && linked !== hash ? undefined : linked, (id) =>
    document.getElementById(id)?.scrollIntoView(),
  );
  const row = (
    label: string,
    hint: string,
    parts: Part[],
    extra?: ReactNode,
    suggest?: Suggestion,
    flag?: Flag,
  ) => (
    <SettingRow
      key={label}
      serviceRef={ref}
      label={label}
      hint={hint}
      parts={parts}
      changes={changes}
      service={service}
      open={!!edit && parts.some((p) => p.key === edit)}
      onClose={() =>
        // Another link may be open by the time a save ends.
        navigate({
          ...stay,
          search: (now) => (parts.some((p) => p.key === now.edit) ? {} : now),
          hash: true,
        })
      }
      extra={extra}
      suggest={suggest}
      flag={flag}
    />
  );

  const bodies: Record<
    (typeof serviceSettingSections)[number]["id"],
    ReactNode
  > = {
    source: (
      <SourceSection
        serviceRef={ref}
        image={row(
          "Image",
          "What Deploy runs. Empty: it builds from source.",
          [{ key: "image" }],
          <ImageNote serviceRef={ref} />,
        )}
        imageSet={service.image !== "" || !!change("image")}
        imageShown={shows("image")}
        build={
          database &&
          !shows("dockerfile_path") &&
          !shows("build_command") ? undefined : (
            <>
              {row(
                "Dockerfile",
                "The Dockerfile a deploy from source builds.",
                [{ key: "dockerfile_path" }],
              )}
              {row("Build command", "For deploys from source.", [
                { key: "build_command" },
              ])}
            </>
          )
        }
      />
    ),
    running: (
      <>
        <dl className="props rows">
          {row(
            "Port",
            "Where the app listens.",
            [
              {
                key: "port",
                shown: service.port
                  ? String(service.port)
                  : `${listenPort(service)} (default)`,
                note: `${service.name}:${listenPort(service)}`,
              },
            ],
            undefined,
            portFix,
          )}
          {row("Start command", "Instead of the image's own.", [
            { key: "start_command" },
          ])}
          {row("CPU", "The most CPU it may use.", [
            { key: "cpus", shown: limitText(service, "cpu") },
          ])}
          {row("Memory", "The most memory it may use.", [
            { key: "memory_mb", shown: limitText(service, "memory") },
          ])}
          <VolumesRow serviceRef={ref} volumes={volumes} />
          {environment.server && (
            <Item label="Server">
              <EnvServer environment={environment} />{" "}
              <span className="text-mut">
                set by{" "}
                <Link
                  to="/$org/$project/settings"
                  params={{ org, project: ref.project }}
                  search={{ env: ref.environment }}
                  hash="server"
                  className="text-sec"
                >
                  {environment.name}
                </Link>
              </span>
            </Item>
          )}
        </dl>
        {(service.data_engine || service.database !== "") && (
          <DatabaseSettings serviceRef={ref} service={service} />
        )}
      </>
    ),
    deploys: (
      <dl className="props rows">
        <Item label="Downtime">
          {service.stateful ? "a few seconds, one copy at a time" : "none"}
        </Item>
        <ImageUpdatesRow serviceRef={ref} view={view} />
        {row(
          "Before it goes live",
          "Runs with the new image first, like migrations.",
          [{ key: "pre_deploy_command" }],
          undefined,
          undefined,
          {
            key: "pre_deploy_snapshot",
            word: "snapshot volumes first",
            title:
              "Snapshot the environment's stateful services before the command runs",
          },
        )}
        {(shows("pre_deploy_command") || shows("pre_deploy_timeout_seconds")) &&
          row("Its time limit", "How long that command may run.", [
            { key: "pre_deploy_timeout_seconds" },
          ])}
      </dl>
    ),
    health: (
      <>
        <dl className="props rows">
          <Item label="Now">
            <HealthOnServer serviceRef={ref} />
          </Item>
          {row(
            "Health check",
            "The path traffic waits on: it moves to a new release once this answers. Empty: a TCP connect.",
            [{ key: "health_check_path" }],
          )}
          {row(
            "Answers within",
            "How long a new release has to answer before the deploy fails and the old one keeps serving.",
            [{ key: "health_check_timeout_seconds" }],
          )}
          {row(
            "Check every",
            "How often it checks while running, or off. It restarts the service when every try fails.",
            [{ key: "health_check_interval_seconds" }],
          )}
          {service.health_check_interval_seconds >= 0 && (
            <>
              {row("Timeout per try", "How long one try may take.", [
                { key: "health_check_probe_timeout_seconds" },
              ])}
              {row("Tries", "Failed tries in a row before it restarts.", [
                { key: "health_check_retries" },
              ])}
              {row(
                "Wait after start",
                "How long after a start failed tries don't count.",
                [{ key: "health_check_start_period_seconds" }],
              )}
            </>
          )}
        </dl>
        <UptimeChecks serviceRef={ref} />
      </>
    ),
    domains: (
      <DomainsPanel
        serviceRef={ref}
        headers={row(
          "Security headers",
          "Added to responses that don't set them: HSTS, nosniff, a referrer policy and SAMEORIGIN framing.",
          [],
          undefined,
          undefined,
          {
            key: "security_headers",
            cli: "--security-headers",
            word: "add them",
            title:
              "Strict-Transport-Security, X-Content-Type-Options, Referrer-Policy and X-Frame-Options; turn off if another site frames the app",
          },
        )}
      />
    ),
    analytics: <ServiceAnalyticsPanel serviceRef={ref} />,
    backups: <BackupsPanel serviceRef={ref} />,
    archive: (
      <LineBody
        actions={
          isAdmin && (
            <Button danger onClick={() => setArchiving(true)}>
              Archive {ref.service}…
            </Button>
          )
        }
      >
        <p className="text-sec">
          Stops it and takes its domains down. Volumes, variables and releases
          are kept, listed under Archived on the project.
          {!isAdmin && " An admin can archive it."}
        </p>
        {archiving && (
          <ArchiveConfirm
            serviceRef={ref}
            onCancel={() => setArchiving(false)}
          />
        )}
      </LineBody>
    ),
  };
  const lines = serviceSettingSections
    .filter((s) => !("stateful" in s) || service.stateful)
    .filter((s) => s.id !== "analytics" || countable);

  return (
    <div className="max-w-[1000px] border-line border-t">
      {lines.map(({ id, label }) => {
        const Summary = summaries[id];
        return (
          <SettingsLine
            key={id}
            id={id}
            title={label}
            summary={<Summary serviceRef={ref} />}
            waiting={waiting.has(id)}
            danger={id === "archive"}
            open={open.has(id)}
            onToggle={() => {
              const next = new Set(open);
              if (!next.delete(id)) next.add(id);
              setOpen(next);
              if (id === linked && !next.has(id))
                navigate({ ...stay, search: {}, hash: "" });
            }}
          >
            <Fragment key={`${ref.project}/${ref.environment}/${ref.service}`}>
              {bodies[id]}
            </Fragment>
          </SettingsLine>
        );
      })}
    </div>
  );
}

const useAddVolume = () =>
  useAction(
    ({
      ref,
      ...volume
    }: {
      ref: ServiceRef;
      name: string;
      mount_path: string;
    }) =>
      body(
        api.POST(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/volumes",
          { params: { path: servicePath(ref) }, body: volume },
        ),
      ),
    ({ ref }) => staging(ref),
  );

function VolumesRow({
  serviceRef: ref,
  volumes,
}: {
  serviceRef: ServiceRef;
  volumes: Volume[];
}) {
  const add = useAddVolume();
  const discard = useDiscardChanges();
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [path, setPath] = useState("");
  const list =
    volumes.length === 0 ? (
      <span className="text-mut">none</span>
    ) : (
      <span className="flex flex-wrap gap-x-4 gap-y-1 font-mono">
        {volumes.map((v) => (
          <span key={v.name}>
            {v.name} <span className="font-sans text-mut">at</span>{" "}
            {v.mount_path}
          </span>
        ))}
      </span>
    );
  const staged = volumes.filter((v) => v.pending);
  if (!open) {
    return (
      <Item label="Volumes">
        <span className="flex flex-col gap-1">
          <OpenValue label="Add a volume" onOpen={() => setOpen(true)}>
            {list}
          </OpenValue>
          {staged.length > 0 && (
            <span className="flex flex-wrap items-baseline gap-3 text-xs text-mut">
              {staged.map((v) => v.name).join(", ")}: goes live with Apply in
              the header.
              <button
                type="button"
                className="lnk"
                disabled={discard.isPending}
                onClick={() =>
                  discard.mutate({
                    env: envPath(ref),
                    selection: {
                      volumes: staged.map((v) => ({
                        service: ref.service,
                        name: v.name,
                      })),
                    },
                  })
                }
              >
                Discard
              </button>
            </span>
          )}
          <ErrorText error={discard.error} />
        </span>
      </Item>
    );
  }
  const cli = `dock volume add ${name.trim() || "<name>"} ${path.trim() || "<path>"} -s ${ref.service} -e ${ref.environment}`;
  return (
    <Item label="Volumes">
      {volumes.length > 0 && list}
      <form
        aria-label="Add volume"
        className="mt-1.5 flex flex-wrap items-center gap-2"
        onKeyDown={(e) => e.key === "Escape" && setOpen(false)}
        onSubmit={(e) => {
          e.preventDefault();
          add.mutate(
            { ref, name: name.trim(), mount_path: path.trim() },
            {
              onSuccess: () => {
                setOpen(false);
                setName("");
                setPath("");
              },
            },
          );
        }}
      >
        <input
          // biome-ignore lint/a11y/noAutofocus: opened on request
          autoFocus
          aria-label="Volume name"
          placeholder="data"
          value={name}
          onChange={(e) => setName(e.target.value)}
          className="field w-32 py-1 font-mono"
        />
        <span className="text-mut">at</span>
        <input
          aria-label="Mount path"
          placeholder="/var/lib/data"
          value={path}
          onChange={(e) => setPath(e.target.value)}
          className="field w-52 py-1 font-mono"
        />
        <Act
          small
          primary
          type="submit"
          cli={cli}
          disabled={add.isPending || !name.trim() || !path.startsWith("/")}
          title={
            path && !path.startsWith("/")
              ? "The path must be absolute"
              : undefined
          }
        >
          Save
        </Act>
        <Button small onClick={() => setOpen(false)}>
          Cancel
        </Button>
        <AppliesLater />
        <ErrorText error={add.error} />
      </form>
    </Item>
  );
}

/** Beside a form's buttons: Save keeps the change, Apply puts it live. */
function AppliesLater() {
  return (
    <span className="text-xs text-mut">
      Goes live with Apply in the header.
    </span>
  );
}

function Item({ label, children }: { label: string; children: ReactNode }) {
  return (
    <>
      <dt>
        <span className="block text-sec">{label}</span>
      </dt>
      <dd>{children}</dd>
    </>
  );
}

/** A setting's value as shown in its row: dimmed while it is the default. */
function Shown({ text, isDefault }: { text: string; isDefault: boolean }) {
  const value = text.replace(/ \(default\)$/, "");
  return isDefault ? <span className="text-mut">{value}</span> : value;
}

function ImageNote({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const org = useOrg();
  const { service } = useService(ref);
  const image = imageSetting(service, useReleases(ref));
  const failed = image.failed && (
    <Link
      to="/$org/$project/$environment/$service/releases/$number"
      params={{ org, ...ref, number: String(image.failed.number) }}
      className="text-fail underline decoration-fail-edge underline-offset-2 hover:decoration-current"
    >
      failed as r{image.failed.number}
    </Link>
  );
  if (!image.differs) return failed || null;
  return (
    <span className="flex flex-col gap-0.5 text-xs">
      {failed}
      <span className="text-mut">
        Serving now: <span className="font-mono text-ok">{image.now}</span> as r
        {image.serving?.number}. Deploy runs the image above; applying saved
        changes keeps the serving one.
      </span>
    </span>
  );
}

type Part = {
  key: TextSettingKey;
  word?: string;
  shown?: string;
  /** Shown dimmed after the value. */
  note?: string;
};

type Flag = { key: FlagSettingKey; word: string; title: string; cli?: string };

type Suggestion = { key: TextSettingKey; value: string; why: string };

/**
 * The port the app said it listened on, when the last release that ran
 * the port about to be used (staged, or the setting) failed its health
 * check because the app listened elsewhere: the deploy diagnosis' fix
 * (ADR 0071, rule port_mismatch). Undefined otherwise.
 */
function usePortFix(
  ref: ServiceRef,
  service: Service,
  staged: KeyedChange | undefined,
): Suggestion | undefined {
  const port = staged ? Number(staged.new) : service.port;
  const last = useReleases(ref).find((r) => r.config.port === port);
  const failed =
    last?.status === "failed" && last.diagnosis?.rule === "port_mismatch"
      ? last
      : undefined;
  const fix = useDiagnosis(ref, failed)?.cause.fix;
  if (!failed || fix?.setting !== "port" || !fix.suggested) return undefined;
  if (fix.suggested === String(port)) return undefined;
  return {
    key: "port",
    value: fix.suggested,
    why: `The app listened on ${fix.suggested} in r${failed.number}`,
  };
}

function SettingRow({
  serviceRef: ref,
  label,
  hint,
  parts,
  changes,
  service,
  open,
  onClose,
  extra,
  suggest,
  flag,
}: {
  serviceRef: ServiceRef;
  label: string;
  hint: string;
  parts: Part[];
  changes: KeyedChange[];
  service: Service;
  /** Linked to (?edit=port): shows its editor. `onClose` ends the link. */
  open: boolean;
  onClose: () => void;
  extra?: ReactNode;
  suggest?: Suggestion;
  flag?: Flag;
}) {
  const stage = useStageSettings();
  const discard = useDiscardChanges();
  const change = (key: SettingKey) => changes.find((c) => c.key === key);
  const start = () =>
    Object.fromEntries(
      parts.map(({ key }) => [
        key,
        editText(key, change(key)?.new ?? service[key]),
      ]),
    ) as Record<TextSettingKey, string>;
  const [draft, setDraft] = useState<Record<TextSettingKey, string> | null>(
    () => (open ? start() : null),
  );
  const flagStart = () => {
    if (!flag) return false;
    const c = change(flag.key);
    return c ? c.new === "true" : service[flag.key];
  };
  const [flagOn, setFlagOn] = useState(flagStart);
  const [opened, setOpened] = useState(() =>
    open ? { text: start(), flag: flagStart() } : null,
  );
  const [error, setError] = useState<Error | null>(null);
  const edit = () => {
    setError(null);
    setDraft(start());
    setFlagOn(flagStart());
    setOpened({ text: start(), flag: flagStart() });
  };
  const [linked, setLinked] = useState(open);
  if (open !== linked) {
    setLinked(open);
    if (open && !draft) edit();
  }
  const form = useRef<HTMLFormElement>(null);
  useLinkedTarget(open ? label : undefined, () =>
    form.current?.querySelector("input")?.focus(),
  );
  const close = () => {
    setDraft(null);
    setOpened(null);
    if (open) onClose();
  };
  const [only, ...more] = parts;
  const visible = label.toLowerCase();
  const own = only && more.length === 0 ? settingLabel[only.key] : visible;
  const name = own === visible ? visible : `${visible} (${own})`;
  const custom = parts.filter(
    ({ key }) => key !== "image" && start()[key] !== "",
  );
  const saved: SettingKey[] = [
    ...parts.filter(({ key }) => change(key)).map(({ key }) => key),
    ...(flag && change(flag.key) ? [flag.key] : []),
  ];

  const cancel = () => {
    setError(null);
    stage.reset();
    close();
  };
  const submit = (values: Record<TextSettingKey, string>) => {
    const before = opened?.text ?? start();
    let patch: SettingsPatch = {};
    for (const { key } of parts) {
      if (values[key] === before[key]) continue;
      const one = parseSetting(key, values[key]);
      if (one instanceof Error) return setError(one);
      patch = { ...patch, ...one };
    }
    if (flag && opened && flagOn !== opened.flag)
      patch = { ...patch, [flag.key]: flagOn };
    setError(null);
    if (Object.keys(patch).length === 0) return close();
    stage.mutate({ ref, patch }, { onSuccess: close });
  };

  const value = ({ key, shown }: { key: SettingKey; shown?: string }) => {
    const c = change(key);
    if (c) {
      return (
        <span className="rounded-ctl bg-stage-bg px-1">
          <span className="text-mut line-through">
            {formatSetting(key, c.old)}
          </span>{" "}
          <span className="text-warn-text">{formatSetting(key, c.new)}</span>
        </span>
      );
    }
    return (
      <Shown
        text={shown ?? formatSetting(key, service[key])}
        isDefault={isDefaultSetting(key, service[key])}
      />
    );
  };
  const suggestion = suggest && (
    <span className="text-xs text-warn-text">
      {suggest.why}.{" "}
      <button
        type="button"
        className="lnk"
        disabled={stage.isPending}
        onClick={() =>
          submit({ ...(draft ?? start()), [suggest.key]: suggest.value })
        }
      >
        Use {suggest.value}
      </button>
    </span>
  );

  return (
    <Item label={label}>
      {draft ? (
        <form
          ref={form}
          aria-label={`Edit ${name}`}
          className="flex flex-col gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            submit(draft);
          }}
          onKeyDown={(e) => e.key === "Escape" && cancel()}
        >
          <span className="text-xs text-mut">{hint}</span>
          <span className="flex flex-wrap items-center gap-x-3 gap-y-2">
            {parts.map(({ key, word }, i) => (
              <label key={key} className="flex min-w-0 flex-col gap-1">
                <span
                  className={parts.length > 1 ? "text-xs text-mut" : "sr-only"}
                >
                  {word ?? settingLabel[key]}
                </span>
                <input
                  // biome-ignore lint/a11y/noAutofocus: opened by Edit
                  autoFocus={i === 0}
                  value={draft[key]}
                  placeholder={editPlaceholder(key)}
                  onChange={(e) =>
                    setDraft({ ...draft, [key]: e.target.value })
                  }
                  style={{
                    width: `${Math.max(draft[key].length, parts.length > 1 ? 10 : 24) + 3}ch`,
                  }}
                  className="field max-w-full py-1 font-mono"
                />
              </label>
            ))}
            {flag && (
              <span className="flex min-h-[30px] items-center">
                <Check
                  label={flag.word}
                  title={flag.title}
                  checked={flagOn}
                  onChange={setFlagOn}
                />
              </span>
            )}
            <span className="flex flex-wrap items-center gap-2">
              <Act
                small
                primary
                type="submit"
                disabled={stage.isPending}
                cli={
                  flag?.cli && parts.length === 0
                    ? `dock service update ${ref.service} ${flag.cli}=${flagOn} -e ${ref.environment}`
                    : undefined
                }
              >
                Save
              </Act>
              <Button small onClick={cancel}>
                Cancel
              </Button>
              {custom.length > 0 && (
                <Button
                  small
                  disabled={stage.isPending}
                  onClick={() =>
                    submit({
                      ...draft,
                      ...Object.fromEntries(custom.map(({ key }) => [key, ""])),
                    })
                  }
                >
                  Use default
                </Button>
              )}
              <AppliesLater />
            </span>
          </span>
          {suggestion}
          <ErrorText error={error ?? stage.error} />
        </form>
      ) : (
        <span className="flex flex-col gap-1">
          <OpenValue label={`Edit ${name}`} onOpen={edit}>
            <span
              className={`font-mono ${saved.length > 0 ? "flex flex-wrap items-baseline gap-x-3 gap-y-1 break-all" : "block truncate"}`}
            >
              {parts.map((part) => (
                <span key={part.key}>
                  {part.word && (
                    <span className="font-sans text-mut">{part.word} </span>
                  )}
                  {value(part)}
                  {part.note && (
                    <span className="text-mut"> · {part.note}</span>
                  )}
                </span>
              ))}
              {flag && parts.length === 0 && value({ key: flag.key })}
              {flag &&
                parts.length > 0 &&
                (flagStart() || change(flag.key)) && (
                  <span>
                    <span className="font-sans text-mut">{flag.word} </span>
                    {value({ key: flag.key })}
                  </span>
                )}
            </span>
          </OpenValue>
          {saved.length > 0 && (
            <span className="flex flex-wrap items-baseline gap-3 text-xs text-mut">
              Goes live with Apply in the header.
              <button
                type="button"
                className="lnk"
                disabled={discard.isPending}
                onClick={() =>
                  discard.mutate({
                    env: envPath(ref),
                    selection: {
                      settings: saved.map((key) => ({
                        service: ref.service,
                        field: key,
                      })),
                    },
                  })
                }
              >
                Discard
              </button>
            </span>
          )}
          {suggestion}
          {extra}
          <ErrorText error={discard.error} />
        </span>
      )}
    </Item>
  );
}

type DatabaseSetting = Service["database"];
type UpdateDatabaseSettings =
  components["schemas"]["UpdateDatabaseSettingsRequest"];

const databaseChoices: { value: DatabaseSetting; label: string }[] = [
  { value: "", label: "detect" },
  { value: "postgres", label: "postgres" },
  { value: "mysql", label: "mysql" },
  { value: "redis", label: "redis" },
  { value: "mongodb", label: "mongodb" },
  { value: "libsql", label: "libsql" },
  { value: "clickhouse", label: "clickhouse" },
  { value: "none", label: "none" },
];

function detectedText(service: Service) {
  if (service.database === "none") return "not a database: no Data tab";
  if (service.database) return `${engineNames[service.database]}, set here`;
  return service.data_engine
    ? `${engineNames[service.data_engine]}, detected from the image`
    : "not detected from the image; choose its engine if it is one";
}

/**
 * Dock-side database settings (ADR 0016 section 1), as rows under
 * Running: the database it is (detected, or picked in its form) and the
 * variable with the connection URL. They apply at once, never staged and
 * never a release. Changing them needs scope deploy; others see them
 * read-only.
 */
function DatabaseSettings({
  serviceRef: ref,
  service,
}: {
  serviceRef: ServiceRef;
  service: Service;
}) {
  const scope = useSession()?.scope;
  const canEdit = scope === "deploy" || scope === "admin";
  const save = useAction(
    (req: UpdateDatabaseSettings) =>
      body(
        api.PUT(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/database-settings",
          { params: { path: ref }, body: req },
        ),
      ),
    () => [keys.overview(ref.project), keys.data(ref), ["audit"]],
  );
  const [draft, setDraft] = useState<string | null>(null);
  const [pickingEngine, setPickingEngine] = useState(false);
  const urlVariable = service.database_url_variable;
  const cli = [
    `dock db settings --database ${service.database || "detect"}`,
    `--url-variable ${draft?.trim() || urlVariable || "''"}`,
    `-s ${ref.service} -e ${ref.environment}`,
  ]
    .filter(Boolean)
    .join(" ");

  return (
    <div className="flex flex-col">
      <dl className="props rows border-t-0">
        <Item label="Database">
          {pickingEngine ? (
            <form
              aria-label="Edit database"
              className="flex flex-col gap-2"
              onSubmit={(e) => e.preventDefault()}
              onKeyDown={(e) => e.key === "Escape" && setPickingEngine(false)}
            >
              <span className="text-xs text-mut">
                Which database it is decides its Data tab. Applies at once.
              </span>
              <span className="flex flex-wrap items-center gap-2">
                <span className="seg">
                  {databaseChoices.map((c) => (
                    <button
                      key={c.label}
                      type="button"
                      ref={service.database === c.value ? autofocus : undefined}
                      aria-pressed={service.database === c.value}
                      disabled={save.isPending}
                      onClick={() =>
                        service.database === c.value
                          ? setPickingEngine(false)
                          : save.mutate(
                              { database: c.value },
                              { onSuccess: () => setPickingEngine(false) },
                            )
                      }
                    >
                      {c.label}
                    </button>
                  ))}
                </span>
                <Button small onClick={() => setPickingEngine(false)}>
                  Cancel
                </Button>
              </span>
            </form>
          ) : (
            <OpenValue
              label="Edit the database"
              onOpen={canEdit ? () => setPickingEngine(true) : undefined}
            >
              {detectedText(service)}
            </OpenValue>
          )}
        </Item>
        <Item label="URL variable">
          {draft !== null ? (
            <form
              aria-label="Edit the database URL variable"
              className="flex flex-col gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                save.mutate(
                  { database_url_variable: draft.trim() },
                  { onSuccess: () => setDraft(null) },
                );
              }}
              onKeyDown={(e) => e.key === "Escape" && setDraft(null)}
            >
              <span className="text-xs text-mut">
                The variable the Data tab reads its login from, as the active
                release has it. Empty finds it.
              </span>
              <input
                ref={autofocus}
                value={draft}
                aria-label="Database URL variable"
                placeholder="DATABASE_URL or api.DATABASE_URL"
                onChange={(e) => setDraft(e.target.value)}
                className="field w-72 max-w-full font-mono text-xs"
              />
              <span className="flex flex-wrap items-center gap-2">
                <Act
                  small
                  primary
                  type="submit"
                  cli={cli}
                  disabled={save.isPending || draft.trim() === urlVariable}
                >
                  Save
                </Act>
                <Button small onClick={() => setDraft(null)}>
                  Cancel
                </Button>
                <span className="text-xs text-mut">Applies at once.</span>
              </span>
            </form>
          ) : (
            <OpenValue
              label="Edit the database URL variable"
              onOpen={canEdit ? () => setDraft(urlVariable) : undefined}
            >
              <span className="font-mono">
                {urlVariable || (
                  <span className="font-sans text-mut">
                    default: DATABASE_URL, then POSTGRES_*
                  </span>
                )}
              </span>
            </OpenValue>
          )}
        </Item>
      </dl>
      <ErrorText error={save.error} />
    </div>
  );
}
