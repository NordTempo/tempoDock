import { type Sent, serviceUrl, upload } from "../../api/upload";
import type { Release, ServiceRef } from "../../data/types";
import type { Entry, List } from "./pack";

// Where a deploy's source comes from in the browser, and its upload.

/** A folder to pack: its name and a lister for pack(). */
export type Folder = { name: string; list: List };

type Tree = { dirs: Map<string, Tree>; files: Map<string, File> };

/**
 * A folder picked with <input webkitdirectory>. The browser lists every
 * file up front, with paths like "app/src/main.ts"; empty directories are
 * not listed.
 */
export function fromFileList(files: Iterable<File>): Folder | null {
  const root: Tree = { dirs: new Map(), files: new Map() };
  let name: string | undefined;
  for (const file of files) {
    const [top, ...parts] = file.webkitRelativePath.split("/");
    const base = parts.pop();
    if (!top || !base) continue;
    name ??= top;
    let node = root;
    for (const part of parts) {
      let next = node.dirs.get(part);
      if (!next) {
        next = { dirs: new Map(), files: new Map() };
        node.dirs.set(part, next);
      }
      node = next;
    }
    node.files.set(base, file);
  }
  if (!name) return null;
  const list =
    (node: Tree): List =>
    async () => [
      ...[...node.dirs].map(
        ([dir, sub]): Entry => ({ kind: "dir", name: dir, list: list(sub) }),
      ),
      ...[...node.files].map(
        ([file, f]): Entry => ({
          kind: "file",
          name: file,
          file: async () => f,
        }),
      ),
    ];
  return { name, list: list(root) };
}

const isDir = (e: FileSystemEntry): e is FileSystemDirectoryEntry =>
  e.isDirectory;
const isFile = (e: FileSystemEntry): e is FileSystemFileEntry => e.isFile;

/** A dropped folder, read lazily: ignored directories are never listed. */
export function fromDirectoryEntry(dir: FileSystemDirectoryEntry): Folder {
  const list =
    (d: FileSystemDirectoryEntry): List =>
    async () => {
      const reader = d.createReader();
      const out: Entry[] = [];
      for (;;) {
        const batch = await new Promise<FileSystemEntry[]>((resolve, reject) =>
          reader.readEntries(resolve, reject),
        );
        if (batch.length === 0) return out;
        for (const e of batch) {
          if (isDir(e)) out.push({ kind: "dir", name: e.name, list: list(e) });
          else if (isFile(e)) {
            out.push({
              kind: "file",
              name: e.name,
              file: () =>
                new Promise((resolve, reject) => e.file(resolve, reject)),
            });
          }
        }
      }
    };
  return { name: dir.name, list: list(dir) };
}

/** The upload's Content-Type for an archive, or null for other files. */
export function archiveType(file: File) {
  if (/\.(tar\.gz|tgz)$/i.test(file.name)) return "application/gzip";
  if (/\.tar$/i.test(file.name)) return "application/x-tar";
  return null;
}

/**
 * Uploads a source archive to POST .../releases/source with the session
 * cookie, reporting progress.
 */
export function uploadSource(
  ref: ServiceRef,
  archive: Blob,
  type: string,
  onProgress: (sent: Sent) => void,
  signal: AbortSignal,
): Promise<Release> {
  return upload({
    url: serviceUrl(ref, "/releases/source"),
    body: archive,
    type,
    ok: 202,
    accept: isRelease,
    cutOff:
      "The upload was cut off. If a deploy is running, wait for it, then try again.",
    onProgress,
    signal,
  });
}

const isRelease = (v: unknown): v is Release =>
  typeof v === "object" && v !== null && "number" in v && "status" in v;
