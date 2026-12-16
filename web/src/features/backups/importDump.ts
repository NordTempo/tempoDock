import type { components } from "../../api/schema";
import { type Sent, serviceUrl, upload } from "../../api/upload";
import type { ServiceBackups, ServiceRef } from "../../data/types";

export type DumpImport = components["schemas"]["DumpImport"];
type Format = DumpImport["format"];
/** A database kind that takes a dump: every template database but ClickHouse. */
export type Engine = Exclude<ServiceBackups["kind"], "volume" | "clickhouse">;

export const formatTitle: Record<Format, string> = {
  "postgres-sql": "Postgres plain SQL",
  "postgres-custom": "Postgres custom format (pg_dump -Fc)",
  "mysql-sql": "MySQL SQL",
  "mongodb-archive": "MongoDB archive",
  "redis-rdb": "Redis RDB",
  "libsql-sql": "SQLite SQL",
};

/** What each database takes, for the drop zone and the dialog. */
export const takes: Record<Engine, string> = {
  postgres: "pg_dump plain SQL or custom (-Fc)",
  mysql: "mysqldump SQL",
  mongodb: "mongodump --archive",
  redis: "an RDB file (dump.rdb)",
  libsql: "SQLite SQL (sqlite3 .dump, or a libSQL dump)",
};

/** Whether a database of kind takes a dump. */
export const takesDumps = (kind: ServiceBackups["kind"]): kind is Engine =>
  kind in takes;

const fits: Record<Engine, Format[]> = {
  postgres: ["postgres-sql", "postgres-custom"],
  mysql: ["mysql-sql"],
  mongodb: ["mongodb-archive"],
  redis: ["redis-rdb"],
  libsql: ["libsql-sql"],
};

/** What the first bytes of a picked file say, as the server reads them. */
export type Sniffed = {
  compression?: "gzip";
  format?: Format;
  /** Why the database won't take it. */
  problem?: string;
};

const starts = (b: Uint8Array, magic: string | number[]) => {
  const m =
    typeof magic === "string" ? [...magic].map((c) => c.charCodeAt(0)) : magic;
  return m.every((v, i) => b[i] === v);
};

async function head(file: File): Promise<{ bytes: Uint8Array; gz: boolean }> {
  const raw = new Uint8Array(await file.slice(0, 1024).arrayBuffer());
  if (!starts(raw, [0x1f, 0x8b])) return { bytes: raw, gz: false };
  const reader = file
    .slice(0, 64 << 10)
    .stream()
    .pipeThrough(new DecompressionStream("gzip"))
    .getReader();
  try {
    const { value } = await reader.read();
    return { bytes: value ?? new Uint8Array(), gz: true };
  } catch {
    return { bytes: new Uint8Array(), gz: true };
  } finally {
    reader.cancel().catch(() => {});
  }
}

/**
 * Reads a file's first bytes like the server does (dbimport.Open) to say
 * what it is before anything is uploaded. The server checks again.
 */
export async function sniffDump(file: File, engine: Engine): Promise<Sniffed> {
  const first = new Uint8Array(await file.slice(0, 16).arrayBuffer());
  if (starts(first, [0x28, 0xb5, 0x2f, 0xfd]))
    return {
      problem: "It's compressed with zstd: choose it uncompressed, or gzipped.",
    };
  if (starts(first, "SQLite format 3\u0000"))
    return {
      problem:
        "It's a SQLite database file: dump it with sqlite3 app.db .dump > app.sql and choose that.",
    };
  if (starts(first, "PK\u0003\u0004"))
    return { problem: "It's a zip file: unzip it and choose the dump inside." };
  const { bytes, gz } = await head(file);
  const compression = gz ? "gzip" : undefined;
  if (bytes.length === 0)
    return { compression, problem: "It's empty, or not gzip after all." };
  const text = new TextDecoder().decode(bytes);
  let format: Format | undefined;
  if (starts(bytes, "PGDMP")) format = "postgres-custom";
  else if (starts(bytes, [0x6d, 0xe2, 0x99, 0x81])) format = "mongodb-archive";
  else if (starts(bytes, "REDIS") || starts(bytes, "VALKEY"))
    format = "redis-rdb";
  else if (text.slice(257, 262) === "ustar")
    return {
      compression,
      problem: "It's a tar archive: dump with pg_dump -Fc, or as plain SQL.",
    };
  else if (!bytes.includes(0)) {
    if (text.includes("PostgreSQL database cluster dump"))
      return {
        compression,
        problem:
          "It's a pg_dumpall file of a whole server: import one database's pg_dump.",
      };
    if (text.includes("PostgreSQL database dump")) format = "postgres-sql";
    else if (text.includes("MySQL dump") || text.includes("MariaDB dump"))
      format = "mysql-sql";
    else if (/^\uFEFF?\s*PRAGMA\b/i.test(text)) format = "libsql-sql";
    else if (engine === "postgres") format = "postgres-sql";
    else if (engine === "mysql") format = "mysql-sql";
    else if (engine === "libsql") format = "libsql-sql";
  }
  if (!format || !fits[engine].includes(format))
    return {
      compression,
      format,
      problem: `It ${format ? `is a ${formatTitle[format]} dump` : "isn't a dump"}; this database takes ${takes[engine]}.`,
    };
  return { compression, format };
}

const isImport = (v: unknown): v is DumpImport =>
  typeof v === "object" && v !== null && "safety_snapshot" in v;

/** Uploads file into ref's database in org; resolves once the import is done. */
export const uploadDump = (
  ref: ServiceRef,
  org: string | undefined,
  file: File,
  onProgress: (sent: Sent) => void,
  signal: AbortSignal,
) =>
  upload({
    url: serviceUrl(ref, `/import?file=${encodeURIComponent(file.name)}`),
    body: file,
    type: "application/octet-stream",
    ok: 200,
    accept: isImport,
    cutOff:
      "The connection was cut off during the import. Check the database before importing again.",
    onProgress,
    signal,
    org,
  });
