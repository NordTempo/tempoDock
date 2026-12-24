import { type ReactNode, useState } from "react";
import { isDatabase, listenPort, useEnvironment } from "../../data/queries";
import type { DomainPath, EnvRef } from "../../data/types";
import { useMountEffect } from "../../ui/hooks";
import { Act, Button, ErrorText } from "../../ui/kit";
import { invalid, useValidation } from "../create/form";
import { useSetPath } from "./pathActions";
import { normalizePath, pathAbove } from "./paths";

/**
 * Adds a path to a domain, or changes one (`path`): which service gets it
 * and whether that sees the path itself. `to` keeps the service as it is,
 * for the page of the one that gets it. A path that goes to another
 * service is moved, which the button says.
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
  env: EnvRef;
  hostname: string;
  /** The service the domain belongs to. */
  owner: string;
  paths: readonly DomainPath[];
  path?: DomainPath;
  to?: string;
  onDone: (saved?: DomainPath) => void;
}) {
  const save = useSetPath();
  const { services } = useEnvironment(env);
  const [typed, setTyped] = useState(changing?.path ?? "");
  const [picked, setPicked] = useState(changing?.service ?? "");
  const [stripped, setStripped] = useState<boolean>();
  const v = useValidation();
  useMountEffect(() =>
    v.form.current?.querySelector<HTMLElement>("input, select")?.focus(),
  );

  const path = normalizePath(typed);
  const taken = paths.find((p) => p.path === path);
  const strip = stripped ?? taken?.strip_prefix ?? false;
  const choices = services.filter(
    ({ service: s }) =>
      s.staged !== "create" &&
      !isDatabase(s) &&
      (s.name !== owner || pathAbove(path, paths)),
  );
  const service =
    to ?? (choices.some((c) => c.service.name === picked) ? picked : "");
  const moves = !!taken && !!service && taken.service !== service;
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
        if (!v.check(!!path && !!service)) return;
        save.mutate(
          {
            ref: { ...env, service },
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
            value={service}
            onChange={(e) => setPicked(e.target.value)}
            className={`field ${invalid(serviceError)}`}
          >
            <option value="" disabled>
              choose a service…
            </option>
            {choices.map(({ service: s }) => (
              <option key={s.name} value={s.name}>
                {s.name} :{listenPort(s)}
              </option>
            ))}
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
      {moves && <Moving path={path} from={taken.service} to={service} />}
      <div className="flex flex-wrap items-center gap-2">
        <Act
          small
          primary
          type="submit"
          cli={pathCli({ env, hostname, path, service, strip, moves })}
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

/** The `dock domain add` command that sends a path to a service. */
export const pathCli = ({
  env,
  hostname,
  path,
  service,
  strip,
  moves,
}: {
  env: EnvRef;
  hostname: string;
  path: string;
  service: string;
  strip: boolean;
  moves: boolean;
}) =>
  `dock domain add ${hostname}${path || "/<path>"}${strip ? " --strip-prefix" : ""}${moves ? " --move" : ""} -s ${service || "<service>"} -e ${env.environment}`;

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
