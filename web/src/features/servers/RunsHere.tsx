import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Fragment } from "react";
import { useOrgs } from "../../data/queries";
import type { Server } from "../../data/types";
import { consoleOrgsQuery } from "../orgs/data";
import { runsOnServer } from "./runs";

/** The warning before a server is taken away, naming what onlyHere found. */
export function NoServerLeft({ lines }: { lines: readonly string[] }) {
  return lines.map((line) => (
    <span key={line} className="mt-2 block text-warn-text">
      {line}: no server left for new ones.
    </span>
  ));
}

/** A server's cell in the list: what runs on it, or where to add one. */
export function RunsHere({ server }: { server: Server }) {
  const runs = runsOnServer(server);
  if (runs.length)
    return runs.map(({ slug, org, names }) => (
      <span key={slug} className="block">
        {org} <span className="text-mut">{names}</span>
      </span>
    ));
  if (server.id === 0) return null;
  if (server.org_environments?.length)
    return <span className="text-mut">nothing new goes here</span>;
  return <NoneYet server={server} />;
}

function NoneYet({ server }: { server: Server }) {
  const { data: orgs = [] } = useQuery(consoleOrgsQuery());
  const mine = useOrgs();
  const may = orgs.filter(
    (o) => server.all_orgs || server.orgs?.includes(o.slug),
  );
  if (!may.length)
    return (
      <span className="text-mut">
        {server.all_orgs ? "none yet" : "closed to every organization"}
      </span>
    );
  return (
    <span className="text-mut">
      none yet, add one in{" "}
      {may.map((o, i) => (
        <Fragment key={o.slug}>
          {i > 0 && (i === may.length - 1 ? " or " : ", ")}
          {mine.some((m) => m.slug === o.slug) ? (
            <Link
              to="/$org/settings/environments"
              params={{ org: o.slug }}
              className="lnk relative"
            >
              {o.name}
            </Link>
          ) : (
            o.name
          )}
        </Fragment>
      ))}
    </span>
  );
}
