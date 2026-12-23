import type { components } from "../../api/schema";
import type { Environment, EnvironmentView, Service } from "../../data/types";

type Schemas = components["schemas"];
export type OrgDatabase = Schemas["OrgDatabase"];
export type DatabaseConnection = Schemas["DatabaseConnection"];
export type ConnectDatabase = Schemas["ConnectDatabaseRequest"];
export type CreateDatabase = Schemas["CreateDatabaseRequest"];

/** What an engine is called; two are one engine for two products. */
export const engineNames: Record<
  NonNullable<Service["data_engine"]>,
  string
> = {
  postgres: "Postgres",
  mysql: "MySQL or MariaDB",
  redis: "Redis or Valkey",
  mongodb: "MongoDB",
  libsql: "libSQL",
  clickhouse: "ClickHouse",
};

const products: Partial<
  Record<
    NonNullable<Service["template"]>,
    { name: string; engine: OrgDatabase["engine"] }
  >
> = {
  mysql: { name: "MySQL", engine: "mysql" },
  mariadb: { name: "MariaDB", engine: "mysql" },
  redis: { name: "Redis", engine: "redis" },
  valkey: { name: "Valkey", engine: "redis" },
  pgvector: { name: "pgvector", engine: "postgres" },
};

/**
 * A database's type: the product when Dock made it and it still runs that
 * engine, else its engine.
 */
export function typeOf(d: OrgDatabase) {
  const product = d.template && products[d.template];
  return product?.engine === d.engine ? product.name : engineNames[d.engine];
}

/** Whether its latest backup failed, or left a database out. */
export const backupFailed = (d: OrgDatabase) =>
  d.backup?.status === "failed" || !!d.backup?.error;

/** The environments databases run in, production first. */
export function environmentsOf(list: readonly OrgDatabase[]) {
  const production = (name: string) =>
    list.some(
      (d) => d.environment === name && d.environment_kind === "production",
    );
  return [...new Set(list.map((d) => d.environment))].sort(
    (a, b) =>
      Number(production(b)) - Number(production(a)) || a.localeCompare(b),
  );
}

/** Whether `text` is in a database's project, name, type or users. */
export function matches(d: OrgDatabase, text: string) {
  const q = text.trim().toLowerCase();
  return [
    d.project,
    d.service,
    typeOf(d),
    d.server ?? "",
    ...((d.shared ? d.projects : d.used_by) ?? []),
  ]
    .join("\n")
    .toLowerCase()
    .includes(q);
}

/**
 * The shared databases an environment can connect to: of each, the one for
 * an environment of its name, else the only one of its kind, as the server
 * picks it. None for a preview.
 */
export function sharedFor(
  databases: readonly OrgDatabase[],
  environment: Pick<Environment, "name" | "kind" | "preview">,
): OrgDatabase[] {
  if (environment.preview) return [];
  const names = new Set(
    databases.flatMap((d) => (d.shared ? [d.project] : [])),
  );
  return [...names].flatMap((name) => {
    const ofKind = databases.filter(
      (d) => d.project === name && d.environment_kind === environment.kind,
    );
    const named = ofKind.find((d) => d.environment === environment.name);
    return named ?? (ofKind.length === 1 ? ofKind : []);
  });
}

/** The databases a new connection can use: those of others, and unused ones. */
export function dataToShare(
  {
    connections,
    unused,
  }: { connections: readonly DatabaseConnection[]; unused: readonly string[] },
  to: { project: string; environment: string },
): { data: string; owner?: string }[] {
  const has = (data: string) =>
    connections.some(
      (c) =>
        c.data === data &&
        c.project === to.project &&
        c.environment === to.environment,
    );
  return [
    ...connections
      .filter((c) => c.access === "owner" && !has(c.data))
      .map((c) => ({ data: c.data, owner: c.project })),
    ...unused.map((data) => ({ data })),
  ];
}

/** The service that most likely wants a database: a site, else the first. */
export function serviceToConnect({
  services,
}: Pick<EnvironmentView, "services">): string | undefined {
  const apps = services.filter((s) => !s.service.data_engine);
  return (apps.find((s) => s.domains.length > 0) ?? apps[0])?.service.name;
}

/** What a connection may do, in words after "its own" or "blog's". */
export const accessText = {
  owner: "",
  read: "read only",
  write: "read and write",
} satisfies Record<DatabaseConnection["access"], string>;

/** The variable a new connection gets: the first of the usual names free. */
export function freeVariable(taken: readonly string[], database: string) {
  const own = `${database.toUpperCase().replaceAll("-", "_")}_DATABASE_URL`;
  return taken.includes("DATABASE_URL") ? own : "DATABASE_URL";
}
