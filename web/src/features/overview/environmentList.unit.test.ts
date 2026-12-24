// The project page's lines: their order, what starts open, the filter and
// what needs someone. Run by `pnpm check:unit`.
import assert from "node:assert/strict";
import { test } from "node:test";
import type { EnvironmentView, Problem, ServiceView } from "../../data/types";
import {
  type EnvironmentLine,
  factOf,
  firstPulls,
  listEnvironments,
  requestsPerSlot,
} from "./environmentList.ts";
import { countNeeds, needsOf } from "./needs.ts";
import { startOpen } from "./startOpen.ts";

const at = (day: number) => `2026-12-${String(day).padStart(2, "0")}T10:00:00Z`;

const service = (
  environment: string,
  name: string,
  { host = "", data = false, day = 1, more = {} } = {},
) =>
  ({
    service: {
      name,
      environment,
      active_release: 4,
      data_engine: data ? "postgres" : undefined,
      status: { state: "running", restart_count: 0 },
    },
    latest_release: { number: 4, status: "active", created_at: at(day) },
    domains: host ? [{ hostname: host, status: "active" }] : [],
    ...more,
  }) as unknown as ServiceView;

const environment = (
  name: string,
  services: ServiceView[],
  { pull = 0, title = "", created = 1 } = {},
) =>
  ({
    environment: {
      name,
      kind: name === "production" ? "production" : "non_production",
      server_status: "online",
      created_at: at(created),
      preview: pull ? { number: pull, title } : undefined,
    },
    services,
    databases: [],
    archived: [],
    pending_changes: 0,
  }) as unknown as EnvironmentView;

const isData = (s: ServiceView) => !!s.service.data_engine;

const failed = (s: ServiceView): Problem => ({
  kind: "deploy_failed",
  service: s,
  release: { number: 5, error_code: "build_failed" } as never,
});

/** The shop: four services in production and staging, web in each pull request. */
function shop(pulls = 0) {
  const four = (env: string) => [
    service(env, "db", { data: true }),
    service(env, "worker"),
    service(env, "api", { host: `api.${env}.example.com` }),
    service(env, "web", { host: `${env}.example.com` }),
  ];
  return [
    environment("staging", four("staging")),
    environment("production", four("production")),
    ...Array.from({ length: pulls }, (_, i) =>
      environment(
        `pr-${i + 1}`,
        [service(`pr-${i + 1}`, "web", { day: i + 2 })],
        { pull: i + 1, title: `Change ${i + 1}` },
      ),
    ),
  ];
}

const list = (
  environments: EnvironmentView[],
  problems: Problem[] = [],
  more: { text?: string; onlyNeeds?: boolean } = {},
) =>
  listEnvironments({
    environments,
    needs: needsOf(problems, environments),
    isData,
    ...more,
  });

const names = (lines: EnvironmentLine[]) => lines.map((l) => l.name);
const inside = (line: EnvironmentLine | undefined) =>
  line?.services.map((s) => s.view.service.name);

const pick = (envs: EnvironmentView[], env: string, name: string) => {
  const found = envs
    .find((e) => e.environment.name === env)
    ?.services.find((s) => s.service.name === name);
  assert.ok(found);
  return found;
};

test("production comes first, and pull requests newest first after those that need someone", () => {
  const envs = shop(3);
  const { lasting, pulls } = list(envs, [failed(pick(envs, "pr-2", "web"))]);
  assert.deepEqual(names(lasting), ["production", "staging"]);
  assert.deepEqual(names(pulls), ["pr-2", "pr-3", "pr-1"]);
});

test("a pull request not deployed yet is as new as its environment", () => {
  const fresh = service("pr-9", "web", { more: { latest_release: undefined } });
  const envs = [
    ...shop(2),
    environment("pr-9", [fresh], { pull: 9, created: 20 }),
  ];
  assert.deepEqual(names(list(envs).pulls), ["pr-9", "pr-2", "pr-1"]);
});

test("services go from addresses to databases, in trouble first past three", () => {
  const envs = shop();
  const [production] = list(envs).lasting;
  assert.deepEqual(inside(production), ["api", "web", "worker", "db"]);
  const sick = list(envs, [failed(pick(envs, "production", "db"))]).lasting[0];
  assert.deepEqual(inside(sick), ["db", "api", "web", "worker"]);

  const two = [
    environment("production", [
      service("production", "db", { data: true }),
      service("production", "web", { host: "example.com" }),
    ]),
  ];
  const calm = list(two, [failed(pick(two, "production", "db"))]).lasting[0];
  assert.deepEqual(inside(calm), ["web", "db"]);
});

test("production starts open, a small project's other environments too, pull requests never", () => {
  assert.deepEqual([...startOpen(shop(2))], ["production"]);
  assert.deepEqual([...startOpen(shop(2), "pr-1")], ["production", "pr-1"]);
  const small = ["production", "staging", "pr-1"].map((name, i) =>
    environment(name, [service(name, "web")], { pull: i === 2 ? 1 : 0 }),
  );
  assert.deepEqual([...startOpen(small)], ["production", "staging"]);
  const noProduction = shop().slice(0, 1);
  assert.deepEqual([...startOpen(noProduction)], ["staging"]);
});

test("the filter takes a service, an address, a pull request or its title", () => {
  const envs = [...shop(2), environment("empty", [])];
  const found = (text: string) => {
    const { lasting, pulls } = list(envs, [], { text });
    return [...lasting, ...pulls].map((l) => `${l.name}: ${inside(l)}`);
  };
  assert.deepEqual(found(" WORKER "), [
    "production: worker",
    "staging: worker",
  ]);
  assert.deepEqual(found("api.staging.example.com"), ["staging: api"]);
  assert.deepEqual(found("#2"), ["pr-2: web"]);
  assert.deepEqual(found("change 1"), ["pr-1: web"]);
  assert.deepEqual(found("nothing"), []);
  assert.equal(found("").length, 5);
});

test("what needs someone is counted once a service or environment, without what only waits", () => {
  const envs = shop(1);
  const [staging, production] = envs;
  assert.ok(staging && production);
  const db = pick(envs, "production", "db");
  const problems: Problem[] = [
    failed(db),
    { kind: "backup_failed", service: db, backup: {} as never },
    { kind: "staged", environment: production },
    {
      kind: "server_offline",
      environment: { ...staging.environment, server_status: "offline" },
    },
    {
      kind: "server_offline",
      environment: { ...production.environment, server_updating: true },
    },
    {
      kind: "alert",
      alert: { title: "Gone", environment: "pr-77", service: "web" } as never,
    },
  ];
  const needs = needsOf(problems, envs);
  assert.deepEqual(
    needs.map((n) => [n.environment, n.service, n.reason]),
    [
      ["production", "db", "r5 failed to build"],
      ["production", "db", "Latest backup failed"],
      ["staging", undefined, "Its server is offline"],
      ["", undefined, "Gone"],
    ],
  );
  assert.equal(countNeeds(needs), 3);

  const { lasting, pulls } = list(envs, problems, { onlyNeeds: true });
  assert.deepEqual(names(lasting), ["production", "staging"]);
  assert.deepEqual(inside(lasting[0]), ["db"]);
  assert.deepEqual(inside(lasting[1]), []);
  assert.equal(lasting[1]?.allNeeds.length, 1);
  assert.deepEqual(pulls, []);

  // A filter that leaves out the service in trouble still says it's there.
  const web = list(envs, problems, { text: "web" }).lasting[0];
  assert.deepEqual(inside(web), ["web"]);
  assert.equal(web?.allNeeds.length, 2);
});

test("eight pull requests show, one more than that too, and any that is open", () => {
  const shown = (n: number, open = "") =>
    firstPulls(list(shop(n)).pulls, (l) => l.name === open).length;
  assert.equal(shown(8), 8);
  assert.equal(shown(9), 9);
  assert.equal(shown(10), 8);
  assert.equal(shown(10, "pr-1"), 9);
});

test("a row says the deploy's step, then the address, the backup or the release", () => {
  const fact = (s: ServiceView) => {
    const line = list([environment("production", [s])]).lasting[0]?.services[0];
    return line && factOf(line);
  };
  const deploying = { number: 5, status: "building", created_at: at(3) };
  const db = (backup: unknown) =>
    service("production", "db", { data: true, more: { backup } });
  assert.equal(
    fact(
      service("production", "web", {
        host: "example.com",
        more: { deploying },
      }),
    ),
    "r5 building the image, r4 keeps serving",
  );
  assert.equal(
    fact(service("production", "web", { host: "example.com" })),
    "example.com",
  );
  assert.equal(fact(service("production", "worker")), "r4");
  assert.equal(fact(db(undefined)), "no backups");
  assert.match(
    fact(db({ status: "succeeded", finished_at: at(1) })) ?? "",
    /^backup .+ ago$/,
  );
  assert.equal(fact(db({ status: "failed", started_at: at(1) })), "r4");
});

test("a graph has the last day's requests, and is none when nobody came", () => {
  const now = Date.parse(at(10));
  const hoursAgo = (h: number) => new Date(now - h * 3_600_000).toISOString();
  const points = [
    { time: hoursAgo(25), requests: 9 },
    { time: hoursAgo(23), requests: 1 },
    { time: hoursAgo(1), requests: 2 },
    { time: hoursAgo(0), requests: 3 },
  ];
  assert.deepEqual(requestsPerSlot(points, 4, now), [1, 0, 0, 5]);
  assert.equal(requestsPerSlot(points.slice(0, 1), 4, now), undefined);
  assert.equal(requestsPerSlot([], 4, now), undefined);
});
