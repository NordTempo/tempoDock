import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useIsAdmin } from "../../data/queries";
import { useOrg } from "../../shell/location";
import { ago, plural, size } from "../../ui/format";
import { Button, Confirm, MoreItem, MoreMenu, Panel } from "../../ui/kit";
import { openCreate } from "../create/open";
import { sharedDatabaseQuery, useDisconnectDatabase } from "./connections";
import { accessText, type DatabaseConnection } from "./list";

/**
 * The projects connected to a shared database, a row each: whose data it
 * uses and how, and how to end that. What no project uses any more comes
 * last.
 */
export function SharedProjects({
  database,
  environment,
}: {
  database: string;
  environment: string;
}) {
  const admin = useIsAdmin();
  const { data: d, error } = useQuery(
    sharedDatabaseQuery(database, environment),
  );
  const [removing, setRemoving] = useState<DatabaseConnection>();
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
                onRemove={admin ? () => setRemoving(c) : undefined}
              />
            ))}
            {d.unused.map((data) => (
              <tr key={data} className="text-mut">
                <td>not used</td>
                <td colSpan={6}>{data}, kept</td>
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
      {removing && (
        <RemoveAccess
          database={database}
          connection={removing}
          onClose={() => setRemoving(undefined)}
        />
      )}
    </section>
  );
}

function Row({
  connection: c,
  environment,
  onRemove,
}: {
  connection: DatabaseConnection;
  /** The database's environment; a connection from another one names its own. */
  environment: string;
  onRemove: (() => void) | undefined;
}) {
  const org = useOrg();
  const services = (c.services ?? []).join(", ");
  const bytes = c.size_bytes !== undefined && size(c.size_bytes);
  const open =
    c.open_connections === undefined
      ? `up to ${c.connection_limit}`
      : `${c.open_connections} of ${c.connection_limit}`;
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
          {services && `${services}, `}password set {ago(c.created_at)}
        </div>
        <div className="@min-[560px]:hidden">
          {bytes && `${bytes}, `}
          {open} connections
        </div>
      </td>
      <td className="@max-[760px]:hidden">{services}</td>
      <td className="text-right @max-[560px]:hidden">{bytes}</td>
      <td className="text-right @max-[560px]:hidden">{open}</td>
      <td className="text-right @max-[760px]:hidden">{ago(c.created_at)}</td>
      <td className="text-right">
        {onRemove && (
          <MoreMenu label={`Actions for ${c.project}`}>
            {(close) => (
              <MoreItem close={close} danger onClick={onRemove}>
                Remove access
              </MoreItem>
            )}
          </MoreMenu>
        )}
      </td>
    </tr>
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
