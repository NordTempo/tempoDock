import type { components } from "../../api/schema";
import type { Service } from "../../data/types";

export type OrgDatabase = components["schemas"]["OrgDatabase"];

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

const templateNames: Partial<Record<NonNullable<Service["template"]>, string>> =
  {
    mysql: "MySQL",
    mariadb: "MariaDB",
    redis: "Redis",
    valkey: "Valkey",
    pgvector: "pgvector",
  };

/** A database's type: the product when Dock made it, else its engine. */
export const typeOf = (d: OrgDatabase) =>
  (d.template && templateNames[d.template]) || engineNames[d.engine];

/** Whether its latest backup failed. */
export const backupFailed = (d: OrgDatabase) => d.backup?.status === "failed";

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
  return [d.project, d.service, typeOf(d), d.server ?? "", ...(d.used_by ?? [])]
    .join("\n")
    .toLowerCase()
    .includes(q);
}
