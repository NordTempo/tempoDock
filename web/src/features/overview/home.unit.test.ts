// What the Projects page shows of each project: which need someone, the
// order and filter, and the services a card and a line draw. Run by
// `pnpm check:unit`.
import assert from "node:assert/strict";
import { test } from "node:test";
import type { EnvironmentView, ServiceView } from "../../data/types";
import type { Alert } from "../alerts/data";
import {
  chain,
  type HomeProject,
  homeProject,
  matches,
  smallMap,
  sortProjects,
} from "./home.ts";

const service = (
  environment: string,
  name: string,
  more: {
    /** Active ones; `pending` hold those that aren't yet. */
    hostnames?: string[];
    pending?: string[];
    at?: string;
    crashed?: boolean;
  } = {},
) =>
  ({
    service: {
      project: "shop",
      environment,
      name,
      status: { state: more.crashed ? "crashed" : "running" },
    },
    latest_release: more.at ? { created_at: more.at } : undefined,
    domains: [
      ...(more.pending ?? []).map((hostname) => ({
        hostname,
        status: "pending",
      })),
      ...(more.hostnames ?? []).map((hostname) => ({
        hostname,
        status: "active",
      })),
    ],
  }) as unknown as ServiceView;

const env = (name: string, services: ServiceView[]) =>
  ({ environment: { name }, services }) as unknown as EnvironmentView;

const alert = (
  title: string,
  at: Partial<Pick<Alert, "kind" | "environment" | "service">> = {},
) => ({ title, project: "shop", ...at }) as Alert;

const project = (
  name: string,
  environments: EnvironmentView[],
  alerts: Alert[] = [],
) =>
  homeProject({
    overview: {
      project: { name },
      environments,
    } as unknown as HomeProject["overview"],
    environment: environments.at(-1),
    alerts,
    failure: (s) =>
      s.service.status.state === "crashed"
        ? { how: "crashed, exit 1", alert: "crash_loop" }
        : undefined,
  });

const names = (ps: readonly HomeProject[]) => ps.map((p) => p.name);

test("only the shown environment's services are in trouble on the map", () => {
  const p = project(
    "shop",
    [
      env("staging", [service("staging", "db")]),
      env("production", [
        service("production", "web"),
        service("production", "db"),
      ]),
    ],
    [
      alert("Restore drill of staging/db failed", {
        environment: "staging",
        service: "db",
      }),
      alert("web keeps restarting", {
        environment: "production",
        service: "web",
      }),
    ],
  );
  assert.deepEqual([...p.trouble], ["web"]);
  assert.equal(p.needs.length, 2);
});

test("a crashed service counts before its alert opens, and once after", () => {
  const envs = [
    env("production", [service("production", "web", { crashed: true })]),
  ];
  const before = project("shop", envs);
  assert.deepEqual(before.needs, ["production/web: crashed, exit 1"]);
  assert.deepEqual([...before.trouble], ["web"]);
  assert.deepEqual(before.failing, {
    project: "shop",
    environment: "production",
    service: "web",
  });
  for (const kind of ["backup_failed", "unhealthy"] as const) {
    const other = alert(`shop/production/web: ${kind}`, {
      kind,
      environment: "production",
      service: "web",
    });
    const beside = project("shop", envs, [other]);
    assert.equal(beside.failing?.service, "web", kind);
    assert.equal(beside.needs.length, 2, kind);
  }
  const after = project("shop", envs, [
    alert("shop/production/web crashed", {
      kind: "crash_loop",
      environment: "production",
      service: "web",
    }),
  ]);
  assert.deepEqual(after.needs, ["production/web crashed"]);
  assert.equal(after.failing, undefined);
});

test("the address is the shortest hostname and its service", () => {
  const p = project("shop", [
    env("production", [
      service("production", "api", { hostnames: ["api.shop.example.com"] }),
      service("production", "web", {
        pending: ["shop.io"],
        hostnames: ["www.shop.example.com", "shop.example.com"],
      }),
    ]),
  ]);
  assert.deepEqual(p.address, { service: "web", hostname: "shop.example.com" });
  const waiting = project("shop", [
    env("production", [
      service("production", "web", {
        pending: ["www.shop.example.com", "shop.example.com"],
      }),
    ]),
  ]);
  assert.equal(waiting.address?.hostname, "shop.example.com");
});

test("a project without environments or deploys is calm", () => {
  const p = project("empty", []);
  assert.deepEqual(p.needs, []);
  assert.equal(p.address, undefined);
  assert.equal(p.last, 0);
});

test("those that need someone come first, each group by name", () => {
  const deployed = (name: string, at: string, alerts: Alert[] = []) =>
    project(
      name,
      [env("production", [service("production", "web", { at })])],
      alerts,
    );
  const ps = [
    deployed("blog", "2026-12-20T10:00:00Z"),
    deployed("wiki", "2026-12-22T10:00:00Z", [alert("x")]),
    deployed("atlas", "2026-12-21T10:00:00Z"),
    deployed("shop", "2026-12-19T10:00:00Z", [alert("y")]),
  ];
  const sorted = (sort: Parameters<typeof sortProjects>[1]) =>
    names(sortProjects(ps, sort, new Map([["shop", 40]])));
  assert.deepEqual(sorted("needs"), ["shop", "wiki", "atlas", "blog"]);
  assert.deepEqual(sorted("name"), ["atlas", "blog", "shop", "wiki"]);
  assert.deepEqual(sorted("deploy"), ["wiki", "atlas", "blog", "shop"]);
  assert.deepEqual(sorted("traffic"), ["shop", "atlas", "blog", "wiki"]);
});

test("the filter finds a project, a service or an address in any environment", () => {
  const p = project("shop", [
    env("staging", [
      service("staging", "web", { hostnames: ["try.example.com"] }),
    ]),
    env("production", [service("production", "checkout")]),
  ]);
  for (const text of ["SHO", "checkout", "try.exa", ""])
    assert.ok(matches(p, text), text);
  assert.ok(!matches(p, "zzz"));
});

const at = (name: string, front = false) => ({ name, front, data: false });
const calm = new Set<string>();
const uses = (from: string, to: string) => ({ from, to });

test("past three services: trouble first, then an address, and how many more", () => {
  const services = [
    at("worker"),
    at("mail"),
    at("web", true),
    at("api", true),
    at("db"),
  ];
  const { layout, more } = smallMap({
    services,
    links: [uses("web", "api"), uses("api", "worker"), uses("mail", "db")],
    trouble: new Set(["db"]),
    site: "web",
  });
  assert.deepEqual([...layout.places.keys()], ["db", "web", "api"]);
  assert.equal(more, 2);
  // web only uses api, which is drawn: no line to the rest.
  assert.deepEqual(
    layout.lines.map((l) => l.from),
    ["db", "api"],
  );
});

test("three services are all drawn, with only the lines that exist", () => {
  const { layout, more } = smallMap({
    services: [at("db"), at("web", true), at("worker")],
    links: [uses("web", "db")],
    trouble: calm,
    site: "web",
  });
  assert.equal(more, 0);
  assert.deepEqual(
    layout.lines.map((l) => [l.from, l.to]),
    [["web", "db"]],
  );
});

test("a line of services joins only linked neighbours, and shows every link it can", () => {
  const services = [at("web", true), at("worker"), at("db")];
  const joined = (links: ReturnType<typeof uses>[]) =>
    chain({ services, links, trouble: calm, site: "web" }).names.map(
      (n) => `${n.joined ? "-" : " "}${n.name}`,
    );
  assert.deepEqual(joined([uses("web", "db"), uses("worker", "db")]), [
    "-web",
    "-db",
    "-worker",
  ]);
  assert.deepEqual(joined([uses("web", "db")]), ["-web", "-db", " worker"]);
  assert.deepEqual(joined([]), ["-web", " worker", " db"]);
});

test("a line past three services names two, those in trouble first", () => {
  const { names: shown, more } = chain({
    services: [at("web", true), at("api"), at("worker"), at("db")],
    links: [uses("web", "db")],
    trouble: new Set(["db"]),
    site: "web",
  });
  assert.deepEqual(
    shown.map((n) => n.name),
    ["db", "web"],
  );
  assert.equal(more, 2);
});
