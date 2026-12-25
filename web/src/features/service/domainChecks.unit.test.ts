// What a domain still needs, and which services run with an old address.
// Run by `pnpm check:unit` (node --test): pure functions, no browser.
import assert from "node:assert/strict";
import { test } from "node:test";
import type { AddressUse, Domain, ServiceView } from "../../data/types.ts";
import { addressUsers, domainChecks, oldAddresses } from "./domainChecks.ts";

const record = {
  type: "A" as const,
  name: "app.example.com",
  value: "203.0.113.10",
};
const domain = (more: Partial<Domain>): Domain => ({
  hostname: "app.example.com",
  url: "https://app.example.com",
  project: "shop",
  environment: "production",
  service: "app",
  generated: false,
  status: "active",
  dns_records: [record],
  created_at: "2026-12-25T10:00:00Z",
  verified: true,
  ...more,
});
const use = (more: Partial<AddressUse>): AddressUse => ({
  service: "app",
  variable: "AUTH_URL",
  of: "app",
  address: "app.example.com",
  current: false,
  stale: true,
  running: "old.example.com",
  ...more,
});
const service = (
  name: string,
  address_uses: AddressUse[],
  domains: Domain[] = [],
) => ({ service: { name }, address_uses, domains }) as unknown as ServiceView;

test("each status says what is done and what is next", () => {
  const checks = (more: Partial<Domain>) => domainChecks(domain(more));
  assert.deepEqual(
    checks({ status: "waiting_for_dns", verification: record }),
    {
      proof: "todo",
      dns: "todo",
      certificate: "later",
    },
  );
  assert.deepEqual(checks({ status: "waiting_for_dns" }), {
    proof: undefined,
    dns: "todo",
    certificate: "later",
  });
  assert.equal(
    checks({ status: "issuing_certificate" }).certificate,
    "running",
  );
  assert.equal(checks({ status: "active" }).certificate, "done");
  assert.equal(
    checks({ url: "http://app.example.com" }).certificate,
    undefined,
  );
});

test("a tunnel's certificate isn't Dock's to get", () => {
  const value = "1234.cfargotunnel.com";
  const cname = { type: "CNAME" as const, name: record.name, value };
  const d = domain({ status: "waiting_for_dns", dns_records: [cname] });
  assert.equal(domainChecks(d).certificate, undefined);
});

test("an error is the certificate's, or DNS's while a record is wrong", () => {
  const failed = (resolved_ips: string[]) =>
    domainChecks(domain({ status: "error", resolved_ips }));
  assert.equal(failed(["203.0.113.10"]).dns, "done");
  assert.equal(failed(["203.0.113.10"]).certificate, "failed");
  assert.equal(failed(["203.0.113.10", "198.51.100.7"]).dns, "failed");
  assert.equal(failed(["203.0.113.10", "198.51.100.7"]).certificate, "later");
});

test("a name at home has its DNS, and lacks only a certificate", () => {
  const home = domain({
    status: "error",
    private: true,
    resolved_ips: ["192.168.1.20"],
  });
  assert.deepEqual(domainChecks(home), {
    proof: undefined,
    dns: "done",
    certificate: "todo",
  });
  const astray = domain({ ...home, status: "waiting_for_dns" });
  assert.equal(domainChecks(astray).dns, "todo");
});

test("old addresses go together by service, and only stale ones count", () => {
  const services = [
    service("app", [use({}), use({ variable: "LINKS" })]),
    service("web", [use({ service: "web", variable: "APP_URL" })]),
    service("api", [use({ service: "api", stale: false })]),
  ];
  const app = {
    service: "app",
    of: "app",
    variables: ["AUTH_URL", "LINKS"],
    running: "old.example.com",
    address: "app.example.com",
  };
  assert.deepEqual(oldAddresses(services, "app"), [
    app,
    { ...app, service: "web", variables: ["APP_URL"] },
  ]);
  assert.deepEqual(oldAddresses(services, "app", true), [app]);
  assert.deepEqual(oldAddresses(services, "web"), []);
});

test("a domain of your own takes over from a generated one", () => {
  const generated = domain({ hostname: "app-x.example.net", generated: true });
  const own = domain({ status: "waiting_for_dns" });
  const uses = [
    use({ address: generated.hostname, current: true, stale: false }),
    use({ service: "new", address: generated.hostname, stale: false }),
  ];
  const services = [service("app", uses, [generated, own])];
  const users = (d: Domain) => addressUsers(services, { service: "app" }, d);
  assert.deepEqual(users(own), {
    now: [],
    next: [],
    later: ["app", "new"],
  });
  assert.deepEqual(users(generated), {
    now: ["app"],
    next: ["new"],
    later: [],
  });
  const kept = domain({ hostname: "first.example.com", status: "error" });
  assert.deepEqual(
    addressUsers(
      [service("app", [use({ address: kept.hostname })], [kept, own])],
      { service: "app" },
      own,
    ).later,
    [],
  );
});
