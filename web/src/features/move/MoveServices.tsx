import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { api, body } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/mutations";
import {
  envPath,
  isDatabase,
  keys,
  queries,
  useEnvironment,
  useProjects,
} from "../../data/queries";
import type { EnvRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { Dialog } from "../../ui/Dialog";
import { plural } from "../../ui/format";
import { Icon, type IconName } from "../../ui/icons";
import { Button, ErrorText } from "../../ui/kit";
import {
  Footer,
  input,
  invalid,
  nameProblem,
  useValidation,
} from "../create/form";
import { kindIcon } from "../overview/ServiceRow";
import { list, moveCli, moveLabel, newNames, placesFor, takenIn } from "./form";

type Request = components["schemas"]["MoveServicesRequest"];
type Plan = components["schemas"]["MoveServicesResult"];

const move = (env: EnvRef, request: Request) =>
  body(
    api.POST(
      "/api/v1/projects/{project}/environments/{environment}/service-move",
      { params: { path: envPath(env) }, body: request },
    ),
  );

/**
 * Moves services to another project: where to, which ones and their names
 * there, and what that does from a dry run. `services` are picked at first
 * (all of them without it), `to` is the project, `environment` the one in it
 * and `names` what they are called there. The project page then shows how
 * far it is.
 */
export function MoveServices({
  env,
  services: first,
  to: firstTo,
  environment: firstEnvironment,
  names: firstNames = {},
  onClose,
}: {
  env: EnvRef;
  services?: readonly string[];
  to?: string;
  environment?: string;
  names?: Readonly<Record<string, string>>;
  onClose: () => void;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const from = useEnvironment(env);
  const { environment, services } = from;
  const all = services.map((s) => s.service.name);
  const projects = useProjects().filter(
    (p) => p.kind === "project" && p.name !== env.project,
  );
  const [project, setProject] = useState(firstTo ?? "");
  const [chosen, setChosen] = useState(firstEnvironment);
  const [picked, setPicked] = useState<readonly string[]>(first ?? all);
  const [typed, setTyped] = useState(firstNames);
  // The names the plan was asked with: those typed, once the field is left.
  const [asked, setAsked] = useState(firstNames);

  const target = useQuery({ ...queries.overview(project), enabled: !!project });
  const { places, there } = placesFor(
    target.data?.environments ?? [],
    from,
    chosen,
  );
  const to = there?.environment.name ?? "";
  const taken = takenIn(there);
  const going = all.filter((name) => picked.includes(name));
  const names = newNames(going, taken, env.project, typed);
  const askedNames = newNames(going, taken, env.project, asked);
  const v = useValidation();
  const problemOf = (name: string) =>
    nameProblem("service", names[name] ?? "", [
      ...taken,
      ...going.filter((o) => o !== name).map((o) => names[o] ?? ""),
    ]) ?? v.required(!names[name], "Enter a name.");
  const wrong = going.some((name) => problemOf(name) || !names[name]);
  const request = (names: Record<string, string>): Request => ({
    project,
    environment: to,
    services: going.map((service) => ({ service, name: names[service] })),
  });
  const selection = JSON.stringify(request(askedNames));
  const plan = useQuery({
    queryKey: [...keys.env(env), "service-move-plan", selection],
    queryFn: async () => ({
      ...(await move(env, { ...request(askedNames), dry_run: true })),
      selection,
    }),
    enabled: !!to && going.length > 0 && !wrong,
    placeholderData: keepPreviousData,
    retry: false,
    staleTime: 0,
    gcTime: 0,
  });
  const breaks = plan.data?.breaks ?? [];
  const blocks = plan.data?.blocks ?? [];
  const run = useAction(
    () =>
      move(env, {
        ...request(names),
        break: breaks.map(({ service, uses }) => ({ service, uses })),
      }),
    () => [keys.overview(env.project), keys.overview(project), ["audit"]],
  );
  const cli = moveCli(
    env,
    { project, environment: to },
    Object.fromEntries(
      going.map((n) => [n, problemOf(n) ? undefined : names[n] || undefined]),
    ),
    breaks.length > 0,
  );
  const typing = selection !== JSON.stringify(request(names));
  const iconOf = (name: string): IconName => {
    const s = services.find((s) => s.service.name === name);
    if (s && isDatabase(s.service)) return kindIcon.data;
    return s?.domains.length ? kindIcon.site : kindIcon.worker;
  };
  const pick = (name: string, on: boolean) => {
    run.reset();
    setPicked(on ? [...picked, name] : picked.filter((p) => p !== name));
  };

  return (
    <Dialog title="Move services" wide onClose={onClose}>
      <form
        ref={v.form}
        aria-label="Move services"
        onSubmit={(event) => {
          event.preventDefault();
          if (run.isPending || !v.check(!!to && going.length > 0 && !wrong))
            return;
          run.mutate(undefined, {
            onSuccess: () => {
              onClose();
              navigate({
                to: "/$org/$project/$environment",
                params: { org, ...env },
              });
            },
          });
        }}
      >
        <div className="flex flex-wrap items-center gap-2.5">
          <span className="text-mut">To</span>
          <select
            aria-label="Project"
            data-autofocus={!project || undefined}
            aria-invalid={v.tried && !project}
            value={project}
            onChange={(e) => {
              run.reset();
              setProject(e.target.value);
              setChosen(undefined);
            }}
            className="field py-[5px]"
          >
            <option value="" disabled>
              choose a project
            </option>
            {projects.map((p) => (
              <option key={p.id}>{p.name}</option>
            ))}
          </select>
          {places.length > 0 && (
            <select
              aria-label="Environment"
              value={to}
              onChange={(e) => {
                run.reset();
                setChosen(e.target.value);
              }}
              className="field py-[5px]"
            >
              {places.map((e) => (
                <option key={e.environment.id}>{e.environment.name}</option>
              ))}
            </select>
          )}
          {target.data && places.length === 0 && (
            <span className="text-mut">
              {project} has no{" "}
              {environment.kind === "production"
                ? "production environment"
                : "environment that isn't production"}
              .
            </span>
          )}
          <ErrorText error={target.error} />
        </div>
        <ul className="mt-4 border-b border-line">
          {all.map((name) => (
            <ServiceLine
              key={name}
              name={name}
              icon={iconOf(name)}
              picked={picked.includes(name)}
              onPick={(on) => pick(name, on)}
              newName={names[name]}
              taken={taken.includes(name)}
              problem={picked.includes(name) ? problemOf(name) : undefined}
              onType={(value) => {
                run.reset();
                setTyped({ ...typed, [name]: value });
              }}
              onLeave={() => setAsked(typed)}
              disabled={run.isPending || !to}
            />
          ))}
        </ul>
        <div className="mt-3 min-h-20" aria-busy={plan.isFetching}>
          {!to ||
          going.length === 0 ||
          (wrong && !plan.data) ? null : plan.data ? (
            <Effects
              plan={plan.data}
              from={env.project}
              to={project}
              onAdd={(name) => pick(name, true)}
            />
          ) : plan.error ? (
            <ErrorText error={plan.error} />
          ) : (
            <p className="text-mut">Finding what uses them.</p>
          )}
        </div>
        <Footer
          submit={run.isPending ? "Moving" : moveLabel(going.length, breaks)}
          caution={breaks.length > 0}
          pending={run.isPending}
          disabled={
            !!to &&
            going.length > 0 &&
            !wrong &&
            (plan.data?.selection !== JSON.stringify(request(names)) ||
              blocks.length > 0)
          }
          reason={
            typing
              ? "Leave the name to see what it does."
              : plan.error || (blocks.length > 0 && !plan.isFetching)
                ? "They can't move yet."
                : "Finding what uses them."
          }
          problem={v.problem(
            [
              !project && "a project",
              !!target.data &&
                !to &&
                (environment.kind === "production"
                  ? "a production environment there"
                  : "an environment there"),
              going.length === 0 && "a service",
            ],
            wrong,
          )}
          error={run.error}
          cli={[cli]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}

/** A service that can move, and its name there. */
function ServiceLine({
  name,
  icon,
  picked,
  onPick,
  newName,
  taken,
  problem,
  onType,
  onLeave,
  disabled,
}: {
  name: string;
  icon: IconName;
  picked: boolean;
  onPick: (on: boolean) => void;
  newName: string | undefined;
  taken: boolean;
  problem: string | undefined;
  onType: (value: string) => void;
  onLeave: () => void;
  disabled: boolean;
}) {
  return (
    <li className="grid min-h-[40px] grid-cols-[minmax(0,1fr)_minmax(0,1fr)] items-center gap-x-3 border-t border-line py-1 sm:grid-cols-[minmax(0,1fr)_170px_110px]">
      <label className="flex min-h-[28px] min-w-0 items-center gap-2.5">
        <input
          type="checkbox"
          checked={picked}
          onChange={(e) => onPick(e.target.checked)}
        />
        <Icon name={icon} size={15} />
        <span className="truncate font-semibold">{name}</span>
        {picked && (
          <span aria-hidden className="ml-auto text-mut">
            →
          </span>
        )}
      </label>
      {picked && (
        <>
          <input
            aria-label={`Name of ${name} there`}
            value={newName}
            onChange={(e) => onType(e.target.value)}
            onBlur={onLeave}
            onKeyDown={(e) => e.key === "Enter" && onLeave()}
            spellCheck={false}
            autoComplete="off"
            aria-invalid={!!problem}
            className={`${input} ${invalid(problem)}`}
            disabled={disabled}
          />
          {taken && !problem && (
            <span className="text-xs text-mut max-sm:hidden">
              {name} is taken
            </span>
          )}
          {problem && (
            <span
              role="alert"
              className="col-span-full py-1 text-right text-xs text-fail"
            >
              {problem}
            </span>
          )}
        </>
      )}
    </li>
  );
}

const mono = (keys: readonly string[] | null | undefined) => (
  <span className="font-mono text-ctl text-mut">{keys?.join(", ")}</span>
);

/** The breaks of each service that one service taken along would mend. */
function together(breaks: NonNullable<Plan["breaks"]>) {
  const lines = new Map<
    string,
    Record<"uses" | "variables" | "namesakes", string[]> &
      Record<"service" | "along", string>
  >();
  for (const { service, along = "", uses, variables, namesake } of breaks) {
    const key = `${service} ${along}`;
    const line = lines.get(key) ?? {
      service,
      along,
      uses: [],
      variables: [],
      namesakes: [],
    };
    line.uses.push(uses);
    line.variables.push(...(variables ?? []));
    if (namesake) line.namesakes.push(uses);
    lines.set(key, line);
  }
  return [...lines.values()];
}

/** What a move does besides moving, a line each: what goes wrong first. */
function Effects({
  plan,
  from,
  to,
  onAdd,
}: {
  plan: Plan;
  from: string;
  to: string;
  onAdd: (service: string) => void;
}) {
  const how = (h: string) =>
    (plan.services ?? []).filter((s) => s.how === h).map((s) => s.service);
  const stops = how("stops");
  const waits = how("waits");
  const moves = (service: string) =>
    plan.services?.some((s) => s.service === service);
  const { copies, gains, lose_sight, tokens, previews, paths } = plan;
  return (
    <ul className="flex flex-col gap-1">
      {plan.blocks?.map((b) => (
        <Line key={b.message} warn>
          {b.message}
        </Line>
      ))}
      {together(plan.breaks ?? []).map((b) => (
        <Line
          key={`${b.service} ${b.along}`}
          warn
          end={
            b.along && (
              <Button small onClick={() => onAdd(b.along)}>
                Move {b.along} too
              </Button>
            )
          }
        >
          {b.service === "shared" ? (
            <>
              Shared variables of {from} use <b>{list(b.uses)}</b>
            </>
          ) : moves(b.service) ? (
            <>
              <b>{b.service}</b> uses {list(b.uses)}, which stays
            </>
          ) : (
            <>
              <b>{b.service}</b> stays and uses {list(b.uses)}
            </>
          )}{" "}
          {mono(b.variables)}
          {b.namesakes.length > 0 &&
            `, and would reach the ${list(b.namesakes)} of ${to}`}
        </Line>
      ))}
      {tokens?.map((t) => (
        <Line key={t} warn end={<Mut>needs a new token</Mut>}>
          <b>{t}</b> only reaches {from}
        </Line>
      ))}
      {!!lose_sight?.length && (
        <Line warn end={<Mut>no access to {to}</Mut>}>
          <b>{list(lose_sight)}</b> won't see them
        </Line>
      )}
      {plan.compose_file && (
        <Line warn>
          Take them out of {mono([plan.compose_file])}, or its next sync makes
          them again in {from}
        </Line>
      )}
      {stops.length > 0 && (
        <Line>
          {list(stops)} {stops.length > 1 ? "stop" : "stops"} for a few seconds
          to restart.
          {waits.length > 0 && ` Requests to ${list(waits)} wait.`}
        </Line>
      )}
      {!!copies?.length && (
        <Line>
          They keep the shared {mono(copies)} of {from} as their own
        </Line>
      )}
      {!!gains?.length && (
        <Line>
          They get the shared {mono(gains)} of {to}
        </Line>
      )}
      {!!paths?.length && (
        <Line>
          {mono(paths)} {paths.length > 1 ? "keep" : "keeps"} working, and{" "}
          {paths.length > 1 ? "keep" : "keeps"} both projects on this server
        </Line>
      )}
      {previews > 0 && (
        <Line>
          {plural(previews, "open preview")}{" "}
          {previews > 1
            ? "close. The next push opens them"
            : "closes. The next push opens it"}{" "}
          in {to}
        </Line>
      )}
    </ul>
  );
}

const Mut = ({ children }: { children: ReactNode }) => (
  <span className="text-xs text-mut">{children}</span>
);

function Line({
  warn,
  end,
  children,
}: {
  warn?: boolean;
  end?: ReactNode;
  children: ReactNode;
}) {
  return (
    <li className="grid min-h-[26px] grid-cols-[14px_minmax(0,1fr)] items-center gap-x-2.5 sm:grid-cols-[14px_minmax(0,1fr)_auto]">
      <span aria-hidden className="text-warn-text">
        {warn && "▲"}
      </span>
      <span className="[&_b]:font-semibold">{children}</span>
      {end && <span className="max-sm:col-start-2">{end}</span>}
    </li>
  );
}
