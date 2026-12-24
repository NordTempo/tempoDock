import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { useCloneEnvironment } from "../../data/mutations";
import {
  queries,
  useIsOperator,
  useOrgAdmin,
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
  chosenServers,
  type OrgEnvironment,
  useOrgEnvironments,
} from "./environments";
import { autofocus, Choice, Field, Fields, Footer, Group } from "./form";
import { useCreateEnvironment } from "./mutations";

/**
 * `dock environment create` and `dock environment clone` side by side:
 * one of the organization's environments the project doesn't have, and
 * whether it starts empty or as a copy of another environment (ADR 0022).
 * Between production and the others, a clone leaves literal values behind
 * unless an admin ticks "copy values". Operators may pick the server
 * instead of the ones the organization chose.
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
  const orgAdmin = useOrgAdmin();
  const create = useCreateEnvironment();
  const clone = useCloneEnvironment();
  const making =
    (create.isPending || create.isSuccess ? create.variables.name : "") ||
    (clone.isPending ? clone.variables.name : "");
  const free = useOrgEnvironments().filter(
    (e) =>
      e.name === making || !environments.some((has) => has.name === e.name),
  );
  const navigate = useNavigate();
  const [picked, setPicked] = useState("");
  const choice = free.find((e) => e.name === (making || picked)) ?? free[0];
  const name = choice?.name ?? "";
  const kind = choice?.kind ?? "non_production";
  const [start, setStart] = useState<"empty" | "clone">(
    cloneFrom ? "clone" : "empty",
  );
  const [from, setFrom] = useState(
    cloneFrom ?? environments[0]?.name ?? "production",
  );
  const [deploy, setDeploy] = useState(false);
  const [copyValues, setCopyValues] = useState(false);
  const [server, setServer] = useState("");

  const placement = usePlacement(project, kind);
  const source = environments.find((e) => e.name === from);
  const cloning = start === "clone" && !!source;
  const cross = cloning && source.kind !== kind;

  if (clone.data) {
    return <Cloned project={project} result={clone.data} onClose={onClose} />;
  }

  if (!choice) {
    return (
      <p>
        {project} has every environment of this organization.{" "}
        {orgAdmin ? (
          <Link
            to="/$org/settings/environments"
            params={{ org }}
            className="lnk"
            onClick={onClose}
          >
            Add one to the organization
          </Link>
        ) : (
          "Its admins can add more."
        )}
      </p>
    );
  }

  const serverFlag = server ? ` --server ${server}` : "";
  const cli = cloning
    ? `dock environment clone ${from} ${name}${serverFlag}${deploy ? " --deploy" : ""}${cross && copyValues ? " --copy-values" : ""} -p ${project}`
    : `dock environment create ${name}${serverFlag} -p ${project}`;
  const pending = create.isPending || clone.isPending;

  return (
    <form
      aria-label="New environment"
      onSubmit={(e) => {
        e.preventDefault();
        if (cloning) {
          clone.mutate({
            env: { project, environment: from },
            name,
            server: server || undefined,
            deploy,
            copy_values: isAdmin && cross && copyValues,
          });
          return;
        }
        create.mutate(
          { project, name, server: server || undefined },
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
        <Field label="Environment">
          <select
            ref={autofocus}
            value={name}
            onChange={(e) => setPicked(e.target.value)}
            className="field py-[5px] font-mono"
          >
            {free.map((e) => (
              <option key={e.name}>{e.name}</option>
            ))}
          </select>
        </Field>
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
                    {[s.name, why || freeMemory(s)].filter(Boolean).join(" · ")}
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
            : placement.where(server, choice)}
        </span>
      </Fields>
      <Footer
        submit={cloning ? `Clone ${from}` : "Create environment"}
        pending={pending}
        error={create.error ?? clone.error}
        cli={[cli]}
        onClose={onClose}
      />
    </form>
  );
}

const freeMemory = ({ usage: u }: Server) =>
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
  const own = placements?.find((p) => p.kind === kind);
  const placed = own?.server;
  const pinned = own?.pinned;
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
    where: (server: string, environment: OrgEnvironment) => {
      const named = chosenServers(environment, " or ");
      const kindWords = kindLabel[kind];
      const chosen = servers.find((s) => s.name === server);
      const why = chosen && unfit(chosen);
      if (why) return `${server} can't take it now: ${why}.`;
      if (
        !server &&
        !pinned &&
        !environment.any_server &&
        environment.servers?.length === 0
      )
        return `${environment.name} has no server in this organization.`;
      if (named && !pinned) return server ? "" : `Goes to ${named}.`;
      if (!placed)
        return server
          ? `Later ${kindWords} environments follow it there.`
          : "Placed on a server automatically.";
      if (!server)
        return there.length > 0
          ? `Goes to ${placed}, with ${there.join(", ")}.`
          : `Goes to ${placed}.`;
      if (server === placed) return "";
      return `Only ${environment.name} goes to ${server}; later ${kindWords} environments still go to ${placed}.`;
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
      {(result.databases?.length ?? 0) > 0 && (
        <p className="text-mut">
          New, empty database in:{" "}
          <span className="font-mono">{result.databases?.join(", ")}</span>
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
