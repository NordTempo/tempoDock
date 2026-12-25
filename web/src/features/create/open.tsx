import { lazy, Suspense, useSyncExternalStore } from "react";
import { onLeaveOrg } from "../../data/orgVisit";
import type { EnvRef } from "../../data/types";

/** Where a new service comes from; a template is an app or a database. */
export type ServiceSource = "image" | "source" | "github" | "template";

/** Which create dialog is open, and for what. */
export type CreateRequest =
  | { kind: "org" }
  | { kind: "project" }
  | { kind: "environment"; project: string; cloneFrom?: string }
  /** A database several projects can use, in an environment of that name. */
  | { kind: "database"; environment?: string }
  /** A project to a shared database: one of the two is known. */
  | { kind: "connect"; database: string; environment: string }
  | { kind: "connect"; to: EnvRef }
  /** Services to another project, all of them without `services`. */
  | {
      kind: "move";
      env: EnvRef;
      services?: readonly string[];
      to?: string;
      /** The environment in `to`, picked at first. */
      environment?: string;
      /** What they are called there, by the names they have now. */
      names?: Readonly<Record<string, string>>;
    }
  | {
      kind: "service";
      env: EnvRef;
      source?: ServiceSource;
      /** The template picked first, with source template. */
      template?: string;
    };

let current: CreateRequest | null = null;
const listeners = new Set<() => void>();

function set(request: CreateRequest | null) {
  current = request;
  for (const listener of listeners) listener();
}
onLeaveOrg(() => set(null));

/** Opens a create dialog (ADR 0026). Its code loads on first use. */
export const openCreate = (request: CreateRequest) => set(request);

const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

const CreateDialog = lazy(() => import("./CreateDialog"));

/** Renders the open create dialog. The shell mounts it once. */
export function CreateHost() {
  const request = useSyncExternalStore(subscribe, () => current);
  if (!request) return null;
  return (
    <Suspense fallback={null}>
      <CreateDialog
        key={JSON.stringify(request)}
        request={request}
        onClose={() => set(null)}
      />
    </Suspense>
  );
}
