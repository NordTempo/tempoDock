import type { DataRoles } from "./api";
import type { DataPanelView } from "./DataPanel";
import type { DataInfo, DataInsightView } from "./types";

/** A database engine the panel supports (ADR 0072). */
export type DataEngine = DataInfo["engine"];

/**
 * What changes in the panel per engine: its tabs, in order, the SQL
 * dialect the editor highlights and completes with, and its Health views
 * (the API's InsightViewsOf). Everything else is the same panel.
 */
export const engines: Record<
  DataEngine,
  {
    tabs: readonly DataPanelView["tab"][];
    dialect: DataEngine;
    /** Tab names that differ from the panel's (Redis' SQL is Commands). */
    labels?: Partial<Record<DataPanelView["tab"], string>>;
    /** What its rows and tables are called (MongoDB: documents, collections). */
    nouns: { row: string; table: string };
    health: readonly DataInsightView[];
    healthLabels?: Partial<Record<DataInsightView, string>>;
  }
> = {
  postgres: {
    tabs: ["tables", "sql", "schema", "changes", "health"],
    dialect: "postgres",
    nouns: { row: "row", table: "table" },
    health: ["overview", "queries", "sessions", "tables", "indexes"],
  },
  mysql: {
    tabs: ["tables", "sql", "schema", "changes", "health"],
    dialect: "mysql",
    nouns: { row: "row", table: "table" },
    health: ["overview", "queries", "sessions", "tables", "indexes"],
  },
  redis: {
    tabs: ["keys", "sql", "changes", "health"],
    dialect: "redis",
    nouns: { row: "key", table: "database" },
    labels: { sql: "Commands" },
    health: ["overview", "queries", "sessions", "keys"],
    healthLabels: { queries: "Commands", sessions: "Clients" },
  },
  mongodb: {
    tabs: ["tables", "sql", "changes", "health"],
    dialect: "mongodb",
    nouns: { row: "document", table: "collection" },
    labels: { tables: "Documents", sql: "Query" },
    health: ["overview", "sessions"],
    healthLabels: { sessions: "Operations" },
  },
  libsql: {
    tabs: ["tables", "sql", "schema", "changes"],
    dialect: "libsql",
    nouns: { row: "row", table: "table" },
    health: [],
  },
  clickhouse: {
    tabs: ["tables", "sql", "schema"],
    dialect: "clickhouse",
    nouns: { row: "row", table: "table" },
    health: [],
  },
};

/** Whether the panel never changes the engine's rows (ClickHouse). */
export const readOnly = (engine: DataEngine) =>
  !engines[engine].tabs.includes("changes");

/**
 * How Dock logs in to an engine's databases, for the setup texts: roles
 * with passwords, read-only users where the panel only reads
 * (ClickHouse), signed tokens for libSQL.
 */
export function logins(engine: DataEngine, roles: DataRoles) {
  switch (engine) {
    case "clickhouse":
      return {
        title: "Users",
        kind: "read-only users",
        names: `${roles.reader} and ${roles.masked}`,
        secret: "passwords",
      };
    case "libsql":
      return {
        title: "Tokens",
        kind: "tokens",
        names: "a read-only one and a read-write one",
        secret: "tokens",
      };
    default:
      return {
        title: "Roles",
        kind: "least-privilege roles",
        names: `${roles.reader} and ${roles.writer}`,
        secret: "passwords",
      };
  }
}
