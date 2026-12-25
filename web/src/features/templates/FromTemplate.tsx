import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { type ReactNode, useRef, useState } from "react";
import { useAction } from "../../data/action";
import { useIsAdmin, useIsOperator } from "../../data/queries";
import type { EnvRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { Button, ErrorText } from "../../ui/kit";
import {
  autofocus,
  Field,
  Fields,
  Footer,
  input,
  invalid,
  nameProblem,
  toName,
  useValidation,
} from "../create/form";
import {
  type AppTemplate,
  appTemplates,
  type TemplateInput,
  type UseTemplate,
  useRemoveTemplate,
  useUseTemplate,
} from "./data";
import { Mark } from "./Mark";

const order = [
  "analytics",
  "content",
  "automation",
  "monitoring",
  "dev",
  "security",
  "internal tools",
  "productivity",
  "docs",
  "files",
  "media",
  "email",
  "chat",
  "crm",
  "finance",
  "personal",
  "ai",
  "databases",
];

const arg = (v: string) =>
  /^[\w@%+=:,./-]+$/.test(v) ? v : `'${v.replaceAll("'", `'\\''`)}'`;

/** MB as the picker shows it: 512 MB, 1.5 GB. */
export const memText = (mb: number) =>
  mb >= 1024 ? `${Math.round((mb / 1024) * 10) / 10} GB` : `${mb} MB`;

const shortImage = (image: string) =>
  (image.split("@")[0] ?? image).split("/").at(-1) ?? image;

/**
 * The Template source of New service and New project (ADR 0083, mock A):
 * the categories as a line of words, the catalog below them on the left
 * with search over every template, the picked template on the right
 * with its name, domain and inputs, and the services it creates. Using it
 * is `dock template use`; it opens the main service, or lists what didn't
 * work (a domain, a first deploy). `head` is the dialog's fields above
 * (environment, source). New project passes `newProject`, which is created
 * with the services or not at all, and `missing`, what it still needs.
 */
export function FromTemplate({
  env,
  taken,
  head,
  initial,
  newProject,
  generates,
  missing,
  onClose,
}: {
  env: EnvRef;
  /** Service names already in the environment. */
  taken: readonly string[];
  /** `creating` once Create is clicked: what it names can't change then. */
  head: (creating: boolean) => ReactNode;
  initial?: string;
  newProject?: UseTemplate["new_project"];
  /** Whether Dock can generate an address in the environment. */
  generates: boolean;
  missing?: string | false;
  onClose: () => void;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const catalog = useQuery(appTemplates());
  const use = useUseTemplate();
  const remove = useRemoveTemplate();
  const isAdmin = useIsAdmin();
  const operator = useIsOperator();
  const creating = useAction(
    async (request: Parameters<typeof use.mutateAsync>[0]) => {
      const res = await use.mutateAsync(request);
      const failures = res.failed ?? [];
      if (failures.length > 0) {
        setFailed({ services: res.services ?? [], failed: failures });
        return;
      }
      await navigate({
        to: "/$org/$project/$environment/$service",
        params: {
          org,
          ...request.env,
          service: res.services?.[0] ?? request.template,
        },
      });
      onClose();
    },
    () => [],
  );
  const v = useValidation();
  const [search, setSearch] = useState("");
  const [category, setCategory] = useState("");
  const list = useRef<HTMLDivElement>(null);
  const [picked, setPicked] = useState(initial ?? "");
  const [typed, setTyped] = useState<string | null>(null);
  const [domain, setDomain] = useState("");
  const [inputs, setInputs] = useState<Record<string, string>>({});
  const [failed, setFailed] = useState<{
    services: string[];
    failed: string[];
  } | null>(null);

  const all = catalog.data ?? [];
  const q = search.trim().toLowerCase();
  const shown = all
    .filter((t) =>
      q
        ? `${t.name} ${t.title} ${t.summary} ${t.category}`
            .toLowerCase()
            .includes(q)
        : !category || group(t) === category,
    )
    .sort(
      (a, b) =>
        rank(a) - rank(b) ||
        group(a).localeCompare(group(b)) ||
        a.title.localeCompare(b.title),
    );
  const t =
    shown.find((x) => x.name === picked) ??
    shown[0] ??
    all.find((x) => x.name === picked);
  if (t && t.name !== picked) {
    setPicked(t.name);
    setTyped(null);
    setInputs({});
  }

  function pick(next: AppTemplate | undefined) {
    if (!next || next.name === t?.name) return;
    setPicked(next.name);
    setTyped(null);
    setInputs({});
    creating.reset();
  }

  if (failed) {
    const main = failed.services[0] ?? "";
    return (
      <div className="flex flex-col gap-3">
        <p>
          Created{" "}
          <span className="font-mono">{failed.services.join(", ")}</span>, but
          not everything worked:
        </p>
        <ul className="list-disc pl-5 text-warn-text">
          {failed.failed.map((f) => (
            <li key={f}>{f}</li>
          ))}
        </ul>
        <div className="flex gap-2">
          <Link
            to="/$org/$project/$environment/$service"
            params={{ org, ...env, service: main }}
            className="btn pri"
            ref={autofocus}
            onClick={onClose}
          >
            Open {main}
          </Link>
          <Button onClick={onClose}>Close</Button>
        </div>
      </div>
    );
  }

  const name = typed ?? t?.name ?? "";
  const names = (t?.services ?? []).map((s) =>
    s.main ? name : `${name}-${s.name}`,
  );
  const nameError =
    nameProblem("service", name, taken) ??
    (names.find((n) => taken.includes(n) || n.length > 32) &&
      `${names.find((n) => taken.includes(n) || n.length > 32)} would be taken or too long. Pick another name.`) ??
    v.required(!name, "Enter a name.");
  const value = (key: string, fallback = "") => inputs[key] ?? fallback;
  const inputError = (i: TemplateInput) => {
    const val = value(i.key, i.default).trim();
    if (i.kind === "email" && val && !val.includes("@"))
      return "Enter an email address.";
    return v.required(!val && !i.optional, `Enter ${i.label.toLowerCase()}.`);
  };
  const need = [
    (creating.isPending ? false : missing) ?? false,
    ...(t?.inputs ?? [])
      .filter((i) => !i.optional && !value(i.key, i.default).trim())
      .map((i) => i.label.toLowerCase()),
  ];
  const blocked =
    !t ||
    need.some(Boolean) ||
    !!nameProblem("service", name, taken) ||
    names.some((n) => taken.includes(n) || n.length > 32) ||
    (t.inputs ?? []).some(
      (i) =>
        i.kind === "email" && !!value(i.key) && !value(i.key).includes("@"),
    );

  const sets = (t?.inputs ?? [])
    .filter((i) => inputs[i.key] !== undefined && inputs[i.key] !== i.default)
    .map(
      (i) =>
        ` --set ${i.key}=${i.kind === "secret" ? "<secret>" : arg(value(i.key))}`,
    )
    .join("");
  const others = (newProject?.environments ?? []).filter(
    (e) => e !== env.environment,
  );
  const cli = [
    `dock template use ${t?.name ?? "<template>"}${newProject ? " --new-project" : ""}${typed && typed !== t?.name ? ` --name ${typed}` : ""}${domain.trim() ? ` --domain ${domain.trim()}` : ""}${sets} -e ${env.environment} -p ${env.project || "<project>"}`,
    ...others.map(
      (e) => `dock environment create ${e} -p ${env.project || "<project>"}`,
    ),
  ];

  function submit() {
    if (!t || !v.check(!blocked)) return;
    const filled = Object.fromEntries(
      (t.inputs ?? [])
        .map((i) => [i.key, value(i.key, i.default).trim()] as const)
        .filter(([, val]) => val !== ""),
    );
    creating.mutate({
      env,
      template: t.name,
      name,
      ...(t.domain && domain.trim() && { domain: domain.trim() }),
      inputs: filled,
      ...(newProject && { new_project: newProject }),
      detach: true,
    });
  }

  const counts = new Map<string, number>();
  for (const x of all) counts.set(group(x), (counts.get(group(x)) ?? 0) + 1);
  const categories = [
    ...(counts.has(orgGroup) ? [orgGroup] : []),
    ...order.filter((c) => counts.has(c)),
    ...[...counts.keys()].filter((c) => c !== orgGroup && !order.includes(c)),
  ];
  const headers = !category || !!q;

  let lastCategory = "";
  return (
    <form
      ref={v.form}
      aria-label="New service from a template"
      onSubmit={(e) => {
        e.preventDefault();
        submit();
      }}
    >
      {head(creating.isPending)}
      {all.length > 0 && (
        <fieldset
          aria-label="Categories"
          className="mt-3 flex min-w-0 gap-x-3.5 gap-y-0.5 overflow-x-auto border-t border-line pt-2.5 pb-2 whitespace-nowrap sm:flex-wrap"
        >
          {["", ...categories].map((c) => {
            const on = !q && category === c;
            return (
              <button
                key={c || "all"}
                type="button"
                aria-pressed={on}
                onClick={() => {
                  setCategory(c);
                  setSearch("");
                  list.current?.scrollTo({ top: 0 });
                }}
                className={`flex-none border-b py-px ${on ? "border-fg text-fg" : "border-transparent text-mut hover:text-fg"}`}
              >
                {c ? label(c) : "All"}
                <span className="ml-1 text-tag text-faint">
                  {c ? counts.get(c) : all.length}
                </span>
              </button>
            );
          })}
        </fieldset>
      )}
      <div
        className={`grid min-h-[420px] grid-cols-1 border-t border-line sm:grid-cols-[280px_minmax(0,1fr)] ${all.length > 0 ? "" : "mt-3"}`}
      >
        <div className="flex max-h-[290px] flex-col sm:max-h-[460px] border-line py-2.5 sm:border-r sm:pr-2.5">
          <input
            ref={initial ? undefined : autofocus}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            onKeyDown={(e) => {
              if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
              e.preventDefault();
              const i = shown.findIndex((x) => x.name === t?.name);
              pick(shown[i + (e.key === "ArrowDown" ? 1 : -1)]);
            }}
            placeholder={`Search ${all.length || ""} templates`}
            aria-label="Search templates"
            spellCheck={false}
            autoComplete="off"
            className={`${input} w-full font-sans`}
          />
          <div
            ref={list}
            role="listbox"
            aria-label="Templates"
            className="mt-1.5 min-h-0 flex-1 overflow-y-auto"
          >
            {catalog.error && <ErrorText error={catalog.error} />}
            {shown.map((x) => {
              const header = headers && group(x) !== lastCategory && group(x);
              lastCategory = group(x);
              return (
                <div key={x.name}>
                  {header && (
                    <div className="px-2.5 pt-2.5 pb-1 text-xs text-mut">
                      {label(header)}
                    </div>
                  )}
                  <button
                    type="button"
                    role="option"
                    aria-selected={x.name === t?.name}
                    onClick={() => pick(x)}
                    className={`flex w-full items-center gap-2.5 rounded-ctl px-2.5 py-1.5 text-left ${x.name === t?.name ? "bg-sel" : "hover:bg-hover"}`}
                  >
                    <Mark path={x.mark} title={x.title} />
                    <span className="flex-none text-fg">{x.title}</span>
                    <span className="min-w-0 truncate text-xs text-mut">
                      {x.summary}
                    </span>
                    <span className="ml-auto flex-none pl-1 font-mono text-tag text-faint">
                      {memText(x.memory_mb)}
                    </span>
                  </button>
                </div>
              );
            })}
            {catalog.data && shown.length === 0 && (
              <p className="px-2.5 py-2 text-xs text-mut">
                No template matches. New project can start from a Compose file.
              </p>
            )}
          </div>
        </div>
        {t && (
          <div className="min-w-0 border-t border-line py-4 sm:border-t-0 sm:pl-4">
            <div className="flex items-center gap-2.5">
              <Mark path={t.mark} title={t.title} large />
              <div className="min-w-0">
                <div className="text-md font-semibold">{t.title}</div>
                <div className="text-xs text-mut">
                  {t.summary}{" "}
                  <span className="text-faint">
                    · {t.org ? "the organization's" : t.license}
                    {t.website && (
                      <>
                        {" · "}
                        <a
                          href={t.website}
                          target="_blank"
                          rel="noreferrer"
                          className="text-faint hover:text-fg"
                        >
                          {t.website.replace(/^https:\/\/(www\.)?/, "")}
                        </a>
                      </>
                    )}
                  </span>
                </div>
              </div>
            </div>
            <div className="mt-4">
              <Fields>
                <Field label="Service name" error={nameError || undefined}>
                  <input
                    ref={initial ? autofocus : undefined}
                    value={name}
                    onChange={(e) => setTyped(toName(e.target.value))}
                    spellCheck={false}
                    autoComplete="off"
                    aria-invalid={!!nameError}
                    className={`${input} ${invalid(nameError || undefined)}`}
                  />
                </Field>
                {t.domain && (
                  <Field
                    label="Domain"
                    note={
                      !generates &&
                      !domain.trim() && (
                        <span className="text-warn-text">
                          Dock can't generate an address here: the server has no
                          base domain. Type a domain, or{" "}
                          {operator
                            ? "give the server a base domain in the console."
                            : "ask a platform operator to give the server one."}
                        </span>
                      )
                    }
                  >
                    <input
                      value={domain}
                      onChange={(e) => setDomain(e.target.value.trim())}
                      placeholder={generates ? "generated" : "app.example.com"}
                      spellCheck={false}
                      autoComplete="off"
                      className={input}
                    />
                  </Field>
                )}
                {(t.inputs ?? []).map((i) => {
                  const error = inputError(i);
                  const set = (val: string) =>
                    setInputs((cur) => ({ ...cur, [i.key]: val }));
                  return (
                    <Field
                      key={i.key}
                      label={i.label}
                      error={error}
                      note={i.help}
                    >
                      {i.kind === "choice" ? (
                        <select
                          value={value(i.key, i.default)}
                          onChange={(e) => set(e.target.value)}
                          className="w-fit font-mono"
                        >
                          {(i.choices ?? []).map((c) => (
                            <option key={c} value={c}>
                              {c}
                            </option>
                          ))}
                        </select>
                      ) : (
                        <input
                          type={i.kind === "secret" ? "password" : "text"}
                          value={value(i.key, i.default)}
                          onChange={(e) => set(e.target.value)}
                          placeholder={i.optional ? "optional" : ""}
                          spellCheck={false}
                          autoComplete={
                            i.kind === "secret" ? "new-password" : "off"
                          }
                          aria-invalid={!!error}
                          className={`${input} ${invalid(error)}`}
                        />
                      )}
                    </Field>
                  );
                })}
              </Fields>
            </div>
            <div className="mt-4 text-xs text-mut">Creates</div>
            <ul className="mt-1 font-mono text-xs leading-[1.8] text-sec">
              {(t.services ?? []).map((s, i) => (
                <li key={s.name} className="flex gap-2">
                  <span className="text-ok">+</span>
                  <span className="flex-none whitespace-nowrap text-fg">
                    {names[i] || "<name>"}
                  </span>
                  <span className="min-w-0 text-faint">
                    {[
                      s.template
                        ? `${s.template} template`
                        : s.source
                          ? `builds ${s.source}`
                          : shortImage(s.image ?? ""),
                      s.port && `port ${s.port}`,
                      memText(s.memory_mb),
                      ...(s.volumes ?? []).map((p) => `volume ${p}`),
                      s.main &&
                        t.domain &&
                        (domain.trim() ||
                          (generates ? "generated domain" : "no domain yet")),
                      s.template && "daily backup",
                      (s.generated ?? []).length > 0 &&
                        `${(s.generated ?? []).join(", ")} generated`,
                    ]
                      .filter(Boolean)
                      .join(" · ")}
                  </span>
                </li>
              ))}
            </ul>
            <p className="mt-1 text-xs text-faint">
              {memText(t.memory_mb)} of memory in all
            </p>
            {t.notes && <p className="mt-3 text-xs text-mut">{t.notes}</p>}
            {t.org && isAdmin && (
              <p className="mt-3 flex items-center gap-2 text-xs text-mut">
                <button
                  type="button"
                  className="btn sm"
                  title={`dock template remove ${t.name}`}
                  disabled={remove.isPending}
                  onClick={() => remove.mutate(t.name)}
                >
                  Remove template
                </button>
                Services made from it stay.
              </p>
            )}
          </div>
        )}
      </div>
      <Footer
        submit={
          creating.isPending
            ? "Creating…"
            : t && t.services.length > 1
              ? `Create ${t.services.length} services`
              : "Create service"
        }
        pending={creating.isPending}
        problem={v.problem(need, blocked)}
        error={creating.error}
        cli={cli}
        onClose={onClose}
      />
    </form>
  );
}

const orgGroup = "this organization";

const label = (category: string) =>
  ({ ai: "AI", crm: "CRM" })[category] ??
  category.charAt(0).toUpperCase() + category.slice(1);

const group = (t: AppTemplate) => (t.org ? orgGroup : t.category);

const rank = (t: AppTemplate) => {
  if (t.org) return -1;
  const i = order.indexOf(t.category);
  return i < 0 ? order.length : i;
};
