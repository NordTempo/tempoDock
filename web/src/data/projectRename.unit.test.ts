import assert from "node:assert/strict";
import { test } from "node:test";
import { QueryClient } from "@tanstack/react-query";
import { appModules } from "../../scripts/lib/appModules.ts";
import type { Project, Session } from "./types.ts";

const project: Project = {
  id: 1,
  name: "shop",
  kind: "project",
  created_at: "2026-10-23T10:00:00Z",
};
let remote = project;
let requests = 0;
// The API client takes fetch when it loads.
globalThis.fetch = async (input) => {
  requests++;
  const { pathname } = new URL(
    input instanceof Request ? input.url : String(input),
    "http://dock.test",
  );
  if (pathname === "/api/v1/projects") return Response.json([remote]);
  if (pathname === "/api/v1/project-ids/1") return Response.json(remote);
  if (pathname === `/api/v1/projects/${remote.name}/overview`)
    return Response.json({ project: remote, environments: [] });
  return Response.json(
    { status: 404, code: "not_found", detail: "Project not found" },
    { status: 404 },
  );
};
const load = await appModules();
const { setOrg } =
  await load<typeof import("../api/client.ts")>("/src/api/client.ts");
const { lastProject, rememberProject } = await load<
  typeof import("../shell/location.ts")
>("/src/shell/location.ts");
const { followProjectRename, reconcileProjectNames } = await load<
  typeof import("./projectRename.ts")
>("/src/data/projectRename.ts");
const { keys } = await load<typeof import("./queries.ts")>(
  "/src/data/queries.ts",
);

/** A tab on a page of the project "shop", whose name on the server is name. */
function open(name: string) {
  remote = { ...project, name };
  requests = 0;
  setOrg("test");
  rememberProject("shop");
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  });
  client.setQueryData(keys.projects, [project]);
  const location = {
    pathname: "/test/shop/production/web",
    searchStr: "?view=logs",
    hash: "tail",
  };
  const visited: string[] = [];
  const router: Parameters<typeof followProjectRename>[1] = {
    state: { location },
    navigate: async ({ href = "", replace }) => {
      assert.equal(replace, true);
      visited.push(href);
      location.pathname = new URL(href, "http://dock.test").pathname;
    },
  };
  const renamed = (from: string, to: string) =>
    followProjectRename(client, router, "test", {
      previous_name: from,
      project: { ...project, name: to },
    });
  return { client, location, renamed, router, visited };
}

test("a rename that arrives twice moves the page and its caches once", async () => {
  const { client, renamed, visited } = open("storefront");
  client.setQueryData<Session>(keys.session, {
    kind: "token",
    name: "scoped",
    scope: "admin",
    project: "shop",
    org: "test",
    operator: false,
  });
  const old = [
    keys.overview("shop"),
    ["data", "shop", "production", "web", "history"],
    ["stats", "service", "shop", "production", "web"],
    ["audit", { project: "shop" }],
  ];
  for (const key of old) client.setQueryData(key, {});
  await Promise.all([
    renamed("shop", "storefront"),
    renamed("shop", "storefront"),
  ]);
  assert.deepEqual(visited, ["/test/storefront/production/web?view=logs#tail"]);
  assert.equal(requests, 1);
  assert.equal(
    client.getQueryData<Session>(keys.session)?.project,
    "storefront",
  );
  assert.equal(lastProject(), "storefront");
  for (const key of old) assert.equal(client.getQueryData(key), undefined);
  assert.equal(client.getQueryData<Project[]>(keys.projects)?.[0]?.id, 1);
});

test("a missed rename is found by ID, and a late one doesn't undo it", async () => {
  const { client, location, renamed, router } = open("final");
  await reconcileProjectNames(client, router, "test");
  assert.equal(location.pathname, "/test/final/production/web");
  await renamed("shop", "storefront");
  assert.equal(location.pathname, "/test/final/production/web");
});

test("a rename overtaken by another goes to the current name", async () => {
  const { location, renamed } = open("latest");
  await renamed("shop", "intermediate");
  assert.equal(location.pathname, "/test/latest/production/web");
});

test("another organization's rename is ignored", async () => {
  const { renamed, visited } = open("shop");
  setOrg("other");
  await renamed("shop", "ignored");
  assert.deepEqual(visited, []);
  assert.equal(requests, 0);
});
