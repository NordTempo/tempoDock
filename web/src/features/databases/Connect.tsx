import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { flushSync } from "react-dom";
import { useAction } from "../../data/action";
import { queries, useProjectTree } from "../../data/queries";
import type { EnvironmentView, EnvRef } from "../../data/types";
import { Dialog } from "../../ui/Dialog";
import {
  Choice,
  Field,
  Fields,
  Footer,
  Group,
  input,
  invalid,
  useValidation,
} from "../create/form";
import { openCreate } from "../create/open";
import { sharedDatabaseQuery, useConnectDatabase } from "./connections";
import { useDatabases } from "./data";
import {
  type ConnectDatabase,
  dataToShare,
  freeVariable,
  movable,
  movesData,
  type OrgDatabase,
  serviceToConnect,
  sharedFor,
  typeOf,
} from "./list";

const select = "h-[31px] w-full min-w-0";

/** Why an environment can't reach a database, as far as the caller may know. */
const elsewhere = (view: EnvironmentView, database: OrgDatabase) => {
  const { server } = view.environment;
  return server && database.server && server !== database.server
    ? `on ${server}`
    : undefined;
};

/** Connects a project, picked here, to a shared database. */
export function ConnectToDatabase({
  database,
  environment,
  onClose,
}: {
  database: string;
  environment: string;
  onClose: () => void;
}) {
  const databases = useDatabases();
  const tree = useProjectTree();
  const target = databases.find(
    (d) => d.shared && d.project === database && d.environment === environment,
  );
  const candidates = tree.flatMap((p) => {
    const views = p.environments.filter(
      (e) => target && sharedFor(databases, e.environment).includes(target),
    );
    return views.length > 0 ? [{ project: p.project.name, views }] : [];
  });
  const why = (views: readonly EnvironmentView[]) =>
    target && views.every((e) => elsewhere(e, target))
      ? views.map((e) => elsewhere(e, target))[0]
      : undefined;
  const free = candidates.filter((c) => !why(c.views));
  const first =
    free.find((c) => !target?.projects?.includes(c.project)) ??
    free[0] ??
    candidates[0];
  const [picked, setPicked] = useState<EnvRef>();
  const at = candidates.find((c) => c.project === picked?.project) ?? first;
  const view =
    at?.views.find((e) => e.environment.name === picked?.environment) ??
    at?.views.find((e) => e.environment.name === environment) ??
    at?.views[0];
  return (
    <Dialog title={`Connect a project to ${database}`} onClose={onClose}>
      {target && at && view ? (
        <ConnectForm
          database={target}
          to={view}
          onSubmit={setPicked}
          onClose={onClose}
          head={
            <Field label="Project">
              <select
                className={select}
                value={at.project}
                onChange={(e) =>
                  setPicked({ project: e.target.value, environment })
                }
              >
                {candidates.map((c) => {
                  const reason = why(c.views);
                  return (
                    <option
                      key={c.project}
                      value={c.project}
                      disabled={!!reason}
                    >
                      {reason ? `${c.project}, ${reason}` : c.project}
                    </option>
                  );
                })}
              </select>
            </Field>
          }
          more={
            at.views.length > 1 && (
              <Field label="Environment">
                <select
                  className={select}
                  value={view.environment.name}
                  onChange={(e) =>
                    setPicked({
                      project: at.project,
                      environment: e.target.value,
                    })
                  }
                >
                  {at.views.map(({ environment: { name } }) => (
                    <option key={name}>{name}</option>
                  ))}
                </select>
              </Field>
            )
          }
        />
      ) : (
        <p className="text-mut">
          No project has an environment that can use {database} in {environment}
          .
        </p>
      )}
    </Dialog>
  );
}

/**
 * Adds a database to a project's environment: one of its own, which opens
 * the templates, or a shared one it connects to.
 */
export function ConnectProject({
  to,
  onClose,
}: {
  to: EnvRef;
  onClose: () => void;
}) {
  const databases = useDatabases();
  const view = useProjectTree()
    .find((p) => p.project.name === to.project)
    ?.environments.find((e) => e.environment.name === to.environment);
  const options = view ? sharedFor(databases, view.environment) : [];
  const [picked, setPicked] = useState("");
  const database = options.find((d) => d.project === picked);
  const own = () =>
    openCreate({
      kind: "service",
      env: to,
      source: "template",
      template: "postgres",
    });
  const head = (
    <Field label="Where">
      <select
        className={select}
        value={picked}
        onChange={(e) => setPicked(e.target.value)}
      >
        <option value="">In {to.project}, a new service</option>
        {view &&
          options.map((d) => {
            const reason = elsewhere(view, d);
            return (
              <option key={d.project} value={d.project} disabled={!!reason}>
                {`${d.project}, shared ${typeOf(d)}${reason ? `, not ${reason}` : ""}`}
              </option>
            );
          })}
      </select>
    </Field>
  );
  return (
    <Dialog title={`Add a database to ${to.project}`} onClose={onClose}>
      {database && view ? (
        <ConnectForm
          database={database}
          to={view}
          head={head}
          onClose={onClose}
        />
      ) : (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            own();
          }}
        >
          <Fields>{head}</Fields>
          <Footer
            submit="Pick a type"
            pending={false}
            error={undefined}
            cli={[
              `dock service create db --template postgres -p ${to.project} -e ${to.environment}`,
            ]}
            onClose={onClose}
          />
        </form>
      )}
    </Dialog>
  );
}

type Edits = Partial<
  Record<"data" | "from" | "service" | "variable" | "limit", string>
> & { access?: ConnectDatabase["access"] };

const accesses = [
  ["read", "Read only"],
  ["write", "Read and write"],
] as const;

/**
 * `dock db connect`: which database to use, a new one, one that is there or
 * the project's own moved in, and Connect. The rest has a default under More settings, and the
 * line above the buttons says what happens.
 */
function ConnectForm({
  database: db,
  to: view,
  head,
  more,
  onSubmit,
  onClose,
}: {
  database: OrgDatabase;
  to: EnvironmentView;
  head: ReactNode;
  more?: ReactNode;
  /** Told what is being connected, to keep it picked when that fails. */
  onSubmit?: (to: EnvRef) => void;
  onClose: () => void;
}) {
  const connect = useConnectDatabase();
  const connecting = useAction(
    async (request: Parameters<typeof connect.mutateAsync>[0]) => {
      await connect.mutateAsync(request);
      onClose();
    },
    () => [],
  );
  const v = useValidation();
  const { project, name: environment } = view.environment;
  const to = { project, environment };
  const shared = useQuery(sharedDatabaseQuery(db.project, db.environment));
  const variables = useQuery(queries.variables(to, null)).data ?? [];

  const place = `${db.project}/${db.environment} ${project}/${environment}`;
  const [edited, setEdited] = useState<{ place: string; edits: Edits }>();
  const [open, setOpen] = useState(false);
  const edits = edited?.place === place ? edited.edits : {};
  const tried = connecting.variables;
  const failed =
    tried?.database === db.project &&
    tried.project === project &&
    tried.environment === environment;
  const edit = (change: Edits) => {
    connecting.reset();
    setEdited({ place, edits: { ...edits, ...change } });
  };

  const others = shared.data ? dataToShare(shared.data, to) : [];
  const theirs = others.find((o) => o.data === edits.data);
  const from = edits.from;
  const apps = view.services.filter((s) => !s.service.data_engine);
  const service = edits.service ?? serviceToConnect(view);
  const variable =
    edits.variable ??
    freeVariable(
      variables.filter((x) => x.service === service).map((x) => x.key),
      theirs?.owner ?? db.project,
    );
  const access = edits.access ?? "read";
  const limit = edits.limit ? Number(edits.limit) : undefined;

  const variableError = /^[A-Za-z_]\w*$/.test(variable)
    ? undefined
    : "Letters, digits and underscores, like DATABASE_URL.";
  const limitError =
    limit === undefined || (Number.isInteger(limit) && limit > 0)
      ? undefined
      : "A whole number; empty means 10.";
  const wrong = !!((!from && variableError) || limitError);

  const flags = [
    from ? ` --from ${from}` : service && ` -s ${service}`,
    theirs && ` --data ${theirs.data}`,
    theirs?.owner && access === "write" && " --write",
    !from && variable !== "DATABASE_URL" && ` --variable ${variable}`,
    limit && ` --limit ${limit}`,
  ]
    .filter(Boolean)
    .join("");

  const submit = () => {
    if (wrong) flushSync(() => setOpen(true));
    if ((!service && !from) || !v.check(!wrong)) return;
    onSubmit?.(to);
    connecting.mutate({
      database: db.project,
      project,
      environment,
      ...(from ? { from } : { service, variable }),
      ...(theirs && { data: theirs.data }),
      ...(theirs?.owner && { access }),
      ...(limit && { connection_limit: limit }),
    });
  };

  return (
    <form
      ref={v.form}
      aria-label="Connect"
      onSubmit={(e) => {
        e.preventDefault();
        submit();
      }}
    >
      <Fields>
        {head}
        <Field label="Database">
          <select
            className={select}
            value={from ? `from ${from}` : (theirs?.data ?? "")}
            onChange={({ target: { value } }) =>
              edit(
                value.startsWith("from ")
                  ? { from: value.slice(5), data: undefined }
                  : { from: undefined, data: value },
              )
            }
          >
            <option value="">New, only {project}'s</option>
            {(movesData(db.engine) ? movable(view) : []).map((name) => (
              <option key={name} value={`from ${name}`}>
                {`New, with ${name}'s data`}
              </option>
            ))}
            {others.map(({ data, owner, readers }) => (
              <option key={data} value={data}>
                {owner
                  ? `${data}, shared with ${owner}`
                  : readers
                    ? `${data}, no owner, used by ${readers.join(", ")}`
                    : `${data}, not used`}
              </option>
            ))}
          </select>
        </Field>
      </Fields>
      <details
        className="mt-3"
        open={open}
        onToggle={(e) => setOpen(e.currentTarget.open)}
      >
        <summary className="cursor-pointer text-xs text-mut hover:text-fg">
          More settings
        </summary>
        <div className="mt-2.5">
          <Fields>
            {more}
            {theirs?.owner && (
              <Group label="Access">
                <Choice
                  label="Access"
                  name="access"
                  value={access}
                  options={accesses}
                  onChange={(next) => edit({ access: next })}
                />
              </Group>
            )}
            {!from && (
              <>
                <Field label="Service">
                  <select
                    className={select}
                    value={service ?? ""}
                    onChange={(e) =>
                      edit({ service: e.target.value, variable: undefined })
                    }
                  >
                    {apps.map(({ service: { name } }) => (
                      <option key={name}>{name}</option>
                    ))}
                  </select>
                </Field>
                <Field label="Variable" error={variableError}>
                  <input
                    value={variable}
                    onChange={(e) => edit({ variable: e.target.value })}
                    spellCheck={false}
                    autoComplete="off"
                    aria-invalid={!!variableError}
                    className={`${input} ${invalid(variableError)}`}
                  />
                </Field>
              </>
            )}
            <Field
              label="Connections"
              note={
                shared.data &&
                `At most this many at once. ${shared.data.connections_left} of ${shared.data.max_connections} are left to give.`
              }
              error={limitError}
            >
              <input
                value={edits.limit ?? ""}
                onChange={(e) => edit({ limit: e.target.value })}
                placeholder="10"
                inputMode="numeric"
                aria-invalid={!!limitError}
                className={`${input} w-24 ${invalid(limitError)}`}
              />
            </Field>
          </Fields>
        </div>
      </details>
      <p className="mt-3">
        {from ? (
          <>
            Copies <b className="font-semibold">{from}</b> into {db.project},
            then deploys what uses it. Writing waits meanwhile. {from} stays,
            read only.
          </>
        ) : service ? (
          <>
            <b className="font-semibold">{service}</b> gets{" "}
            <code className="font-mono">{variable}</code> and deploys.
            {theirs?.owner &&
              ` It ${access === "read" ? `reads ${theirs.owner}'s tables and can't change them` : `reads and changes the rows in ${theirs.owner}'s tables`}.`}
          </>
        ) : (
          `${project} has no service in ${environment} to connect.`
        )}
      </p>
      <Footer
        submit={from ? "Move" : "Connect"}
        pending={connecting.isPending}
        disabled={!service && !from}
        reason="Create a service first."
        problem={v.problem([], wrong)}
        error={(failed && connecting.error) || shared.error}
        cli={[
          `dock db connect ${db.project} -p ${project} -e ${environment}${flags}`,
        ]}
        onClose={onClose}
      />
    </form>
  );
}
