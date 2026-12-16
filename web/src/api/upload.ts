import type { ServiceRef } from "../data/types";
import { ApiError, currentOrg } from "./client";

/** Bytes sent of the whole. */
export type Sent = { loaded: number; total: number };

/** A service's API path, for routes the typed client can't send a raw body to. */
export const serviceUrl = (ref: ServiceRef, rest: string) =>
  `/api/v1/projects/${encodeURIComponent(ref.project)}/environments/${encodeURIComponent(ref.environment)}/services/${encodeURIComponent(ref.service)}${rest}`;

/**
 * POSTs body to url with the session cookie and resolves with the JSON
 * answer when its status is ok and accept takes it. XMLHttpRequest, not
 * fetch: it reports upload progress and sends a Blob over HTTP/1.1, where
 * browsers can't stream a request body. Aborting signal rejects with an
 * AbortError; a cut connection rejects with cutOff. org pins the
 * organization it goes to (default: the current one).
 */
export function upload<T>({
  url,
  body,
  type,
  ok,
  accept,
  cutOff,
  onProgress,
  signal,
  org = currentOrg(),
}: {
  url: string;
  body: Blob;
  type: string;
  ok: number;
  accept: (res: unknown) => res is T;
  cutOff: string;
  onProgress: (sent: Sent) => void;
  signal: AbortSignal;
  org?: string;
}): Promise<T> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open("POST", url);
    xhr.setRequestHeader("Content-Type", type);
    if (org) xhr.setRequestHeader("Dock-Org", org);
    xhr.responseType = "json";
    xhr.upload.onprogress = (e) =>
      onProgress({ loaded: e.loaded, total: e.total || body.size });
    xhr.onload = () => {
      const res: unknown = xhr.response;
      if (xhr.status === ok && accept(res)) return resolve(res);
      reject(problem(xhr.status, res));
    };
    xhr.onerror = () => reject(new Error(cutOff));
    xhr.onabort = () => reject(new DOMException("Cancelled", "AbortError"));
    signal.addEventListener("abort", () => xhr.abort(), { once: true });
    xhr.send(body);
  });
}

function problem(status: number, body: unknown) {
  if (typeof body !== "object" || body === null) {
    return new ApiError(status, "", `Upload failed (HTTP ${status})`);
  }
  const p: { detail?: unknown; code?: unknown } = body;
  return new ApiError(
    status,
    typeof p.code === "string" ? p.code : "",
    typeof p.detail === "string" ? p.detail : `Upload failed (HTTP ${status})`,
  );
}
