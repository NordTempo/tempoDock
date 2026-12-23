// What a service's Overview draws around it. Run by `pnpm check:unit`.
import assert from "node:assert/strict";
import { test } from "node:test";
import type { ServiceLink, ServiceView } from "../../data/types";
import { around, curves, mostRows, type Side } from "./around.ts";

const service = (name: string, hostnames: string[] = []) =>
  ({
    service: { name },
    domains: hostnames.map((hostname) => ({ hostname })),
  }) as unknown as ServiceView;

const link = (from: string | undefined, to: string, ...variables: string[]) =>
  ({ from, to, variables }) satisfies ServiceLink;

const keys = (side: Side) => side.rows.map((r) => r.key);
const many = (n: number, name: string) =>
  Array.from({ length: n }, (_, i) => `${name}${i}`);

test("domains and users are left of a service, what it uses is right", () => {
  const api = service("api", ["api.example.com"]);
  const { left, right, shared } = around(
    api,
    [api, service("web"), service("db"), service("mailer")],
    [
      link("web", "api", "API_URL"),
      link("api", "db", "DATABASE_URL"),
      link("mailer", "db", "DATABASE_URL"),
      link("api", "gone", "OLD_URL"),
      link(undefined, "db", "SHARED_DB"),
    ],
  );
  assert.deepEqual(keys(left), ["domain api.example.com", "service web"]);
  assert.deepEqual(keys(right), ["service db"]);
  assert.equal(shared, "Shared variables point at db (SHARED_DB).");
});

test("the sentence on shared variables counts past three services", () => {
  const { shared } = around(
    service("api"),
    [],
    many(5, "s").map((s) => link(undefined, s, "URL")),
  );
  assert.equal(
    shared,
    "Shared variables point at s0 (URL), s1 (URL), s2 (URL) and 2 more.",
  );
});

test("without room for all, domains make way for services", () => {
  const users = many(3, "user");
  const api = service("api", many(9, "d"));
  const { left } = around(
    api,
    users.map((u) => service(u)),
    users.map((u) => link(u, "api", "API_URL")),
  );
  assert.equal(left.rows.length, mostRows);
  assert.deepEqual(keys(left).slice(-4), [
    ...users.map((u) => `service ${u}`),
    "more",
  ]);
  assert.deepEqual(left.more, { count: 5, domains: true });
});

test("many users keep one domain, and the count is not only domains", () => {
  const users = many(12, "user");
  const { left } = around(
    service("api", ["a", "b"]),
    users.map((u) => service(u)),
    users.map((u) => link(u, "api", "API_URL")),
  );
  assert.equal(left.rows.length, mostRows);
  assert.equal(keys(left)[0], "domain a");
  assert.deepEqual(left.more, { count: 7, domains: false });
});

test("lines end in the middle of the side with fewer rows", () => {
  assert.deepEqual(curves(2, 1, 3), [
    "M0 33.5C50 33.5 50 50.5 100 50.5",
    "M0 67.5C50 67.5 50 50.5 100 50.5",
  ]);
});
