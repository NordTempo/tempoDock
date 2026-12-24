import { type ReactNode, useState } from "react";
import {
  canDeploy,
  isDatabase,
  listenPort,
  useEnvironment,
  useProjectTree,
  useSession,
} from "../../data/queries";
import type { DomainPath, EnvRef, ServiceRef } from "../../data/types";
import { useMountEffect } from "../../ui/hooks";
import { Act, Button, ErrorText } from "../../ui/kit";
import { invalid, useValidation } from "../create/form";
import { useSetPath } from "./pathActions";
import { goesTo, normalizePath, pathAbove, same, toName } from "./paths";

/**
 * Adds a path to a domain, or changes one (`path`): which service gets it
 * and whether that sees the path itself. That is a service of the domain's
 * environment, or of another project on the same server you can deploy to.
 * `to` keeps the service as it is, for the page of the one that gets it.
 * A path that goes to another service is moved, which the button says.
 */
export function PathForm({
  env,
  hostname,
  owner,
  paths,
  path: changing,
  to,
  onDone,
}: {
  /** The environment the domain is in. */
  env: EnvRef;
  hostname: string;
  /** The service the domain belongs to. */
  owner: string;
  paths: readonly DomainPath[];
  path?: DomainPath;
  to?: ServiceRef;
  onDone: (saved?: DomainPath) => void;
}) {
  const save = useSetPath();
  const here = useEnvironment(env);
  const tree = useProjectTree();
  const session = useSession();
  const [typed, setTyped] = useState(changing?.path ?? "");
  const [picked, setPicked] = useState(
    () => (changing && goesTo(changing, env)) || undefined,
  );
  const [stripped, setStripped] = useState<boolean>();
  const v = useValidation();
  useMountEffect(() =>
    v.form.current?.querySelector<HTMLElement>("input, select")?.focus(),
  );

  const path = normalizePath(typed);
  const taken = paths.find((p) => p.path === path);
  const strip = stripped ?? taken?.strip_prefix ?? false;
  const own = here.services.filter(
    ({ service: s }) => s.name !== owner || pathAbove(path, paths),
  );
  const others = tree
    .filter((p) => p.project.name !== env.project)
    .flatMap((p) => p.environments)
    .filter(
      ({ environment: e }) =>
        e.server === here.environment.server &&
        canDeploy(session, { project: e.project, environment: e.name }),
    );
  const groups = [
    { label: "", services: own },
    ...others.map(({ environment: e, services }) => ({
      label: `${e.project} / ${e.name}`,
      services,
    })),
  ]
    .map((g) => ({
      label: g.label,
      choices: g.services
        .filter(({ service: s }) => s.staged !== "create" && !isDatabase(s))
        .map(({ service: s }) => ({
          ref: {
            project: s.project,
            environment: s.environment,
            service: s.name,
          },
          port: listenPort(s),
        })),
    }))
    .filter((g) => g.choices.length > 0);
  const choices = groups.flatMap((g) => g.choices);
  const target = to ?? choices.find((c) => same(c.ref, picked))?.ref;
  const service = target?.service ?? "";
  const moves = !!taken && !!target && !same(goesTo(taken, env), target);
  const pathError = v.required(!path, "Enter a path, like /api.");
  const serviceError = v.required(!service, "Choose a service.");
  return (
    <form
      ref={v.form}
      aria-label={
        changing
          ? `Change ${hostname}${changing.path}`
          : `Add a path to ${hostname}`
      }
      className="flex flex-col gap-2.5 py-1.5"
      onKeyDown={(e) => e.key === "Escape" && onDone()}
      onSubmit={(e) => {
        e.preventDefault();
        if (!v.check(!!path && !!target) || !target) return;
        save.mutate(
          {
            ref: target,
            domainProject: env.project,
            hostname,
            path,
            strip_prefix: strip,
            move: moves,
          },
          { onSuccess: ({ path: saved }) => onDone(saved) },
        );
      }}
    >
      {!to && (
        <div className="flex flex-wrap items-center gap-2">
          {!changing && (
            <input
              aria-label="Path"
              aria-invalid={!!pathError}
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              placeholder="/api"
              className={`field w-[180px] font-mono max-sm:w-full ${invalid(pathError)}`}
            />
          )}
          <span className="text-mut">
            {path || "It"} and everything under it goes to
          </span>
          <select
            aria-label="Goes to"
            aria-invalid={!!serviceError}
            value={target ? address(target) : ""}
            onChange={(e) =>
              setPicked(
                choices.find((c) => address(c.ref) === e.target.value)?.ref,
              )
            }
            className={`field ${invalid(serviceError)}`}
          >
            <option value="" disabled>
              choose a service…
            </option>
            {groups.map((g) => {
              const options = g.choices.map((c) => (
                <option key={c.ref.service} value={address(c.ref)}>
                  {c.ref.service}
                  {g.label && ` in ${c.ref.project}`} :{c.port}
                </option>
              ));
              return g.label ? (
                <optgroup key={g.label} label={g.label}>
                  {options}
                </optgroup>
              ) : (
                options
              );
            })}
          </select>
        </div>
      )}
      {(pathError || serviceError) && (
        <span role="alert" className="text-xs text-fail">
          {pathError ?? serviceError}
        </span>
      )}
      {path && service && (
        <StripPrefix
          hostname={hostname}
          path={path}
          service={service}
          checked={strip}
          onChange={setStripped}
        />
      )}
      {moves && <Moving path={path} from={toName(taken)} to={service} />}
      <div className="flex flex-wrap items-center gap-2">
        <Act
          small
          primary
          type="submit"
          cli={pathCli({
            to: target ?? { ...env, service: "<service>" },
            here: env.project,
            hostname,
            path,
            strip,
            moves,
          })}
          disabled={save.isPending}
        >
          {moves
            ? `Move ${path} to ${service}`
            : taken || changing
              ? "Save"
              : "Add path"}
        </Act>
        <Button small onClick={() => onDone()}>
          Cancel
        </Button>
        <ErrorText error={save.error} />
      </div>
    </form>
  );
}

const address = (s: ServiceRef) => `${s.project}/${s.environment}/${s.service}`;

/**
 * The `dock domain add` command that sends a path to a service, naming its
 * project when that isn't `here`.
 */
export const pathCli = ({
  to,
  here,
  hostname,
  path,
  strip,
  moves,
}: {
  to: ServiceRef;
  here: string;
  hostname: string;
  path: string;
  strip: boolean;
  moves: boolean;
}) =>
  `dock domain add ${hostname}${path || "/<path>"}${strip ? " --strip-prefix" : ""}${moves ? " --move" : ""} -s ${to.service} -e ${to.environment}${to.project === here ? "" : ` -p ${to.project}`}`;

/** Says what moving a path from one service to another does. */
export const Moving = ({
  path,
  from,
  to,
}: {
  path: string;
  from: string;
  to: string;
}): ReactNode => (
  <p className="text-warn">
    {path} already goes to {from}. Moving it sends its visitors to {to} from
    then on.
  </p>
);

/** Whether a service gets URLs without the path, with an example of both. */
export function StripPrefix({
  hostname,
  path,
  service,
  checked,
  onChange,
}: {
  hostname: string;
  path: string;
  service: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
}) {
  return (
    <div className="flex flex-col gap-1">
      <label className="flex items-center gap-1.5">
        <input
          type="checkbox"
          checked={checked}
          onChange={(e) => onChange(e.target.checked)}
        />
        <span className="break-words">
          Remove <span className="font-mono">{path}</span> before {service} sees
          it
        </span>
      </label>
      <span className="font-mono text-xs break-all text-mut">
        {hostname}
        {path}/start → {service} gets{" "}
        <span className="inline-block text-fg">
          {checked ? "" : path}/start
        </span>
      </span>
    </div>
  );
}
