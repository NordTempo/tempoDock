// One address for every kind of storage connection: s3://host/bucket (or
// s3+http:// for a store without TLS), sftp://user@host:port, or the
// http(s) URL of a WebDAV folder. The Storage page reads the kind from it.

export type StorageKind = "s3" | "sftp" | "webdav";

export type Parsed = (
  | { kind: "s3"; endpoint: string; bucket: string }
  | { kind: "sftp"; endpoint: string; user: string }
  | { kind: "webdav"; endpoint: string }
) & { error?: undefined };

type Unparsed = { kind: undefined; error?: string };

/** Reads the kind and fields from an address as typed. */
export function parseAddress(text: string): Parsed | Unparsed {
  const a = text.trim();
  if (a === "") return { kind: undefined };
  const s3 = /^s3(\+http)?:\/\/([^/\s]+)\/([^/\s]+)\/?$/i.exec(a);
  if (s3) {
    return {
      kind: "s3",
      endpoint: `${s3[1] ? "http" : "https"}://${s3[2]}`,
      bucket: s3[3] ?? "",
    };
  }
  if (/^s3(\+http)?:\/\//i.test(a)) {
    return { kind: undefined, error: "s3://host/bucket" };
  }
  const sftp = /^sftp:\/\/([^@\s/]+)@([^/\s]+)\/?$/i.exec(a);
  if (sftp) {
    return { kind: "sftp", user: sftp[1] ?? "", endpoint: sftp[2] ?? "" };
  }
  if (/^sftp:\/\//i.test(a)) {
    return {
      kind: undefined,
      error: "sftp://user@host or sftp://user@host:port",
    };
  }
  if (/^https?:\/\/[^/\s]+/i.test(a) && !/\s/.test(a)) {
    return { kind: "webdav", endpoint: a };
  }
  return {
    kind: undefined,
    error: "starts with s3://, sftp:// or https:// (WebDAV)",
  };
}

/** Writes a saved connection's address as parseAddress reads it. */
export function formatAddress(s: {
  kind: StorageKind;
  endpoint: string;
  bucket: string;
  user?: string;
}): string {
  switch (s.kind) {
    case "sftp":
      return `sftp://${s.user ?? ""}@${s.endpoint}`;
    case "webdav":
      return s.endpoint;
    case "s3": {
      const host = s.endpoint.replace(/^https?:\/\//, "");
      const scheme = s.endpoint.startsWith("http://") ? "s3+http" : "s3";
      return `${scheme}://${host}/${s.bucket}`;
    }
  }
}

/** The address without its scheme, for lists that show the kind apart. */
export const shortAddress = (s: Parameters<typeof formatAddress>[0]) =>
  formatAddress(s).replace(/^[a-z0-9+]+:\/\//, "");
