// Paths of a domain on Settings, Domains.
// Run by `pnpm check:unit` (node --test): pure functions, no browser.
import assert from "node:assert/strict";
import { test } from "node:test";
import type { DomainPath, ServiceView } from "../../data/types.ts";
import {
  goesTo,
  normalizePath,
  ownAccess,
  pathAbove,
  pathState,
  pathsTo,
  splitAddress,
  takenDown,
  toName,
} from "./paths.ts";

const path = (path: string, service: string, more = {}): DomainPath => ({
  hostname: "shop.example.com",
  path,
  url: `https://shop.example.com${path}`,
  service,
  running: true,
  strip_prefix: false,
  domain_service: "web",
  domain_status: "active",
  access: "public",
  created_at: "2026-12-01T00:00:00Z",
  ...more,
});

test("a path is kept as the server keeps it", () => {
  for (const typed of ["docs", "/docs/", " /Docs/* ", "docs/*"])
    assert.equal(normalizePath(typed), "/docs");
  assert.equal(normalizePath("/"), "");
  assert.equal(normalizePath("/api/v1"), "/api/v1");
});

test("an address is a hostname, or a hostname and a path", () => {
  assert.deepEqual(splitAddress("https://Shop.example.com/API/"), {
    host: "shop.example.com",
    path: "/api",
  });
  assert.deepEqual(splitAddress("shop.example.com/"), {
    host: "shop.example.com",
    path: "",
  });
  assert.equal(splitAddress(" shop.example.com ").host, "shop.example.com");
});

test("only whole segments put one path under another", () => {
  const paths = [path("/api", "api"), path("/api/admin", "admin")];
  assert.equal(pathAbove("/api/public", paths)?.service, "api");
  assert.equal(pathAbove("/api/admin/users", paths)?.service, "admin");
  assert.equal(pathAbove("/apix", paths), undefined);
  assert.equal(pathAbove("/api", paths), undefined);
});

test("a path says its domain's trouble before its service's state", () => {
  const stopped = {
    service: { status: { state: "stopped", restart_count: 0 } },
  } as ServiceView;
  assert.equal(pathState(path("/api", "api"), stopped).label, "stopped");
  assert.equal(
    pathState(path("/api", "api", { domain_status: "error" }), stopped).label,
    "error",
  );
  assert.equal(
    pathState(
      path("/api", "api", { domain_status: "error", domain_private: true }),
      stopped,
    ).label,
    "needs a certificate",
  );
});

test("protection is named only where it differs", () => {
  assert.equal(ownAccess(path("/api", "api"), "public"), "");
  assert.equal(
    ownAccess(path("/api", "api", { access: "login" }), "public"),
    "asks for a Dock login",
  );
  assert.equal(ownAccess(path("/api", "api"), undefined), "");
});

test("archiving names the other services' paths, not its own", () => {
  const paths = [
    path("/api", "api"),
    path("/api/v1", "web"),
    path("/docs", "docs"),
  ];
  assert.equal(
    takenDown([{ paths } as never], "web"),
    "shop.example.com/api (api) and shop.example.com/docs (docs)",
  );
  assert.equal(takenDown([], "web"), "");
});

test("a path of another project names it, unless you can't see it", () => {
  const here = { project: "shop", environment: "production" };
  const blog = path("/blog", "web", {
    other_project: true,
    project: "blog",
    environment: "live",
  });
  const hidden = path("/news", "", { other_project: true });
  assert.equal(toName(blog), "web in blog");
  assert.equal(toName(hidden), "another project");
  assert.deepEqual(goesTo(blog, here), {
    project: "blog",
    environment: "live",
    service: "web",
  });
  assert.equal(goesTo(hidden, here), undefined);
  assert.equal(goesTo(path("/api", "api"), here)?.project, "shop");
  assert.equal(pathState(hidden, undefined).label, "running");
  const web = {
    service: { name: "web" },
    domains: [{ paths: [path("/api", "api"), blog] }],
  } as ServiceView;
  assert.equal(
    takenDown(web.domains, "web"),
    "shop.example.com/api (api) and shop.example.com/blog (web in blog)",
  );
  const api = { service: { name: "api" }, domains: [], paths: [hidden] };
  assert.deepEqual(
    pathsTo([web, api as unknown as ServiceView], "api").map((p) => p.path),
    ["/api", "/news"],
  );
});
