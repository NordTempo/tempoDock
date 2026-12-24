import type { Server } from "../../data/types";

type ServerEnvironment = NonNullable<Server["org_environments"]>[number];

/** An environment's name as people read it: "PR previews" for `previews`. */
export const environmentLabel = (name: string) =>
  name === "previews" ? "PR previews" : name;

/** What each organization runs on a server: "Acme production, staging". */
export function runsOnServer(server: Server) {
  const orgs = new Map<string, { org: string; names: string[] }>();
  for (const e of server.org_environments ?? []) {
    if (!e.listed) continue;
    const org = orgs.get(e.org) ?? { org: e.org_name, names: [] };
    org.names.push(environmentLabel(e.name));
    orgs.set(e.org, org);
  }
  return [...orgs].map(([slug, { org, names }]) => ({
    slug,
    org,
    names: names.join(", "),
  }));
}

/**
 * The environments that have only this server, a line per organization:
 * taking it away, from `org` if given, leaves new ones nowhere to go.
 */
export function onlyHere(
  server: Server,
  servers: readonly Server[],
  org: (slug: string) => boolean = () => true,
) {
  const same = (a: ServerEnvironment, b: ServerEnvironment) =>
    a.listed && a.org === b.org && a.name === b.name;
  const elsewhere = servers.filter(
    (s) => s.id !== server.id && s.status !== "revoked" && !s.revoked_at,
  );
  return runsOnServer({
    ...server,
    org_environments: server.org_environments?.filter(
      (e) =>
        org(e.org) &&
        !elsewhere.some((s) => s.org_environments?.some((o) => same(o, e))),
    ),
  }).map(({ org, names }) => `${org}'s ${names}`);
}
