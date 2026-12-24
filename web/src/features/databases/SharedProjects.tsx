import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useIsAdmin, useProjectTree } from "../../data/queries";
import { useOrg } from "../../shell/location";
import { ago, plural, size } from "../../ui/format";
import { Button, Confirm, MoreItem, MoreMenu, Panel } from "../../ui/kit";
import { openCreate } from "../create/open";
import {
  sharedDatabaseQuery,
  useDeleteSharedData,
  useDisconnectDatabase,
  useEndDatabasePassword,
  useMoveOut,
  useNewDatabasePassword,
} from "./connections";
import {
  accessText,
  type DatabaseConnection,
  movable,
  movesData,
  type OrgDatabase,
} from "./list";
import { RestoreData } from "./RestoreData";

type RowAction = "password" | "end old" | "restore" | "move" | "remove";

/** What a row's menu asks to confirm. */
type Asking =
  | {
      kind: RowAction;
      connection: DatabaseConnection;
    }
  | { kind: "delete"; data: string };

/**
 * The projects connected to a shared database, a row each: whose data it
 * uses and how, and how to change its password or end that. What no
 * project uses any more comes last, until someone deletes it.
 */
export function SharedProjects({
  database,
  environment,
  engine,
}: {
  database: string;
  environment: string;
  engine: OrgDatabase["engine"] | undefined;
}) {
  const admin = useIsAdmin();
  const { data: d, error } = useQuery(
    sharedDatabaseQuery(database, environment),
  );
  const [asking, setAsking] = useState<Asking>();
  if (!d)
    return (
      <p className="text-mut">
        {error ? `Couldn't load: ${error.message}` : "Loading projects"}
      </p>
    );
  if (d.connections.length === 0 && d.unused.length === 0 && !d.hidden)
    return (
      <p className="flex flex-wrap items-center gap-x-2.5 gap-y-2 border-t border-line pt-3 text-mut">
        No project uses it yet.
        {admin && (
          <Button
            small
            onClick={() =>
              openCreate({ kind: "connect", database, environment })
            }
          >
            Connect project
          </Button>
        )}
      </p>
    );
  return (
    <section aria-label="Projects" className="flex flex-col gap-2">
      {d.trouble && (
        <p className="text-warn">
          Not up to date with who is connected. Dock keeps trying: {d.trouble}
        </p>
      )}
      <Panel className="@container">
        <table className="tabular-nums">
          <thead>
            <tr>
              <th>Project</th>
              <th>Data</th>
              <th className="@max-[760px]:hidden">Service</th>
              <th className="text-right @max-[560px]:hidden">Size</th>
              <th className="text-right @max-[560px]:hidden">Connections</th>
              <th className="text-right @max-[760px]:hidden">Password set</th>
              <th>
                <span className="sr-only">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {d.connections.map((c) => (
              <Row
                key={c.login}
                connection={c}
                environment={environment}
                moves={movesData(engine)}
                ask={
                  admin
                    ? (kind) => setAsking({ kind, connection: c })
                    : undefined
                }
              />
            ))}
            {d.unused.map((data) => (
              <tr key={data} className="text-mut">
                <td>not used</td>
                <td colSpan={5}>{data}, kept</td>
                <td className="text-right">
                  {admin && (
                    <MoreMenu label={`Actions for ${data}`}>
                      {(close) => (
                        <MoreItem
                          close={close}
                          danger
                          onClick={() => setAsking({ kind: "delete", data })}
                        >
                          Delete
                        </MoreItem>
                      )}
                    </MoreMenu>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </Panel>
      {!!d.hidden && (
        <p className="text-xs text-mut">
          And {plural(d.hidden, "connection")} of projects you can't see.
        </p>
      )}
      {asking?.kind === "delete" ? (
        <DeleteData
          database={database}
          environment={environment}
          data={asking.data}
          onClose={() => setAsking(undefined)}
        />
      ) : asking?.kind === "restore" ? (
        <RestoreData
          database={database}
          environment={environment}
          data={asking.connection.data}
          since={asking.connection.data_created_at}
          users={d.connections.filter((c) => c.data === asking.connection.data)}
          onClose={() => setAsking(undefined)}
        />
      ) : asking?.kind === "move" ? (
        <MoveOut
          database={database}
          connection={asking.connection}
          onClose={() => setAsking(undefined)}
        />
      ) : asking?.kind === "remove" ? (
        <RemoveAccess
          database={database}
          connection={asking.connection}
          onClose={() => setAsking(undefined)}
        />
      ) : asking?.kind === "end old" ? (
        <EndPassword
          database={database}
          connection={asking.connection}
          onClose={() => setAsking(undefined)}
        />
      ) : (
        asking && (
          <NewPassword
            database={database}
            connection={asking.connection}
            onClose={() => setAsking(undefined)}
          />
        )
      )}
    </section>
  );
}

function Row({
  connection: c,
  environment,
  moves,
  ask,
}: {
  connection: DatabaseConnection;
  /** The database's environment; a connection from another one names its own. */
  environment: string;
  /** Whether its data can be restored by itself, and move out. */
  moves: boolean;
  ask: ((kind: RowAction) => void) | undefined;
}) {
  const org = useOrg();
  const services = (c.services ?? []).join(", ");
  const bytes = c.size_bytes !== undefined && size(c.size_bytes);
  const open =
    c.open_connections === undefined
      ? `up to ${c.connection_limit}`
      : `${c.open_connections} of ${c.connection_limit}`;
  const old = c.old_password ?? [];
  return (
    <tr>
      <td>
        <Link
          to="/$org/$project/$environment"
          params={{ org, project: c.project, environment: c.environment }}
          className="font-semibold hover:underline"
        >
          {c.project}
        </Link>
        {c.environment !== environment && (
          <span className="text-mut"> / {c.environment}</span>
        )}
      </td>
      <td>
        {c.access === "owner"
          ? "its own"
          : `${c.owner ? `${c.owner}'s` : c.data}, ${accessText[c.access]}`}
        <div className="@min-[760px]:hidden">
          {services && `${services}, `}password set {ago(c.password_set_at)}
        </div>
        <div className="@min-[560px]:hidden">
          {bytes && `${bytes}, `}
          {open} connections
        </div>
      </td>
      <td className="@max-[760px]:hidden">{services}</td>
      <td className="text-right @max-[560px]:hidden">{bytes}</td>
      <td className="text-right @max-[560px]:hidden">{open}</td>
      <td className="text-right @max-[760px]:hidden">
        {ago(c.password_set_at)}
        {old.length > 0 && (
          <span className="text-warn">, {old.join(", ")} on the old</span>
        )}
      </td>
      <td className="text-right">
        {ask && (
          <MoreMenu label={`Actions for ${c.project}`}>
            {(close) => (
              <>
                <MoreItem close={close} onClick={() => ask("password")}>
                  {old.length > 0 ? "Finish new password" : "New password"}
                </MoreItem>
                {old.length > 0 && (
                  <MoreItem close={close} danger onClick={() => ask("end old")}>
                    End old password
                  </MoreItem>
                )}
                {moves && (
                  <MoreItem close={close} onClick={() => ask("restore")}>
                    Restore its data
                  </MoreItem>
                )}
                {moves && c.access === "owner" && (
                  <MoreItem close={close} onClick={() => ask("move")}>
                    Move to its own database
                  </MoreItem>
                )}
                <MoreItem close={close} danger onClick={() => ask("remove")}>
                  Remove access
                </MoreItem>
              </>
            )}
          </MoreMenu>
        )}
      </td>
    </tr>
  );
}

function NewPassword({
  database,
  connection: c,
  onClose,
}: {
  database: string;
  connection: DatabaseConnection;
  onClose: () => void;
}) {
  const renew = useNewDatabasePassword(database);
  const { old_password: old } = c;
  const services = (old ?? c.services ?? []).join(", ");
  return (
    <Confirm
      title={
        old
          ? `Finish ${c.project}'s new password for ${database}?`
          : `Give ${c.project} a new password for ${database}?`
      }
      action={old ? "Deploy" : "New password"}
      cli={`dock db password ${database} -p ${c.project} -e ${c.environment} --data ${c.data}`}
      pending={renew.isPending}
      error={renew.error}
      onConfirm={() => renew.mutate(c, { onSuccess: onClose })}
      onCancel={onClose}
    >
      <b>
        {services
          ? `${services} in ${c.project} ${c.environment} deploys with it.`
          : "No service uses it now."}
      </b>{" "}
      The old one works until then.
    </Confirm>
  );
}

function EndPassword({
  database,
  connection: c,
  onClose,
}: {
  database: string;
  connection: DatabaseConnection;
  onClose: () => void;
}) {
  const end = useEndDatabasePassword(database);
  return (
    <Confirm
      title={`End ${c.project}'s old password for ${database}?`}
      action="End old password"
      cli={`dock db password ${database} -p ${c.project} -e ${c.environment} --data ${c.data} --end-old`}
      danger
      pending={end.isPending}
      error={end.error}
      onConfirm={() => end.mutate(c, { onSuccess: onClose })}
      onCancel={onClose}
    >
      <b>
        {(c.old_password ?? []).join(", ")} can't reach the database until it
        has deployed with the new one.
      </b>
    </Confirm>
  );
}

function DeleteData({
  database,
  environment,
  data,
  onClose,
}: {
  database: string;
  environment: string;
  data: string;
  onClose: () => void;
}) {
  const remove = useDeleteSharedData(database, environment);
  return (
    <Confirm
      title={`Delete ${data}?`}
      action="Delete"
      cli={`dock db delete-data ${database} ${data} -e ${environment}`}
      danger
      typed={data}
      pending={remove.isPending}
      error={remove.error}
      onConfirm={() => remove.mutate(data, { onSuccess: onClose })}
      onCancel={onClose}
    >
      <b>Every table in it goes.</b> No project uses it. Only a backup of{" "}
      {database} brings it back.
    </Confirm>
  );
}

function MoveOut({
  database,
  connection: c,
  onClose,
}: {
  database: string;
  connection: DatabaseConnection;
  onClose: () => void;
}) {
  const move = useMoveOut(database);
  const view = useProjectTree()
    .find((p) => p.project.name === c.project)
    ?.environments.find((e) => e.environment.name === c.environment);
  const own = view ? movable(view) : [];
  const [picked, setPicked] = useState<string>();
  const into = picked ?? own[0];
  const cli = `dock db disconnect ${database} -p ${c.project} -e ${c.environment} --data ${c.data} --into ${into ?? "db"}`;
  const title = `Move ${c.project}'s data out of ${database}?`;
  if (!into)
    return (
      <Confirm
        title={title}
        action="Create one"
        cli={cli}
        onConfirm={() => {
          onClose();
          openCreate({
            kind: "service",
            env: { project: c.project, environment: c.environment },
            source: "template",
            template: "postgres",
          });
        }}
        onCancel={onClose}
      >
        <b>
          {c.project} has no Postgres of its own in {c.environment}.
        </b>{" "}
        Create one, then move the data there.
      </Confirm>
    );
  return (
    <Confirm
      title={title}
      action="Move"
      cli={cli}
      danger
      pending={move.isPending}
      error={move.error}
      onConfirm={() => move.mutate({ ...c, into }, { onSuccess: onClose })}
      onCancel={onClose}
    >
      {own.length > 1 && (
        <label className="mb-2 flex items-center gap-2">
          To
          <select
            className="h-[31px] min-w-0"
            value={into}
            onChange={(e) => setPicked(e.target.value)}
          >
            {own.map((name) => (
              <option key={name}>{name}</option>
            ))}
          </select>
        </label>
      )}
      <b>This replaces everything in {into}.</b> A snapshot keeps what it holds
      now. Writing waits while the data is copied, then{" "}
      {(c.services ?? []).join(", ") || "whatever uses it"} deploys with {into}.
    </Confirm>
  );
}

function RemoveAccess({
  database,
  connection: c,
  onClose,
}: {
  database: string;
  connection: DatabaseConnection;
  onClose: () => void;
}) {
  const disconnect = useDisconnectDatabase(database);
  const services = c.services ?? [];
  return (
    <Confirm
      title={`Remove ${c.project}'s access to ${database}?`}
      action="Remove access"
      cli={`dock db disconnect ${database} -p ${c.project} -e ${c.environment} --data ${c.data}`}
      danger
      pending={disconnect.isPending}
      error={disconnect.error}
      onConfirm={() => disconnect.mutate(c, { onSuccess: onClose })}
      onCancel={onClose}
    >
      <b>
        {services.length > 0
          ? `${services.join(", ")} in ${c.project} ${c.environment} can no longer reach ${c.access === "owner" ? "its" : "the"} database, and deploys without the variable.`
          : `${c.project}'s password stops working now.`}
      </b>{" "}
      {c.access === "owner"
        ? `Its data stays in ${database}.`
        : `${c.owner ?? c.data}'s data isn't touched.`}
    </Confirm>
  );
}
