import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { createServer, type ViteDevServer } from "vite";
import type { LiveEvent, ProjectOverview } from "./types.ts";

// Vite loads live.ts, which imports as the app does and needs a page.
let vite: ViteDevServer;
let applyLiveEvent: typeof import("./live.ts").applyLiveEvent;
let eventsMissed: typeof import("./soon.ts").eventsMissed;

before(async () => {
  const storage = { getItem: () => null, setItem() {}, removeItem() {} };
  const location = new URL("http://dock.test/");
  Object.assign(globalThis, { location, localStorage: storage });
  Object.assign(globalThis, { window: globalThis });
  vite = await createServer({
    configFile: false,
    appType: "custom",
    logLevel: "error",
    optimizeDeps: { noDiscovery: true },
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
  });
  ({ applyLiveEvent } = await vite.ssrLoadModule("/src/data/live.ts"));
  ({ eventsMissed } = await vite.ssrLoadModule("/src/data/soon.ts"));
});
after(() => vite?.close());

const release = (number: number, status: string) => ({ number, status });
const overview = {
  environments: [
    {
      environment: { name: "production" },
      services: [
        {
          service: { name: "web" },
          domains: [],
          active_release: release(1, "active"),
          latest_release: release(2, "building"),
          deploying: release(2, "building"),
        },
      ],
    },
  ],
};
const live = {
  type: "release",
  time: "2026-12-25T10:00:00Z",
  project: "shop",
  environment: "production",
  service: "web",
  release: release(2, "active"),
} as LiveEvent;

for (const [answer, end] of [
  ["answers from before it", (done: () => void) => done()],
  ["fails", (_: () => void, fail: () => void) => fail()],
] as const)
  test(`a release goes live during a read of the overview that ${answer}`, async () => {
    const client = new QueryClient();
    const queryKey = ["project", "shop", "overview"];
    let reads = 0;
    let finish = () => {};
    const stop = new QueryObserver(client, {
      queryKey,
      retry: false,
      initialData: overview,
      staleTime: Number.POSITIVE_INFINITY,
      queryFn: () => {
        reads++;
        return new Promise<typeof overview>((done, fail) => {
          finish = () => end(() => done(structuredClone(overview)), fail);
        });
      },
    }).subscribe(() => {});
    const read = client.invalidateQueries({ queryKey });
    applyLiveEvent(client, live);
    finish();
    await read;
    const service =
      client.getQueryData<ProjectOverview>(queryKey)?.environments[0]
        ?.services[0];
    assert.equal(service?.active_release?.number, 2);
    assert.equal(service?.deploying, undefined);
    assert.equal(reads, 1);
    stop();
    client.clear();
  });

test("a release goes live while the connection is lost", async () => {
  const client = new QueryClient();
  const queryKey = ["project", "shop", "overview"];
  const answers: ((answer: typeof overview) => void)[] = [];
  const stop = new QueryObserver(client, {
    queryKey,
    initialData: overview,
    staleTime: Number.POSITIVE_INFINITY,
    queryFn: () => new Promise<typeof overview>((done) => answers.push(done)),
  }).subscribe(() => {});
  void client.invalidateQueries({ queryKey });
  applyLiveEvent(client, {
    ...live,
    release: release(2, "starting"),
  } as LiveEvent);

  eventsMissed();
  const read = client.invalidateQueries();
  const after = structuredClone(overview);
  Object.assign(after.environments[0]?.services[0] ?? {}, {
    active_release: release(2, "active"),
    latest_release: release(2, "active"),
    deploying: undefined,
  });
  answers[1]?.(after);
  await read;
  const service =
    client.getQueryData<ProjectOverview>(queryKey)?.environments[0]
      ?.services[0];
  assert.equal(service?.deploying, undefined);
  assert.equal(service?.active_release?.number, 2);
  stop();
  client.clear();
});
