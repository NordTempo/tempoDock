import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { useCloneEnvironment } from "../../data/mutations";
import {
  queries,
  useIsOperator,
  useProjectOverview,
  useServersIfOperator,
  useSession,
} from "../../data/queries";
import type { Clone, EnvironmentKind, Server } from "../../data/types";
import { useOrg } from "../../shell/location";
import { bytes, plural } from "../../ui/format";
import { Button, Check } from "../../ui/kit";
import { kindLabel } from "../../ui/status";
import {
  autofocus,
  Choice,
  Field,
  Fields,
  Footer,
  Group,
  input,
  invalid,
  nameProblem,
  toName,
  useValidation,
} from "./form";
import { useCreateEnvironment } from "./mutations";

const kindOf = (name: string): EnvironmentKind =>
  name === "production" ? "production" : "non_production";

const kinds = [
  ["non_production", kindLabel.non_production],
  ["production", kindLabel.production],
] as const;

/**
 * `dock environment create` and `dock environment clone` side by side:
 * a name, a kind, and whether it starts empty or as a copy of another
 * environment (ADR 0022). Into the other kind, a clone leaves literal
 * values behind unless an admin ticks "copy values". Operators may pick
 * the server instead of automatic placement.
 */
export function NewEnvironment({
  project,
  cloneFrom,
  onClose,
}: {
  project: string;
  /** Start as a clone of this environment. */
  cloneFrom?: string;
  onClose: () => void;
}) {
  const org = useOrg();
  const environments = useProjectOverview(project).environments.map(
    (e) => e.environment,
  );
  const isAdmin = useSession()?.scope === "admin";
  const create = useCreateEnvironment();
  const clone = useCloneEnvironment();
  const navigate = useNavigate();
  const [name, setName] = useState("");
  const [kind, setKind] = useState<EnvironmentKind | null>(null);
  const [start, setStart] = useState<"empty" | "clone">(
    cloneFrom ? "clone" : "empty",
  );
  const [from, setFrom] = useState(
    cloneFrom ?? environments[0]?.name ?? "production",
  );
  const [deploy, setDeploy] = useState(false);
  const [copyValues, setCopyValues] = useState(false);
  const [server, setServer] = useState("");

  const effective = kind ?? kindOf(name);
  const placement = usePlacement(project, effective);
  const source = environments.find((e) => e.name === from);
  const cloning = start === "clone" && !!source;
  const cross = cloning && source.kind !== effective;
  const v = useValidation();
  const problem = nameProblem(
    "environment",
    name,
    environments.map((e) => e.name),
  );
  const nameError = problem ?? v.required(!name, "Enter a name, like staging.");

  if (clone.data) {
    return <Cloned project={project} result={clone.data} onClose={onClose} />;
  }

  const kindFlag =
    effective === kindOf(name) ? "" : ` --kind ${kindLabel[effective]}`;
  const serverFlag = server ? ` --server ${server}` : "";
  const cli = cloning
    ? `dock environment clone ${from} ${name || "<name>"}${kindFlag}${serverFlag}${deploy ? " --deploy" : ""}${cross && copyValues ? " --copy-values" : ""} -p ${project}`
    : `dock environment create ${name || "<name>"}${kindFlag}${serverFlag} -p ${project}`;
  const pending = create.isPending || clone.isPending;

  return (
    <form
      ref={v.form}
      aria-label="New environment"
      onSubmit={(e) => {
        e.preventDefault();
        if (!v.check(!!name && !problem)) return;
        if (cloning) {
          clone.mutate({
            env: { project, environment: from },
            name,
            kind: effective,
            server: server || undefined,
            deploy,
            copy_values: isAdmin && cross && copyValues,
          });
          return;
        }
        create.mutate(
          { project, name, kind: effective, server: server || undefined },
          {
            onSuccess: async () => {
              await navigate({
                to: "/$org/$project",
                params: { org, project },
              });
              onClose();
            },
          },
        );
      }}
    >
      <Fields>
        <Field label="Name" error={nameError}>
          <input
            ref={autofocus}
            value={name}
            onChange={(e) => setName(toName(e.target.value))}
            placeholder="staging"
            spellCheck={false}
            autoComplete="off"
            aria-invalid={!!nameError}
            className={`${input} ${invalid(nameError)}`}
          />
        </Field>
        <Group label="Kind">
          <Choice
            label="Kind"
            name="kind"
            value={effective}
            options={kinds}
            onChange={setKind}
          />
          <span className="text-xs text-mut">can't change later</span>
        </Group>
        {placement.servers.length > 0 && (
          <Group label="Server">
            <select
              aria-label="Server"
              value={server}
              onChange={(e) => setServer(e.target.value)}
              className="field py-[5px] font-mono"
            >
              <option value="">automatic</option>
              {placement.servers.map((s) => {
                const why = placement.unfit(s);
                return (
                  <option key={s.id} value={s.name} disabled={!!why}>
                    {[s.name, why || free(s)].filter(Boolean).join(" · ")}
                  </option>
                );
              })}
            </select>
          </Group>
        )}
        {environments.length > 0 && (
          <Group label="Start">
            <Choice
              label="Start"
              name="start"
              value={start}
              options={[
                ["empty", "Empty"],
                ["clone", "A copy of"],
              ]}
              onChange={setStart}
            />
            {start === "clone" && (
              <select
                aria-label="Environment to clone"
                value={from}
                onChange={(e) => setFrom(e.target.value)}
                className="font-mono"
              >
                {environments.map((e) => (
                  <option key={e.id} value={e.name}>
                    {e.name}
                  </option>
                ))}
              </select>
            )}
          </Group>
        )}
        {cloning && (
          <Group label="">
            <Check
              label="Deploy the same images now"
              checked={deploy}
              onChange={setDeploy}
            />
            {isAdmin && cross && (
              <Check
                label={`Copy values from ${kindLabel[source.kind]}`}
                title="Literal values, such as secrets and external database URLs, stay behind when a clone changes kind unless this is ticked"
                checked={copyValues}
                onChange={setCopyValues}
              />
            )}
          </Group>
        )}
        <span className="col-start-2 text-xs text-mut">
          {cloning
            ? "Services, settings, variables and new empty volumes. No domains, releases or backups."
            : "No services yet."}{" "}
          {placement.servers.length === 0
            ? cloning
              ? ""
              : "Placed on a server automatically."
            : placement.where(server, name, kindLabel[effective])}
        </span>
      </Fields>
      <Footer
        submit={cloning ? `Clone ${from}` : "Create environment"}
        pending={pending}
        problem={v.problem([!name && "a name"], !!problem)}
        error={create.error ?? clone.error}
        cli={[cli]}
        onClose={onClose}
      />
    </form>
  );
}

const free = ({ usage: u }: Server) =>
  u && `${bytes(u.memory_total_bytes - u.memory_used_bytes)} free`;

/**
 * Where a new environment of kind goes, for operators (the only ones who
 * see servers; for everyone else, and until the project's placements are
 * read, `servers` is empty): the servers to pick from, why one can't take
 * it (placement's rules, except that the project's own server for the kind
 * always can), and what a pick means. A pick that stops fitting stays
 * picked, and says why, so the API refuses it rather than placing
 * elsewhere.
 */
function usePlacement(project: string, kind: EnvironmentKind) {
  const operator = useIsOperator();
  const environments = useProjectOverview(project).environments.map(
    (e) => e.environment,
  );
  const listed = useServersIfOperator().filter((s) => s.status !== "revoked");
  const placements = useQuery({
    ...queries.placements(project),
    enabled: operator,
  }).data;
  const servers = placements ? listed : [];
  const placed = placements?.find((p) => p.kind === kind)?.server;
  const unfit = (s: Server) => {
    if (s.name === placed) return "";
    if (s.status !== "online") return s.status;
    const accepts =
      kind === "production" ? s.accepts_production : s.accepts_non_production;
    if (!accepts) return `no ${kindLabel[kind]}`;
    return s.disabled_for_placement ? "disabled for placement" : "";
  };
  const there = environments
    .filter((e) => e.kind === kind && e.server === placed)
    .map((e) => e.name);
  return {
    servers,
    unfit,
    where: (server: string, name: string, kindWords: string) => {
      const chosen = servers.find((s) => s.name === server);
      const why = chosen && unfit(chosen);
      if (why) return `${server} can't take it now: ${why}.`;
      if (!placed)
        return server
          ? `Later ${kindWords} environments follow it there.`
          : "Placed on a server automatically.";
      if (!server)
        return there.length > 0
          ? `Goes to ${placed}, with ${there.join(", ")}.`
          : `Goes to ${placed}.`;
      if (server === placed) return "";
      return `Only ${name || "it"} goes to ${server}; later ${kindWords} environments still go to ${placed}.`;
    },
  };
}

const names = (vs: Clone["skipped"]) =>
  (vs ?? []).map((v) => `${v.service || "shared"}.${v.key}`).join(", ");

function Cloned({
  project,
  result,
  onClose,
}: {
  project: string;
  result: Clone;
  onClose: () => void;
}) {
  const org = useOrg();
  const e = result.environment;
  const skipped = names(result.skipped);
  const copied = names(result.copied_across_kinds);
  const deployed = result.deploy?.copied?.length ?? 0;
  return (
    <div className="flex flex-col gap-2">
      <p>
        Cloned {result.from} into{" "}
        <Link
          to="/$org/$project/settings/variables/$environment"
          params={{ org, project, environment: e.name }}
          className="font-mono"
          onClick={onClose}
        >
          {e.name}
        </Link>{" "}
        on {e.server}: {plural(result.services?.length ?? 0, "service")},{" "}
        {plural(result.variables, "variable")},{" "}
        {plural(result.volumes, "new volume")}.{" "}
        {result.deploy_error
          ? `Nothing deployed: ${result.deploy_error}`
          : result.deploy
            ? `Deploying ${plural(deployed, "service")}.`
            : "Nothing deployed."}
      </p>
      {copied && (
        <p className="text-warn">
          Values copied from {kindLabel[result.source_kind]} {result.from}:{" "}
          <span className="font-mono">{copied}</span>
        </p>
      )}
      {skipped && (
        <p className="text-warn">
          Values not copied: <span className="font-mono">{skipped}</span>. Set
          them before deploying.
        </p>
      )}
      {(result.deploy?.skipped?.length ?? 0) > 0 && (
        <p className="text-warn">
          Not deployed:{" "}
          {result.deploy?.skipped?.map((s, i) => (
            <span key={s.service}>
              {i > 0 && "; "}
              <span className="font-mono">{s.service}</span> ({s.message})
            </span>
          ))}
        </p>
      )}
      {(result.generated?.length ?? 0) > 0 && (
        <p className="text-mut">
          New values:{" "}
          <span className="font-mono">{names(result.generated)}</span>
        </p>
      )}
      <p className="text-mut">
        Not copied: {(result.not_copied ?? []).join(", ")}.
      </p>
      <div className="mt-2">
        <Button primary ref={autofocus} onClick={onClose}>
          Done
        </Button>
      </div>
    </div>
  );
}
