import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ReactNode, type RefObject, useRef, useState } from "react";
import { useDiscardChanges, useStageVariables } from "../../data/mutations";
import {
  useIsAdmin,
  useRevealedChanges,
  useRevealedVariables,
  useVariables,
} from "../../data/queries";
import { typedValue } from "../../data/typed";
import type { EnvRef, Variable } from "../../data/types";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { plural } from "../../ui/format";
import { useMountEffect } from "../../ui/hooks";
import {
  Act,
  Button,
  Check,
  ErrorText,
  MoreItem,
  MoreMenu,
  Page,
  SectionHead,
} from "../../ui/kit";
import { orgQueries } from "../org/data";
import { ApplyBox } from "./ApplyBox";
import { parseDotenv } from "./dotenv";
import { hasReference, maskUrlPasswords, resolve } from "./references";

const MASK = "••••••••••••";

function typedOnly(env: EnvRef, v: Variable) {
  if (!v.pending || v.pending === "remove") return undefined;
  const value = typedValue(
    env,
    v.scope === "service" ? v.service : null,
    v.key,
  );
  return value === undefined ? undefined : { new: value };
}

const scopeFlags = (env: EnvRef, service: string | null) =>
  `${service ? `-s ${service}` : "--shared"} -e ${env.environment}`;

const idOf = (v: { key: string; scope: string; service?: string }) =>
  `${v.scope}:${v.service ?? ""}:${v.key}`;

function useShownValues(env: EnvRef, revealAll: boolean) {
  const [revealedIds, setRevealedIds] = useState<ReadonlySet<string>>(
    new Set(),
  );
  const reveal = revealAll || revealedIds.size > 0;
  const revealed = useRevealedVariables(env, null, reveal);
  const revealedChanges = useRevealedChanges(env, reveal);
  const values = new Map<
    string,
    { live?: string; old?: string; new?: string }
  >();
  for (const v of revealed.data ?? []) values.set(idOf(v), { live: v.value });
  for (const c of revealedChanges.data?.variables ?? []) {
    values.set(idOf(c), { ...values.get(idOf(c)), old: c.old, new: c.new });
  }
  const shown = (v: Parameters<typeof idOf>[0]) =>
    revealAll || revealedIds.has(idOf(v));
  return {
    shown,
    valuesOf: (v: Variable) =>
      shown(v) ? values.get(idOf(v)) : typedOnly(env, v),
    show: (v: Variable) => setRevealedIds(new Set([...revealedIds, idOf(v)])),
    all: revealed.data ?? [],
    error: revealed.error ?? revealedChanges.error,
  };
}

/**
 * An environment's variables as an .env-like editor. With a service, its
 * Variables tab: what that service sees, in the order they apply (its
 * own, editable here; the environment's shared ones; the organization's,
 * used by name), each group saying where it is edited. Without, the
 * project Settings' shared lines of one environment, with their apply
 * panel (there is no service header to hold Apply). Lines are edited in
 * place, a .env pastes in, and staged lines go live together with Apply.
 * Values stay masked until an admin shows them, except those staged from
 * this tab, until they are applied or discarded. `footer` goes under the
 * shared lines.
 */
export function VariablesEditor({
  env,
  service,
  footer,
}: {
  env: EnvRef;
  /** The service whose runtime view to show; null for shared lines only. */
  service: string | null;
  footer?: ReactNode;
}) {
  if (service) return <ServiceVariables env={env} service={service} />;
  return <SharedVariables env={env} footer={footer} />;
}

function SharedVariables({ env, footer }: { env: EnvRef; footer?: ReactNode }) {
  const all = useVariables(env, null);
  const isAdmin = useIsAdmin();
  const [revealAll, setRevealAll] = useState(false);
  const paste = usePasteBox();
  const newLine = useRef<HTMLInputElement>(null);
  const values = useShownValues(env, revealAll);
  const shared = all
    .filter((v) => v.scope === "environment")
    .sort((a, b) => a.key.localeCompare(b.key));
  const focusNewLine = useFocusNewLine(newLine);
  useShortcuts([
    { key: "v", label: "paste .env", run: paste.open },
    { key: "n", label: "add variable", run: focusNewLine },
  ]);
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <span id="vars" className="min-w-0 flex-1 text-sec">
          {shared.length === 0
            ? "none yet"
            : `${shared.length}, for every service in ${env.environment}`}
          <span className="text-mut"> · a service's own value wins</span>
        </span>
        <span className="flex gap-4 text-xs text-mut">
          <Actions
            isAdmin={isAdmin}
            revealAll={revealAll}
            onReveal={() => setRevealAll(!revealAll)}
            onPaste={paste.toggle}
            onAdd={focusNewLine}
          />
        </span>
      </div>
      {paste.text !== null && (
        <PasteEnv env={env} service={null} box={paste} text={paste.text} />
      )}
      <ErrorText error={values.error} />
      <Lines labelledBy="vars">
        {shared.map((v, i) => (
          <Line
            key={idOf(v)}
            n={i + 1}
            env={env}
            variable={v}
            values={values.valuesOf(v)}
            all={values.all}
            canReveal={isAdmin && !values.shown(v)}
            onReveal={() => values.show(v)}
          />
        ))}
        <NewLine
          n={shared.length + 1}
          env={env}
          service={null}
          inputRef={newLine}
          onLines={paste.add}
        />
      </Lines>
      <ApplyBox env={env} shows={values.shown} variables={all} />
      {footer}
    </div>
  );
}

function ServiceVariables({ env, service }: { env: EnvRef; service: string }) {
  const org = useOrg();
  const all = useVariables(env, null);
  const isAdmin = useIsAdmin();
  const orgVars = useQuery(orgQueries.variables()).data ?? [];
  const [revealAll, setRevealAll] = useState(false);
  const paste = usePasteBox();
  const newLine = useRef<HTMLInputElement>(null);
  const values = useShownValues(env, revealAll);
  const byKey = (a: Variable, b: Variable) => a.key.localeCompare(b.key);
  const own = all
    .filter((v) => v.scope === "service" && v.service === service)
    .sort(byKey);
  const ownKeys = new Set(own.map((v) => v.key));
  const shared = all.filter((v) => v.scope === "environment").sort(byKey);
  const focusNewLine = useFocusNewLine(newLine);
  useShortcuts([
    { key: "v", label: "paste .env", run: paste.open },
    { key: "n", label: "add variable", run: focusNewLine },
  ]);
  const usedHere = (v: (typeof orgVars)[number]) =>
    (v.used_by ?? []).some(
      (u) =>
        u.project === env.project &&
        u.environment === env.environment &&
        (!u.service || u.service === service),
    );
  return (
    <Page>
      <section aria-labelledby="own" className="flex flex-col gap-3">
        <SectionHead
          id="own"
          aside={own.length}
          right={
            <Actions
              isAdmin={isAdmin}
              revealAll={revealAll}
              onReveal={() => setRevealAll(!revealAll)}
              onPaste={paste.toggle}
              onAdd={focusNewLine}
            />
          }
        >
          {service}'s own
        </SectionHead>
        {paste.text !== null && (
          <PasteEnv env={env} service={service} box={paste} text={paste.text} />
        )}
        <ErrorText error={values.error} />
        <Lines labelledBy="own">
          {own.map((v, i) => (
            <Line
              key={idOf(v)}
              n={i + 1}
              env={env}
              variable={v}
              values={values.valuesOf(v)}
              all={values.all}
              canReveal={isAdmin && !values.shown(v)}
              onReveal={() => values.show(v)}
            />
          ))}
          <NewLine
            n={own.length + 1}
            env={env}
            service={service}
            inputRef={newLine}
            onLines={paste.add}
          />
        </Lines>
      </section>

      <section aria-labelledby="shared" className="flex flex-col gap-3">
        <SectionHead
          id="shared"
          aside={shared.length}
          right={
            <Link
              to="/$org/$project/settings"
              params={{ org, project: env.project }}
              search={{ env: env.environment }}
              hash="variables"
            >
              Edit in Settings › {env.environment}
            </Link>
          }
        >
          Shared with every service in {env.environment}
        </SectionHead>
        {shared.length === 0 ? (
          <p className="text-mut">
            None. A shared variable applies to every service here unless the
            service sets the same name.
          </p>
        ) : (
          <Lines labelledBy="shared">
            {shared.map((v, i) => (
              <Line
                key={idOf(v)}
                n={i + 1}
                env={env}
                variable={v}
                readOnly
                overridden={ownKeys.has(v.key) ? service : undefined}
                values={values.valuesOf(v)}
                all={values.all}
                canReveal={isAdmin && !values.shown(v)}
                onReveal={() => values.show(v)}
              />
            ))}
          </Lines>
        )}
      </section>

      {orgVars.length > 0 && (
        <section aria-labelledby="org-vars" className="flex flex-col gap-3">
          <SectionHead
            id="org-vars"
            aside={orgVars.length}
            right={
              <Link to="/$org/settings/variables" params={{ org }}>
                Edit in Settings › Variables
              </Link>
            }
          >
            Organization
          </SectionHead>
          <p className="-mt-1 wrap-anywhere text-mut">
            Used by name: a value like{" "}
            <span className="font-mono text-info">
              {"${{org."}
              {orgVars[0]?.key}
              {"}}"}
            </span>{" "}
            above reads it.
          </p>
          <Lines labelledBy="org-vars">
            {orgVars.map((v) => (
              <div key={v.key} className={`${grid} hover:bg-hover`}>
                <span />
                <span />
                <span className="truncate" title={v.key}>
                  {v.key}
                </span>
                <span className={`${valueCell} font-sans text-mut`}>
                  {usedHere(v)
                    ? `used in ${env.environment}`
                    : `not used by ${service}`}
                </span>
                <span />
              </div>
            ))}
          </Lines>
        </section>
      )}
    </Page>
  );
}

/** The box for a .env: `text` is what it holds, null while it is closed. */
function usePasteBox() {
  const [text, setText] = useState<string | null>(null);
  const area = useRef<HTMLTextAreaElement>(null);
  return {
    text,
    setText,
    area,
    open: () => setText(text ?? ""),
    close: () => setText(null),
    /** Closes the box, unless it holds something else than `read` by now. */
    done: (read: string) => setText((now) => (now === read ? null : now)),
    toggle: () => setText(text === null ? "" : null),
    /** Opens the box with these lines, after the ones it holds. */
    add: (lines: string) => {
      setText(text ? `${text}\n${lines}` : lines);
      area.current?.focus();
    },
  };
}

function useFocusNewLine(newLine: RefObject<HTMLInputElement | null>) {
  return () => {
    newLine.current?.scrollIntoView({ block: "center", behavior: "smooth" });
    newLine.current?.focus({ preventScroll: true });
  };
}

function Actions({
  isAdmin,
  revealAll,
  onReveal,
  onPaste,
  onAdd,
}: {
  isAdmin: boolean;
  revealAll: boolean;
  onReveal: () => void;
  onPaste: () => void;
  onAdd: () => void;
}) {
  return (
    <span className="flex items-center gap-2">
      <Button onClick={onAdd}>
        Add variable <kbd>N</kbd>
      </Button>
      <MoreMenu label="More variable actions">
        {(close) => (
          <>
            <MoreItem close={close} keyHint="V" onClick={onPaste}>
              Paste .env
            </MoreItem>
            {isAdmin && (
              <MoreItem close={close} onClick={onReveal}>
                {revealAll ? "Hide values" : "Show every value"}
              </MoreItem>
            )}
          </>
        )}
      </MoreMenu>
    </span>
  );
}

function Lines({
  labelledBy,
  children,
}: {
  labelledBy: string;
  children: ReactNode;
}) {
  return (
    <fieldset
      aria-labelledby={labelledBy}
      className="m-0 min-w-0 rounded-panel border border-line p-0 font-mono text-xs"
    >
      {children}
    </fieldset>
  );
}

const pendingMark = { add: "+", update: "~", remove: "−" } satisfies Record<
  NonNullable<Variable["pending"]>,
  string
>;

// Number, mark, name, value and actions in a row; on a phone the value
// goes under the name.
const grid =
  "grid grid-cols-[34px_14px_minmax(120px,200px)_minmax(0,1fr)_auto] items-baseline gap-x-2.5 border-b border-soft py-[7px] pr-3.5 max-sm:grid-cols-[0_10px_minmax(0,1fr)_auto] max-sm:gap-x-1.5";
const lineNumber = "text-right text-faint max-sm:invisible";
const valueCell = "max-sm:col-span-2 max-sm:col-start-3 max-sm:row-start-2";

const pendingRow = {
  add: "bg-add-bg",
  update: "bg-change-bg",
  remove: "bg-remove-bg",
} satisfies Record<NonNullable<Variable["pending"]>, string>;

const pendingWord = {
  add: "added, waits for Apply",
  update: "changed, waits for Apply",
  remove: "removed, waits for Apply",
} satisfies Record<NonNullable<Variable["pending"]>, string>;

const pendingText = {
  add: "text-ok",
  update: "text-warn",
  remove: "text-fail",
} satisfies Record<NonNullable<Variable["pending"]>, string>;

function Line({
  n,
  env,
  variable: v,
  readOnly = false,
  overridden,
  values,
  all,
  canReveal,
  onReveal,
}: {
  n: number;
  env: EnvRef;
  variable: Variable;
  readOnly?: boolean;
  overridden?: string;
  values: { live?: string; old?: string; new?: string } | undefined;
  all: Variable[];
  canReveal: boolean;
  onReveal: () => void;
}) {
  const stage = useStageVariables();
  const discard = useDiscardChanges();
  const [editing, setEditing] = useState<{ shown?: string }>();
  const service = v.scope === "service" ? (v.service ?? null) : null;
  const current = values?.new ?? values?.live;
  const resolved =
    current !== undefined && hasReference(current)
      ? maskUrlPasswords(resolve(current, all))
      : undefined;
  const nothingHidden =
    v.pending === "add" && current !== undefined && !hasReference(current);
  const save = (value: string) => {
    const blankOverHidden = value === "" && editing?.shown === undefined;
    if (blankOverHidden) {
      setEditing(undefined);
      return;
    }
    stage.mutate(
      { env, service, set: { [v.key]: value } },
      { onSuccess: () => setEditing(undefined) },
    );
  };

  return (
    <div
      className={`${grid} group ${v.pending ? pendingRow[v.pending] : "hover:bg-hover"}`}
    >
      <span className={lineNumber}>{n}</span>
      <span
        className={v.pending && pendingText[v.pending]}
        title={v.pending && pendingWord[v.pending]}
      >
        {v.pending && pendingMark[v.pending]}
      </span>
      <span
        className={`truncate ${overridden || v.pending === "remove" ? "line-through" : ""}`}
        title={v.key}
      >
        {v.key}
      </span>
      {editing ? (
        <input
          // biome-ignore lint/a11y/noAutofocus: opened by clicking Edit
          autoFocus
          defaultValue={editing.shown}
          placeholder={editing.shown === undefined ? "new value" : undefined}
          aria-label={`${v.key} value`}
          autoComplete="off"
          onKeyDown={(e) => {
            if (e.key === "Enter") save(e.currentTarget.value);
            if (e.key === "Escape") setEditing(undefined);
          }}
          className={`${valueCell} min-w-0 rounded-tag bg-panel px-1 outline-none ring-1 ring-info`}
        />
      ) : (
        <span
          className={`${valueCell} min-w-0 break-all ${overridden ? "line-through" : ""} ${current !== undefined && hasReference(current) ? "text-info" : ""}`}
        >
          <Value pending={v.pending} values={values} />
          {canReveal && !nothingHidden && (
            <button
              type="button"
              className="lnk ml-2 font-sans text-2xs"
              onClick={onReveal}
            >
              Show
            </button>
          )}
        </span>
      )}
      <span className="flex items-baseline gap-3 font-sans text-2xs">
        <ErrorText error={stage.error ?? discard.error} />
        {overridden && (
          <span className="text-mut">{overridden} sets its own</span>
        )}
        {!readOnly && v.pending !== "remove" && !editing && (
          <button
            type="button"
            className="lnk"
            title={`dock env set ${v.key}=… ${scopeFlags(env, service)}`}
            onClick={() => setEditing({ shown: current })}
          >
            Edit
          </button>
        )}
        {!readOnly && v.pending && (
          <button
            type="button"
            className="lnk"
            disabled={discard.isPending}
            onClick={() =>
              discard.mutate({
                env,
                selection: {
                  variables: [{ key: v.key, ...(service && { service }) }],
                },
              })
            }
            title={`dock discard ${v.key} ${scopeFlags(env, service)}`}
          >
            Discard
          </button>
        )}
        {!readOnly && !v.pending && (
          <MoreMenu label={`${v.key} actions`}>
            {(close) => (
              <MoreItem
                close={close}
                danger
                cli={`dock env unset ${v.key} ${scopeFlags(env, service)}`}
                disabled={stage.isPending}
                onClick={() => stage.mutate({ env, service, unset: [v.key] })}
              >
                Remove {v.key}
              </MoreItem>
            )}
          </MoreMenu>
        )}
      </span>
      {resolved !== undefined && resolved !== current && (
        <span className="col-start-4 col-end-6 text-2xs text-faint max-sm:col-start-3 max-sm:col-end-5">
          → {resolved}
        </span>
      )}
    </div>
  );
}

function Value({
  pending,
  values,
}: {
  pending: Variable["pending"];
  values: { live?: string; old?: string; new?: string } | undefined;
}) {
  switch (pending) {
    case "add":
      return <span className="text-fg">{values?.new ?? MASK}</span>;
    case "update":
      return (
        <>
          <span className="text-fg">{values?.new ?? MASK}</span>{" "}
          <span className="text-faint line-through">{values?.old ?? ""}</span>
        </>
      );
    case "remove":
      return <span className="line-through">{values?.old ?? MASK}</span>;
    case undefined:
      return <>{values?.live ?? MASK}</>;
  }
}

function NewLine({
  n,
  env,
  service,
  inputRef,
  onLines,
}: {
  n: number;
  env: EnvRef;
  service: string | null;
  inputRef: RefObject<HTMLInputElement | null>;
  onLines: (lines: string) => void;
}) {
  const stage = useStageVariables();
  const [text, setText] = useState("");
  const [refused, setRefused] = useState(false);
  const { vars, unread } = parseDotenv(text);
  const add = () => {
    setRefused(unread.length > 0);
    if (vars.length === 0) return;
    stage.mutate(
      {
        env,
        service,
        set: Object.fromEntries(vars.map((v) => [v.name, v.value])),
      },
      { onSuccess: () => setText("") },
    );
  };
  return (
    <div
      className={`${grid} group scroll-my-24 border-b-0 focus-within:bg-info-bg`}
    >
      <span className={`${lineNumber} group-focus-within:text-info`}>{n}</span>
      <span />
      <input
        ref={inputRef}
        value={text}
        onChange={(e) => setText(e.target.value)}
        onPaste={(e) => {
          const pasted = e.clipboardData.getData("text");
          if (!/[\r\n]/.test(pasted.trim())) return;
          e.preventDefault();
          const { value, selectionStart, selectionEnd } = e.currentTarget;
          onLines(
            value.slice(0, selectionStart ?? value.length) +
              pasted +
              value.slice(selectionEnd ?? value.length),
          );
          setText("");
        }}
        onKeyDown={(e) => {
          if (e.key === "Escape") e.currentTarget.blur();
          if (e.key === "Enter") add();
        }}
        placeholder={`NAME=value  ·  for ${service ?? "every service"}`}
        aria-label="New variable, NAME=value"
        autoComplete="off"
        title={`dock env set NAME=value ${scopeFlags(env, service)}`}
        className="col-span-2 min-h-[24px] max-sm:col-span-1 min-w-0 rounded-ctl border border-field bg-transparent px-1.5 py-0.5 outline-none placeholder:text-faint focus:border-info focus:bg-page"
      />
      <span className="flex items-center gap-1.5 font-sans text-2xs text-faint group-focus-within:text-fg">
        {refused && unread.length > 0 && (
          <span role="alert" className="text-fail">
            Write NAME=value and close every quote
          </span>
        )}
        <ErrorText error={stage.error} />
        <button
          type="button"
          className="btn sm"
          disabled={stage.isPending}
          onClick={add}
        >
          Add
        </button>
        ↵
      </span>
      <span className="col-span-full pb-1 pl-[68px] max-sm:pl-7 font-sans text-xs text-faint group-focus-within:text-fg">
        NAME=value, then Enter; several pasted lines open above. Values like{" "}
        {"$"}
        {"{{db.DATABASE_URL}}"} read another service's. They wait for Apply.
      </span>
    </div>
  );
}

function PasteEnv({
  env,
  service,
  box: { setText, area, close, done },
  text,
}: {
  env: EnvRef;
  service: string | null;
  box: ReturnType<typeof usePasteBox>;
  text: string;
}) {
  const stage = useStageVariables();
  const [file, setFile] = useState(".env");
  const [apply, setApply] = useState(false);
  useMountEffect(() => {
    const end = area.current?.value.length ?? 0;
    area.current?.focus();
    area.current?.setSelectionRange(end, end);
  });
  const { vars, unread } = parseDotenv(text);
  return (
    <div className="flex flex-col gap-2">
      <label className="btn sm self-start focus-within:ring-1 focus-within:ring-info">
        Read a .env file
        <input
          type="file"
          className="sr-only"
          onChange={async (e) => {
            const picked = e.target.files?.[0];
            if (!picked) return;
            setFile(picked.name);
            setText(await picked.text());
          }}
        />
      </label>
      <textarea
        ref={area}
        value={text}
        onChange={(e) => setText(e.target.value)}
        onKeyDown={(e) => e.key === "Escape" && close()}
        placeholder={"DATABASE_URL=postgres://...\nLOG_LEVEL=info"}
        aria-label=".env contents"
        autoComplete="off"
        rows={6}
        className="field w-full resize-y font-mono text-xs"
      />
      <div className="flex flex-wrap items-start gap-2.5">
        <Act
          primary
          cli={`dock env import ${file} ${scopeFlags(env, service)}${apply ? " --deploy" : ""}`}
          disabled={vars.length === 0 || unread.length > 0 || stage.isPending}
          onClick={() =>
            stage.mutate(
              {
                env,
                service,
                set: Object.fromEntries(vars.map((v) => [v.name, v.value])),
                apply,
              },
              { onSuccess: () => done(text) },
            )
          }
        >
          {apply ? "Apply" : "Stage"} {plural(vars.length, "variable")} for{" "}
          {service ?? "the environment"}
        </Act>
        <span className="self-center">
          <Check
            label="apply now, with everything waiting to apply"
            checked={apply}
            onChange={setApply}
          />
        </span>
        <Button onClick={close}>Cancel</Button>
        <span className="self-center">
          {unread.length > 0 && (
            <span role="alert" className="text-fail">
              Can't read line {unread.join(", ")}: write NAME=value and close
              every quote
            </span>
          )}
          <ErrorText error={stage.error} />
        </span>
      </div>
    </div>
  );
}
