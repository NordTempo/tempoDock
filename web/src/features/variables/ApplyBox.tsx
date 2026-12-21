import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { useState } from "react";
import { useApplyChanges, useDiscardChanges } from "../../data/mutations";
import {
  useChanges,
  useDeployBlock,
  useEnvironment,
  useRevealedChanges,
} from "../../data/queries";
import type {
  DiscardSelection,
  EnvRef,
  Release,
  ServiceView,
  Variable,
  VariableChange,
} from "../../data/types";
import { isModEnter, modKey, useKeydown, useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { CloseHint, Dialog } from "../../ui/Dialog";
import { plural } from "../../ui/format";
import { Act, Button, DialogFoot, ErrorText, Glyph } from "../../ui/kit";
import { notify } from "../../ui/notice";
import { failurePhrase, stepPhrase } from "../../ui/status";
import { openHelp } from "../help/open";
import { DeployBlocked } from "../servers/parts";
import { imageLabel, shortImage } from "../service/releases";
import { nextRelease, releasedServices, stopsFirst } from "./apply";
import { type StagedLine, StagedLines, stagedLines } from "./stagedLines";

function useStaged({
  env,
  shows = () => false,
  variables = [],
  service,
}: {
  env: EnvRef;
  shows?: (change: VariableChange) => boolean;
  variables?: Variable[];
  service?: string | null;
}) {
  const changes = useChanges(env);
  const revealed = useRevealedChanges(
    env,
    changes.variables.some((c) => shows(c)),
  ).data;
  const { services } = useEnvironment(env);
  const apply = useApplyChanges();
  const discard = useDiscardChanges();
  const busy = apply.isPending || discard.isPending;
  const released = releasedServices(changes, services);
  const releases = released.map(nextRelease);
  const keptImages = released.flatMap((s) => {
    const serving = s.active_release && imageLabel(s.active_release);
    const setting = s.service.image.replace(/^docker\.io\/(library\/)?/, "");
    const staged = changes.settings.some(
      (c) => c.service === s.service.name && c.field === "image",
    );
    return serving && setting && serving !== setting && !staged
      ? [
          `${s.service.name}'s new release runs ${shortImage(serving)}, the image serving now. To try ${shortImage(setting)} again with these changes, deploy instead.`,
        ]
      : [];
  });
  const names = released
    .filter((s) => stopsFirst(changes, s))
    .map((s) => s.service.name);
  const archived = changes.services
    .filter((c) => c.action === "remove")
    .map((c) => c.service);
  const downtime =
    names.length > 0
      ? `${new Intl.ListFormat("en").format(names)} ${names.length === 1 ? "is" : "are each"} down for a few seconds while the running release stops and the new one starts: only one copy can use a volume at a time.`
      : undefined;
  const blocked = useDeployBlock(env);
  const applyBlocked = releases.length > 0 ? blocked : undefined;

  const own: DiscardSelection = {
    variables: changes.variables
      .filter((c) => c.scope === "service" && c.service === service)
      .map((c) => ({ key: c.key, service: c.service })),
    settings: changes.settings
      .filter((c) => c.service === service)
      .map((c) => ({ service: c.service, field: c.field })),
    volumes: changes.volumes
      .filter((c) => c.service === service)
      .map((c) => ({ service: c.service, name: c.name })),
    services: changes.services
      .filter((c) => c.service === service)
      .map((c) => c.service),
    domains: changes.domains
      .filter((c) => c.service === service)
      .map((c) => ({ service: c.service, hostname: c.hostname })),
  };
  const ownCount =
    (own.variables?.length ?? 0) +
    (own.settings?.length ?? 0) +
    (own.volumes?.length ?? 0) +
    (own.services?.length ?? 0) +
    (own.domains?.length ?? 0);

  const lines = stagedLines(env, changes, {
    revealed: revealed?.variables.filter(shows),
    variables,
  });
  return {
    env,
    service,
    services,
    changes,
    apply,
    discard,
    busy,
    releases,
    keptImages,
    downtime,
    stopping: names,
    archived,
    reachesFurther:
      released.some((s) => s.service.name !== service) ||
      names.length > 0 ||
      archived.length > 0,
    applyBlocked,
    own,
    ownCount,
    elsewhere: service ? changes.count - ownCount : 0,
    lines,
    applyLabel:
      releases.length > 0
        ? `Apply: release ${releases.join(", ")}`
        : "Apply, no release needed",
  };
}
type Staged = ReturnType<typeof useStaged>;

/**
 * Shared variables' staged changes (no service header there): the review
 * as a panel on the page. ⌘↵ applies.
 */
export function ApplyBox(props: Parameters<typeof useStaged>[0]) {
  const staged = useStaged(props);
  const { changes, busy, applyBlocked, apply, env } = staged;
  useKeydown((event) => {
    if (changes.count === 0 || busy || applyBlocked) return;
    if (isModEnter(event)) {
      event.preventDefault();
      apply.mutate(env);
    }
  });
  if (changes.count === 0 && !apply.data) return null;
  return (
    <section
      aria-labelledby="staged"
      className={
        changes.count > 0
          ? "flex flex-col gap-3 rounded-panel border border-warn-edge bg-stage-bg px-4 py-3"
          : ""
      }
    >
      <StagedReview staged={staged} />
    </section>
  );
}

/**
 * The service header's control while changes wait to apply: the count,
 * which opens the review drawer (A), and Apply (⌘↵), the view's primary.
 * It sits in the header's action row, so nothing below it moves. Apply
 * takes the whole environment's changes: where that reaches beyond this
 * service, stops one for a few seconds or archives one, it opens the
 * review first, which says so; Apply there runs it.
 */
export function ApplyControl({
  env,
  service,
}: {
  env: EnvRef;
  service: string;
}) {
  const staged = useStaged({ env, service });
  const {
    changes,
    busy,
    applyBlocked,
    apply,
    downtime,
    stopping,
    reachesFurther,
    applyLabel,
    ownCount,
    elsewhere,
  } = staged;
  const [open, setOpen] = useState(false);
  const run = () => {
    if ((reachesFurther || elsewhere > 0) && !open) return setOpen(true);
    apply.mutate(env, {
      onSuccess: (r) =>
        notify(
          r.releases?.length
            ? `Applied: ${r.releases.map((x) => `${x.service} r${x.number}`).join(", ")} going live`
            : "Applied",
        ),
    });
  };
  useKeydown((event) => {
    if (changes.count === 0 || busy || applyBlocked) return;
    if (open) return;
    if (isModEnter(event)) {
      event.preventDefault();
      run();
    }
  });
  useShortcuts(
    changes.count > 0
      ? [{ key: "a", label: "review changes", run: () => setOpen(true) }]
      : [],
  );
  if (changes.count === 0 && !open) return null;
  return (
    <>
      {changes.count > 0 && (
        <span className="flex items-center gap-1.5 rounded-ctl border border-warn-edge bg-stage-bg py-0.5 pr-0.5 pl-1">
          <button
            type="button"
            className="inline-flex min-h-[24px] items-center gap-1.5 rounded-ctl px-1.5 text-xs text-warn-text hover:text-fg"
            title="Review changes waiting to apply (A)"
            aria-haspopup="dialog"
            onClick={() => setOpen(true)}
          >
            <span className="text-warn">
              <span className="dot" />
            </span>
            {ownCount > 0 || elsewhere === 0
              ? `${ownCount || changes.count} to apply`
              : `${elsewhere} elsewhere`}
            {ownCount === 0 && elsewhere > 0 && (
              <span className="-ml-0.5 max-sm:hidden">to apply</span>
            )}
            {ownCount > 0 && elsewhere > 0 && (
              <span className="-ml-1.5 max-sm:hidden">
                , {elsewhere} elsewhere
              </span>
            )}
            {stopping.length > 0 && (
              <span className="text-warn max-sm:hidden" title={downtime}>
                ▲
                <span className="max-[1400px]:sr-only">
                  {" "}
                  restarts{" "}
                  {stopping.length === 1
                    ? stopping[0]
                    : `${stopping.length} services`}
                </span>
              </span>
            )}
          </button>
          <Act
            primary
            small
            cli={`dock apply -e ${env.environment}`}
            disabled={busy || !!applyBlocked}
            title={applyBlocked ?? applyLabel}
            onClick={run}
          >
            Apply <kbd>{modKey.trim()}↵</kbd>
          </Act>
        </span>
      )}
      {open && (
        <Dialog
          title="Changes waiting to apply"
          bare
          onClose={() => setOpen(false)}
          className="fixed inset-y-0 right-0 left-auto m-0 flex h-full max-h-none max-w-[480px] flex-col rounded-none border-y-0 border-r-0"
        >
          <StagedReview staged={staged} drawer onClose={() => setOpen(false)} />
        </Dialog>
      )}
    </>
  );
}

/** Lines under whom they change: `service` first, then the rest by name. */
function groupLines(lines: StagedLine[], service: string | null | undefined) {
  const owners = [...new Set(lines.map((l) => l.owner))];
  const rank = (owner: string | null) =>
    owner === service ? 0 : owner === null ? 1 : 2;
  return owners
    .sort((a, b) => rank(a) - rank(b) || (a ?? "").localeCompare(b ?? ""))
    .map((owner) => [owner, lines.filter((l) => l.owner === owner)] as const);
}

function StagedReview({
  staged,
  drawer,
  onClose,
}: {
  staged: Staged;
  drawer?: boolean;
  onClose?: () => void;
}) {
  const {
    env,
    service,
    services,
    changes,
    apply,
    discard,
    busy,
    releases,
    keptImages,
    downtime,
    archived,
    applyBlocked,
    own,
    ownCount,
    elsewhere,
    lines,
    applyLabel,
  } = staged;
  const applyNow = () => apply.mutate(env);
  useKeydown((event) => {
    if (!drawer || changes.count === 0 || busy || applyBlocked) return;
    if (isModEnter(event)) {
      event.preventDefault();
      applyNow();
    }
  });
  const pad = drawer ? "px-5 py-4" : "";

  if (changes.count === 0) {
    const applied = apply.data;
    if (!applied) return null;
    const skipped = applied.skipped ?? [];
    const failed = applied.failed ?? [];
    return (
      <div className={`flex flex-col gap-1 text-mut ${pad}`}>
        <p>
          <span className="text-ok">✓</span> Applied.{" "}
          {skipped.length > 0 &&
            `${skipped.join(", ")} picks it up after the deploy in progress.`}
        </p>
        {(applied.releases ?? []).map((r) => (
          <AppliedRelease
            key={r.id}
            release={r}
            view={services.find((s) => s.service.name === r.service)}
          />
        ))}
        {failed.map((f) => (
          <p key={f} className="text-warn">
            ▲ Still waiting to apply: {f}
          </p>
        ))}
        {drawer && (
          <Button className="mt-2 self-start" onClick={onClose}>
            Close <kbd>esc</kbd>
          </Button>
        )}
      </div>
    );
  }

  const problem = applyBlocked ? (
    <DeployBlocked env={env} reason={applyBlocked} />
  ) : (
    <ErrorText error={apply.error ?? discard.error} />
  );
  const applyButton = (
    <Button
      primary
      disabled={busy || !!applyBlocked}
      title={applyBlocked ?? applyLabel}
      onClick={applyNow}
      data-autofocus={drawer || undefined}
    >
      Apply {elsewhere > 0 ? `all ${changes.count}` : ""}{" "}
      <kbd>{modKey.trim()}↵</kbd>
    </Button>
  );
  const discardAll = (
    <Button
      title={`dock discard -e ${env.environment}`}
      disabled={busy}
      onClick={() => discard.mutate({ env })}
    >
      Discard {elsewhere > 0 ? `all ${changes.count}` : ""}
    </Button>
  );

  return (
    <>
      <div
        className={
          drawer
            ? "flex items-center border-b border-line px-5 py-3"
            : "flex items-center"
        }
      >
        <h2
          id="staged"
          className={drawer ? "text-md font-semibold" : "font-semibold"}
        >
          <span className="text-warn">
            <span className="dot" />
          </span>{" "}
          {plural(changes.count, "change")} waiting to apply
        </h2>
        {drawer && (
          <button
            type="button"
            aria-label="esc, close"
            className="ml-auto grid min-h-[24px] min-w-[32px] place-items-center rounded-ctl text-faint hover:text-fg"
            onClick={onClose}
          >
            <CloseHint />
          </button>
        )}
      </div>
      <div
        className={`flex flex-col gap-4 ${drawer ? "flex-1 overflow-y-auto" : ""} ${pad}`}
      >
        {changes.last_failure && (
          <p className="text-fail">
            ✕ {changes.last_failure.charAt(0).toUpperCase()}
            {changes.last_failure.slice(1)}.
          </p>
        )}
        {groupLines(lines, service).map(([owner, group]) => (
          <section key={owner ?? ""} className="flex flex-col gap-1">
            <h3 className="text-xs">
              <span className="font-semibold">
                {owner ?? `Shared by all of ${env.environment}`}
              </span>
              {service && owner !== service && (
                <span className="text-mut"> · applied with {service}'s</span>
              )}
            </h3>
            <StagedLines lines={group} />
            {service &&
              owner === service &&
              ownCount > 0 &&
              ownCount < changes.count && (
                <Button
                  small
                  className="mt-1 self-start"
                  title={`dock discard -s ${service} -e ${env.environment}`}
                  disabled={busy}
                  onClick={() => discard.mutate({ env, selection: own })}
                >
                  Discard {service}'s {ownCount}
                </Button>
              )}
          </section>
        ))}
        <div className="flex flex-col gap-1.5 border-t border-soft pt-3 text-xs text-mut">
          <p>
            {releases.length > 0 ? (
              <>
                Applying releases{" "}
                <span className="font-mono text-fg">{releases.join(", ")}</span>
                , health checked as usual.
              </>
            ) : (
              "Applying needs no release: nothing is redeployed."
            )}{" "}
            <button
              type="button"
              className="underline underline-offset-3"
              onClick={() => openHelp("services")}
            >
              How this works
            </button>
          </p>
          {downtime && <p className="text-warn-text">▲ {downtime}</p>}
          {archived.length > 0 && (
            <p className="text-warn-text">
              ▲ {new Intl.ListFormat("en").format(archived)}{" "}
              {archived.length === 1
                ? "is archived: it stops and its domains go down. Its volumes and history stay."
                : "are archived: they stop and their domains go down. Their volumes and history stay."}
            </p>
          )}
          {keptImages.map((text) => (
            <p key={text}>{text}</p>
          ))}
        </div>
      </div>
      {drawer ? (
        <DialogFoot
          className="mx-0 mt-0 mb-0"
          cli={`dock apply -e ${env.environment}`}
          note={problem}
        >
          {discardAll}
          {applyButton}
        </DialogFoot>
      ) : (
        <div className="flex flex-wrap items-center gap-2">
          {applyButton}
          {discardAll}
          <span className="text-xs">{problem}</span>
        </div>
      )}
    </>
  );
}

function AppliedRelease({
  release: r,
  view,
}: {
  release: Release;
  view: ServiceView | undefined;
}) {
  const org = useOrg();
  const link = (text: ReactNode, className = "") => (
    <Link
      to="/$org/$project/$environment/$service/history/$number"
      params={{
        org,
        project: r.project,
        environment: r.environment,
        service: r.service,
        number: String(r.number),
      }}
      className={`underline decoration-faint underline-offset-2 hover:decoration-current ${className}`}
    >
      {text}
    </Link>
  );
  const name = (
    <>
      {r.service} {link(<span className="font-mono">r{r.number}</span>)}
    </>
  );
  const latest = view?.latest_release;
  if (view?.service.active_release === r.number) {
    return view.service.status.health === "starting" ? (
      <p>
        <span className="text-prog">
          <Glyph char="◐" />
        </span>{" "}
        {name} is starting: its health check hasn't passed yet
      </p>
    ) : (
      <p className="text-fg">
        <span className="text-ok">●</span> {name} is serving
      </p>
    );
  }
  if (latest?.number === r.number && latest.status === "failed") {
    return (
      <p className="text-fail">
        ✕ {name} {failurePhrase(latest)} · {link("Details")}
      </p>
    );
  }
  if (view?.active_release && view.active_release.number > r.number) {
    return (
      <p>
        {name} was replaced by r{view.active_release.number}
      </p>
    );
  }
  const step =
    view?.deploying?.number === r.number ? view.deploying.status : r.status;
  return (
    <p>
      <span className="text-prog">
        <Glyph char="◐" />
      </span>{" "}
      {name} {stepPhrase[step]}
    </p>
  );
}
