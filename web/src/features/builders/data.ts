import { queryOptions, useSuspenseQuery } from "@tanstack/react-query";
import { api, body, done } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/action";
import { keys } from "../../data/queries";

// Builders set from Dock (ADR 0113): the console's Builders page. The
// list asks each builder for BuildKit's state, so it is read when a page
// opens and after a change; what builds and waits is the console's deploy
// queue, which events keep live.

type Schemas = components["schemas"];
export type Builders = Schemas["Builders"];
export type Builder = Schemas["Builder"];
export type BuilderPatch = Schemas["UpdateBuilderRequest"];
export type BuilderScope = Schemas["BuilderScope"];

export const builderKeys = { all: ["builders"] as const };

export const buildersQuery = () =>
  queryOptions({
    queryKey: builderKeys.all,
    queryFn: () => body(api.GET("/api/v1/builders")),
  });

export const useBuilders = () => useSuspenseQuery(buildersQuery()).data;

/** What a change to a builder makes stale: builders, servers, the log. */
const touched = () => [builderKeys.all, keys.servers, ["audit"]];

export const useAddBuilder = () =>
  useAction(
    (input: { server: string } & BuilderPatch) =>
      body(api.POST("/api/v1/builders", { body: input })),
    touched,
    ({ server }) => `${server} builds now`,
  );

export const useUpdateBuilder = () =>
  useAction(
    ({ server, patch }: { server: string; patch: BuilderPatch }) =>
      body(
        api.PATCH("/api/v1/builders/{server}", {
          params: { path: { server } },
          body: patch,
        }),
      ),
    touched,
  );

export const useRemoveBuilder = () =>
  useAction(
    (server: string) =>
      done(
        api.DELETE("/api/v1/builders/{server}", {
          params: { path: { server } },
        }),
      ),
    touched,
    (server) => `${server} no longer builds`,
  );

/** The kinds a builder builds, in words: "everything" for all three. */
export function kindsOf(b: Builder) {
  const kinds = [
    b.builds_production && "production",
    b.builds_non_production && "non-production",
    b.builds_previews && "previews",
  ].filter((k): k is string => !!k);
  return kinds.length === 3 ? "everything" : kinds.join(", ");
}

/**
 * A builder's limit: "enhet14, nordtempo/homepage"; "" for every org, and
 * "no org" for a limited one whose orgs and projects were all deleted.
 */
export function onlyOf(b: Builder) {
  const only = (b.only ?? [])
    .map((o) => (o.project ? `${o.org}/${o.project}` : o.org))
    .join(", ");
  return (
    only || (b.limited ? "no org: the ones it was limited to are gone" : "")
  );
}

/** Memory in words: "6 GB", "1.5 GB", "768 MB". */
export function mb(n: number) {
  if (n < 1024) return `${n} MB`;
  const gb = n / 1024;
  return `${Number.isInteger(gb) ? gb : gb.toFixed(1)} GB`;
}

/** Below this much memory a build, builds often fail on memory. */
export const tightPerBuild = 1024;
