/**
 * What people do in Dock's UI, done in a real Chrome with the mouse and
 * keyboard on a throwaway seeded Dock (lib/daemon.ts, fake runtime), and
 * checked in the API afterwards: a click that does nothing, or the wrong
 * thing, fails. shots.ts --check only looks at pages.
 *
 *   node web/scripts/flows.ts              # every flow
 *   node web/scripts/flows.ts rollback     # the ones named
 *   node web/scripts/flows.ts --ui built   # the UI in web/dist (CI)
 *
 * One ok or FAIL line per flow; exit 1 on any FAIL. A failed flow leaves
 * a screenshot in .data/flows and prints the page as shots.ts --check
 * does.
 */
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { parseArgs } from "node:util";
import createClient from "openapi-fetch";
import type { paths } from "../src/api/schema.d.ts";
import { closeBrowsers, evaluate, Page } from "./lib/browser.ts";
import { type AxNode, findings, outline, type Target } from "./lib/check.ts";
import { boot, killOwned, repo, seedOrg, tempRoot } from "./lib/daemon.ts";

const button = (name: string | RegExp, within?: string): Target => ({
  role: "button",
  name,
  in: within,
});
const field = (name: string | RegExp, within?: string): Target => ({
  role: "textbox",
  name,
  in: within,
});
const menuitem = (name: string | RegExp): Target => ({
  role: "menuitem",
  name,
});

const shop = { project: "shop", environment: "production" };

/**
 * Runs in the page before its scripts: `workers` are the shared workers it
 * asked for, which say only what the flow makes them; `silence()` ends the
 * minute a tab waits for a word; orgReads counts one read; /me is whoever sessionStorage's `me` says.
 */
const playWorker = `() => {
  sessionStorage.setItem("loads", Number(sessionStorage.getItem("loads")) + 1);
  window.workers = [];
  window.orgReads = 0;
  window.SharedWorker = class {
    port = { postMessage() {}, close() {} };
    constructor(url, { name }) {
      this.name = name;
      workers.push(this);
    }
  };
  const { setTimeout, fetch } = window;
  window.setTimeout = (f, ms, ...args) => {
    if (ms === 60_000) window.silence = () => f(...args);
    return setTimeout(f, ms, ...args);
  };
  window.fetch = async (...args) => {
    const res = await fetch(...args);
    if (res.url.endsWith("/api/v1/orgs")) orgReads++;
    const name = sessionStorage.getItem("me");
    if (!name || !res.url.endsWith("/api/v1/me")) return res;
    return Response.json({ ...(await res.json()), name });
  };
}`;

/**
 * The flows, by name. Each keeps to a service or list of its own, so any
 * of them runs alone or in any order. Add one for a new thing people do:
 * act through page, wait for the API to say it happened, and for the
 * page to say so in words it shows only then.
 */
const flows: Record<string, (page: Page) => Promise<void>> = {
  async "create-project"(page) {
    await open(page, "/acme");
    await page.click(button("New project"));
    await page.fill(field("Name"), "flows");
    await page.click({ role: "checkbox", name: /^staging/ });
    await page.click(button(/^Create project/));
    await page.sees("No services in production yet.");
    await until("the project has both environments", async () => {
      const { data } = await api.GET(
        "/api/v1/projects/{project}/environments",
        { params: { path: { project: "flows" } } },
      );
      return (
        data
          ?.map((e) => e.name)
          .sort()
          .join() === "production,staging"
      );
    });
  },

  async "new-project-refused"(page) {
    await api.POST("/api/v1/projects", { body: { name: "flows-old" } });
    await api.POST("/api/v1/projects/{project}/archive", {
      params: { path: { project: "flows-old" } },
    });
    await open(page, "/acme");
    await page.click(button("New project"));
    await page.click({ role: "radio", name: "Template" });
    await page.fill(field("Name"), "flows-old");
    await page.sees("An archived project is named flows-old.");
    await page.fill(field("Name"), "main");
    await page.click({ role: "option", name: /^Apprise API/ });
    await page.fill(field("Admin password"), "flows-password");
    await page.click(button(/^Create \w+/));
    await page.sees("a shared database is named main; pick another name");
    await page.fill(field("Name"), "flows-app-2");
    await page.fill(field("Domain"), "shop.example.com");
    await page.click(button(/^Create \w+/));
    await page.sees("give apprise another hostname");
    const { data } = await api.GET("/api/v1/projects");
    if (data?.some((p) => p.name === "flows-app-2"))
      throw new Error("a refused template left its project behind");
    await page.fill(field("Domain"), "flows-apprise.example.com");
    await page.click(button(/^Create \w+/));
    await until("the project has its service", async () => {
      const { data } = await api.GET(
        "/api/v1/projects/{project}/environments/{environment}/services",
        {
          params: {
            path: { project: "flows-app-2", environment: "production" },
          },
        },
      );
      return data?.length === 1;
    });
    await page.sees({ role: "link", name: /^flows-apprise.example.com/ });
  },

  async "create-environment"(page) {
    await open(page, "/acme/docs");
    await page.click(button("New"));
    await page.click(menuitem(/^Environment/));
    await page.click(button(/^Create environment/));
    await until("docs has staging", async () => {
      const { data } = await api.GET(
        "/api/v1/projects/{project}/environments",
        { params: { path: { project: "docs" } } },
      );
      return data?.some((e) => e.name === "staging");
    });
  },

  async deploy(page) {
    const path = {
      project: "docs",
      environment: "production",
      service: "web",
    };
    await open(page, "/acme/docs/production/web");
    await page.click(button("Deploy it"));
    await page.fill(field("Image"), "nginx:1.28");
    await page.click(button("Deploy image"));
    await until("nginx:1.28 is live", async () => {
      const release = (await releases(path))[0];
      return release?.image_ref === "nginx:1.28" && release.status === "active";
    });
    await page.click(button("Close"));
    await page.sees({ role: "image", name: "running" });
  },

  async rollback(page) {
    const path = { ...shop, service: "api" };
    const [live, before] = await releases(path);
    if (!live || !before) throw new Error("the seed has no earlier release");
    await open(page, "/acme/shop/production/api");
    await page.click(button("More actions"));
    await page.click(
      menuitem(new RegExp(`^Roll back to r${before.number}\\b`)),
    );
    await page.click(button(`Roll back to r${before.number}`));
    await until(`${before.image_ref} is live again`, async () => {
      const [now] = await releases(path);
      return (
        now?.number === live.number + 1 &&
        now.status === "active" &&
        now.image_ref === before.image_ref
      );
    });
    await page.sees(`r${live.number + 1} is serving`);
  },

  async variables(page) {
    const path = { ...shop, service: "worker" };
    const [live] = await releases(path);
    await open(page, "/acme/shop/production/worker/variables");
    await page.fill(field("New variable, NAME=value"), "FLOW=on");
    await page.enter();
    await page.sees("FLOW");
    await page.click(button(/^\d+ to apply/));
    await page.click(button(/^Apply\b/, "Changes waiting to apply"));
    await until("a new release has the variable", async () => {
      const [now] = await releases(path);
      return (
        now?.number !== live?.number &&
        now?.status === "active" &&
        now.config?.variable_keys?.includes("FLOW")
      );
    });
    await page.sees("Applied.");
  },

  async "pasted-lines"(page) {
    await open(page, "/acme/shop/production/worker/variables");
    const paste = async (text: string) => {
      await evaluate(
        page.cdp,
        `navigator.clipboard.writeText(${JSON.stringify(text)})`,
      );
      await page.cdp.send("Input.dispatchKeyEvent", {
        type: "keyDown",
        key: "v",
        code: "KeyV",
        commands: ["paste"],
      });
    };
    await page.cdp.send("Browser.grantPermissions", {
      origin: base,
      permissions: ["clipboardReadWrite", "clipboardSanitizedWrite"],
    });
    const line = field("New variable, NAME=value");
    await page.fill(line, "PASTED_KEY=");
    await paste("'-----BEGIN KEY-----\nabcd==\n-----END KEY-----'");
    await page.sees(button("Stage 1 variable for worker"));
    await page.cdp.send("Input.insertText", { text: "\nTYPED=1" });
    await page.sees(button("Stage 2 variables for worker"));
    await page.click(line);
    await paste("PASTED_A=1\nPASTED_B=2\n");
    await page.sees(button("Stage 4 variables for worker"));
    await page.click(button("Cancel"));
    await page.click(line);
    await paste("PASTED_A=1\n");
    const typed = await evaluate(page.cdp, "document.activeElement.value");
    if (typed !== "PASTED_A=1") throw new Error(`the line holds ${typed}`);
  },

  async setting(page) {
    await open(page, "/acme/shop/staging/web/settings");
    await page.click(button("Running"));
    await page.click(button(/^Edit memory/));
    await page.fill(field(/memory/i), "768");
    await page.click(button("Save"));
    await until("the memory limit waits for Apply", async () => {
      const { data } = await api.GET(
        "/api/v1/projects/{project}/environments/{environment}/changes",
        {
          params: { path: { project: "shop", environment: "staging" } },
        },
      );
      return data?.settings?.some(
        (c) => c.field === "memory_mb" && c.new === "768",
      );
    });
    await page.click(button("Running"));
    await page.sees("waits for Apply");

    const search: Target = { role: "combobox", name: /search/i };
    for (const query of ["start command", "health check"]) {
      await page.click(button(/^Search/));
      await page.fill(search, query);
      await page.enter();
      await page.sees(field(new RegExp(query, "i")));
      await until(`the ${query} can be typed at once`, () =>
        evaluate<boolean>(
          page.cdp,
          `!!document.activeElement?.matches('form[aria-label^="Edit" i] input')`,
        ),
      );
      await page.click(button("Cancel"));
    }

    // A draft survives the next search, and searching for it returns to it.
    const find = async (query: string) => {
      await page.click(button(/^Search/));
      await page.fill(search, query);
      await page.sees({ role: "option", name: new RegExp(`^${query}`, "i") });
      await page.enter();
    };
    const typing = (value: string) =>
      until(`"${value}" is being typed`, () =>
        evaluate<boolean>(
          page.cdp,
          `document.activeElement?.matches("form input") && document.activeElement.value === ${JSON.stringify(value)}`,
        ),
      );
    await open(page, "/acme/shop/production/db/settings");
    await find("dockerfile");
    await typing("");
    await page.cdp.send("Input.insertText", { text: "db.Dockerfile" });
    await find("dockerfile");
    await typing("db.Dockerfile");
    await find("health check");
    await typing("");
    await find("dockerfile");
    await typing("db.Dockerfile");

    await open(page, "/acme/shop/staging/web/settings#domains");
    const add = button(/^Add domain/);
    await page.sees(add);
    await page.click(button("Domains"));
    await until("a closed section leaves the address", () =>
      evaluate<boolean>(page.cdp, `location.hash === ""`),
    );
    await evaluate(page.cdp, `location.hash = "domains"`);
    await page.sees(add);
  },

  async domain(page) {
    await open(page, "/acme/shop/staging/web/settings#domains");
    await page.click(button(/^Add domain/));
    await page.fill(field("Hostname"), "flows.example.com");
    await page.click(button(/^Add flows.example.com/));
    await until("the domain is the service's", async () => {
      const { data } = await api.GET(
        "/api/v1/projects/{project}/environments/{environment}/services/{service}/domains",
        {
          params: {
            path: { project: "shop", environment: "staging", service: "web" },
          },
        },
      );
      return data?.some((d) => d.hostname === "flows.example.com");
    });
    await page.sees({ role: "link", name: /^flows.example.com/ });
  },

  async "old-address"(page) {
    const env = { project: "flows-address", environment: "production" };
    const path = { ...env, service: "app" };
    const base =
      "/api/v1/projects/{project}/environments/{environment}/services/{service}";
    await api.POST("/api/v1/projects", { body: { name: env.project } });
    await api.POST(
      "/api/v1/projects/{project}/environments/{environment}/services",
      { params: { path: env }, body: { name: "app", image: "app:1" } },
    );
    const domain = (hostname: string) =>
      api.POST(`${base}/domains`, { params: { path }, body: { hostname } });
    await domain("flows-old.example.com");
    await api.PATCH(
      "/api/v1/projects/{project}/environments/{environment}/variables",
      {
        params: { path: env },
        body: {
          service: "app",
          set: { AUTH_URL: `https://\${{app.DOCK_PUBLIC_DOMAIN}}` },
        },
      },
    );
    await api.POST(`${base}/releases`, { params: { path }, body: {} });
    const live = async () => (await releases(path))[0];
    await until("app is live", async () => (await live())?.status === "active");
    await open(page, "/acme/flows-address/production/app/settings#domains");
    await page.click(button("flows-old.example.com actions"));
    await page.click(menuitem("Remove flows-old.example.com…"));
    await page.sees("which fails while no domain is left");
    await page.click(button("Remove flows-old.example.com"));
    await page.sees("app has no domain left");
    await domain("flows-new.example.com");
    await page.sees("needs a deploy");
    await page.click(button("Redeploy app"));
    await until("the same image runs with the new address", async () => {
      const release = await live();
      return (
        release?.number === 2 &&
        release.status === "active" &&
        release.image_ref === "app:1"
      );
    });
    await page.sees({ role: "link", name: /^flows-new.example.com/ });
  },

  async path(page) {
    const goes = async (service: string, env = shop) => {
      const { data } = await api.GET(
        "/api/v1/projects/{project}/environments/{environment}/services/{service}/paths",
        { params: { path: { ...env, service } } },
      );
      if (!data) throw new Error(`the paths of ${service} can't be read`);
      return data.find((p) => p.path === "/flows");
    };
    await open(page, "/acme/shop/production/web/settings#domains");
    await page.click(button("Add path to shop.example.com"));
    await page.fill(field("Path"), "/Flows/*");
    await page.choose(
      { role: "combobox", name: "Goes to" },
      "shop/production/api",
    );
    await page.click(button("Add path", "Add a path to shop.example.com"));
    await until("the path goes to api", async () => !!(await goes("api")));

    await open(page, "/acme/shop/production/api/settings#domains");
    await page.click(button("shop.example.com/flows actions"));
    await page.click(menuitem("Change /flows…"));
    await page.click({ role: "checkbox", name: /^Remove \/flows before/ });
    await page.click(button("Save"));
    await until(
      "api gets it without /flows",
      async () => (await goes("api"))?.strip_prefix,
    );

    await page.settled();
    await page.click(button("shop.example.com/flows actions"));
    await page.click(menuitem("Remove /flows…"));
    await page.click(button("Remove shop.example.com/flows"));
    await until("the path is gone", async () => !(await goes("api")));

    await open(page, "/acme/shop/production/worker/settings#domains");
    await page.click(button(/^Add domain or path/));
    await page.fill(field("Hostname"), "https://shop.example.com/flows/");
    await page.click(button(/^Add shop.example.com\/flows/));
    await until(
      "the path goes to worker",
      async () => !!(await goes("worker")),
    );

    await open(page, "/acme/shop/production/web/settings#domains");
    await page.click(button("shop.example.com/flows actions"));
    await page.click(menuitem("Change /flows…"));
    await page.choose(
      { role: "combobox", name: "Goes to" },
      "blog/production/ghost",
    );
    await page.click(button("Move /flows to ghost"));
    const ghost = { project: "blog", environment: "production" };
    await until(
      "the path goes to the blog",
      async () => !!(await goes("ghost", ghost)),
    );

    await open(page, "/acme/blog/production/ghost/settings#domains");
    await page.click(button("shop.example.com/flows actions"));
    await page.click(menuitem("Remove /flows…"));
    await page.click(button("Remove shop.example.com/flows"));
    await until(
      "the blog's path is gone",
      async () => !(await goes("ghost", ghost)),
    );
  },

  async "monitor-views"(page) {
    const tab = (name: string): Target => ({
      role: "link",
      name: new RegExp(`^${name}`),
      in: "Monitor",
    });
    /** How tall the charts and the tabs under them are. */
    const height = async () => {
      await page.settled();
      return evaluate<number>(
        page.cdp,
        `document.querySelector('nav[aria-label="Monitor"]').parentElement.parentElement.offsetHeight`,
      );
    };
    const charts: Target = { role: "slider", name: /^Time/ };
    await open(page, "/acme/shop/production/web/monitor");
    await page.sees(charts);
    const before = await height();
    for (const [view, shows] of [
      ["Requests", "No requests in the last 3 hours"],
      ["Traces", "Traces need tracing"],
      ["Errors", "Show resolved and ignored issues"],
      ["Resources", "CPU and memory"],
      ["Outgoing", "Outgoing requests need tracing"],
    ] as const) {
      await page.click(tab(view));
      await page.sees(shows);
      const now = await height();
      if (now !== before)
        throw new Error(`${view} moves the tabs ${now - before}px`);
      await page.sees(charts);
    }
    await page.click(button("24h"));
    await page.sees("Last 24 hours");
    await page.click(charts);
    await page.enter();
    await page.sees(button("Show all 24h"));
  },

  async "stop-start"(page) {
    const path = { ...shop, service: "cache" };
    const stopped = async () => !!(await service(path)).stopped_at;
    await open(page, "/acme/shop/production/cache");
    await page.click(button("More actions"));
    await page.click(menuitem("Stop"));
    await page.click(button("Stop cache"));
    await until("cache is stopped", stopped);
    await page.click(button(/^Start/));
    await until("cache runs again", async () => !(await stopped()));
    await page.sees({ role: "image", name: "running" });
  },

  async "run-command"(page) {
    await open(page, "/acme/shop/production/db/run");
    await page.fill(field("Command"), "echo flows");
    await page.click(button("Run"));
    await until("the command ran", async () => {
      const { data } = await api.GET(
        "/api/v1/projects/{project}/environments/{environment}/services/{service}/runs",
        { params: { path: { ...shop, service: "db" } } },
      );
      return data?.some(
        (r) => r.command === "echo flows" && r.status === "succeeded",
      );
    });
    await page.sees("echo flows");
  },

  async "job-name"(page) {
    const jobs = async () => {
      const { data } = await api.GET(
        "/api/v1/projects/{project}/environments/{environment}/services/{service}/jobs",
        { params: { path: { ...shop, service: "api" } } },
      );
      return data ?? [];
    };
    const add = async (name: string, command: string) => {
      await page.fill(field("Job name"), name);
      await page.fill(field("Command"), command);
    };
    await open(page, "/acme/shop/production/api/run");
    await page.click({ role: "radio", name: "On a schedule" });
    await add("flows-nightly", "echo first");
    await page.click(button("Add job"));
    await until("the job exists", async () =>
      (await jobs()).some((j) => j.name === "flows-nightly"),
    );
    await add("flows-nightly", "echo second");
    await page.sees("flows-nightly exists already; edit it under Scheduled");
    await page.enter();
    await add("flows-weekly", "echo third");
    await page.click(button("Add job"));
    await until("the free name is taken instead", async () =>
      (await jobs()).some((j) => j.name === "flows-weekly"),
    );
    const kept = (await jobs()).find((j) => j.name === "flows-nightly");
    if (kept?.command !== "echo first")
      throw new Error("the form replaced a job");
  },

  async "rename-site"(page) {
    const env = { project: "flows-site", environment: "production" };
    await api.POST("/api/v1/projects", { body: { name: env.project } });
    await api.POST(
      "/api/v1/projects/{project}/environments/{environment}/services",
      { params: { path: env }, body: { name: "app", image: "app:1" } },
    );
    const { data: site } = await api.PUT(
      "/api/v1/projects/{project}/environments/{environment}/services/{service}/analytics",
      { params: { path: { ...env, service: "app" } } },
    );
    if (!site) throw new Error("the service isn't counted");
    await open(page, `/acme/analytics/flows-site/${site.name}/settings`);
    await page.click(button("Edit name"));
    await page.fill(field("Name"), "flows-new");
    await page.click(button("Save"));
    await until("the page is the renamed site's", () =>
      evaluate<boolean>(
        page.cdp,
        `location.pathname === "/acme/analytics/flows-site/flows-new/settings"`,
      ),
    );
    await page.sees(button("Edit name"));
  },

  async token(page) {
    await open(page, "/acme/settings/tokens");
    await page.click(button(/^Create token/));
    await page.fill(field("Name"), "flows");
    await page.click(button("Create token", "Create token"));
    await until("the token exists, for deploys", async () => {
      const { data } = await api.GET("/api/v1/tokens");
      return data?.some((t) => t.name === "flows" && t.scope === "deploy");
    });
    await page.sees("Created flows");
  },

  async invite(page) {
    await open(page, "/acme/settings/members");
    await page.click(button(/^Invite people/));
    await page.fill(field("Email"), "flows@acme.example");
    await page.click({ role: "radio", name: /^read / });
    await page.click(button(/^Create invite link/));
    await until("the invite waits, to read", async () => {
      const { data } = await api.GET("/api/v1/org/invites");
      return data?.some(
        (i) => i.email === "flows@acme.example" && i.role === "read",
      );
    });
    await page.sees("Invite for flows@acme.example");
  },

  async "org-environment"(page) {
    const listed = async () => {
      const { data } = await api.GET("/api/v1/org/environments");
      return data?.find((e) => e.name === "flows");
    };
    const { data: servers } = await api.GET("/api/v1/org/servers");
    const server = servers?.[0]?.name;
    if (!server) throw new Error("the seed has no server");
    await open(page, "/acme/settings/environments");
    await page.click(button(/^Add environment/));
    await page.fill(field("Name"), "flows");
    await page.enter();
    await until("it runs on any server", async () => {
      return (await listed())?.any_server;
    });
    await page.click(button("flows: runs on any server"));
    await page.click({ role: "checkbox", name: new RegExp(`^${server}`) });
    await until("it runs on the ticked server only", async () => {
      const env = await listed();
      return env?.any_server === false && env.servers?.[0]?.name === server;
    });
    await page.sees(button(`flows: runs on ${server}`));
    await page.click(button("Remove flows"));
    await page.click(button("Remove flows", "Remove flows?"));
    await until("it is off the list", async () => !(await listed()));
  },

  async "server-orgs"(page) {
    const { data: servers } = await api.GET("/api/v1/servers");
    const server = servers?.[0]?.name;
    if (!server) throw new Error("the seed has no server");
    const allowed = async () => {
      const { data } = await api.GET("/api/v1/servers");
      return data?.find((s) => s.name === server);
    };
    const every: Target = { role: "checkbox", name: "every organization" };
    await open(page, `/console/servers/${server}#organizations`);
    await page.click(every);
    await page.click({ role: "checkbox", name: "Side projects" });
    await page.click(button("Save"));
    await page.click(button("Take it away"));
    await until("the server is closed to one organization", async () => {
      const now = await allowed();
      return (
        now?.all_orgs === false &&
        now.orgs?.includes(seedOrg) &&
        !now.orgs.includes("side-projects")
      );
    });
    await page.sees(button(/^Organizations acme/));
    await page.click(every);
    await page.click(button("Save"));
    await until("it is open to all", async () => (await allowed())?.all_orgs);
  },

  async approve(page) {
    const requests = async () => (await api.GET("/api/v1/requests")).data ?? [];
    const pending = (await requests()).find((r) => r.status === "pending");
    if (!pending) throw new Error("the seed has no pending request");
    await open(page, "/acme/inbox");
    await page.click(button(/^Approve and run/));
    await page.click(button("Approve and run"));
    await until("the request ran", async () => {
      const now = (await requests()).find((r) => r.id === pending.id);
      return now?.status === "done";
    });
    await page.sees("Nothing waits for you.");
  },

  async "request-arrives"(page) {
    const rejects = () =>
      evaluate<number>(
        page.cdp,
        `[...document.querySelectorAll("main button")].filter((b) => b.textContent === "Reject").length`,
      );
    const env = { project: "flows-asks", environment: "production" };
    await api.POST("/api/v1/projects", { body: { name: env.project } });
    await api.POST(
      "/api/v1/projects/{project}/environments/{environment}/services",
      { params: { path: env }, body: { name: "app", image: "app:1" } },
    );
    await api.POST(
      "/api/v1/projects/{project}/environments/{environment}/lock",
      {
        params: { path: env },
        body: {},
      },
    );
    const { data: made } = await api.POST("/api/v1/tokens", {
      body: { name: "flows-agent", scope: "deploy" },
    });
    await open(page, "/acme/inbox");
    const before = await rejects();
    const asked = await fetch(`${dock.api}/api/v1/mcp`, {
      method: "POST",
      headers: {
        Authorization: `Bearer ${made?.secret}`,
        "Content-Type": "application/json",
        Accept: "application/json, text/event-stream",
      },
      body: JSON.stringify({
        jsonrpc: "2.0",
        id: 1,
        method: "tools/call",
        params: {
          name: "stop_service",
          arguments: { ...env, service: "app", reason: "flows" },
        },
      }),
    });
    if (!asked.ok) throw new Error(`the agent's call: ${await asked.text()}`);
    await until("the new request can be rejected in the list", async () => {
      return (await rejects()) === before + 1;
    });
    const { data } = await api.GET("/api/v1/requests");
    const mine = data?.find((r) => r.project === env.project);
    if (!mine) throw new Error("the agent's call isn't a request");
    await api.POST("/api/v1/requests/{id}/reject", {
      params: { path: { id: mine.id } },
      body: {},
    });
  },

  async "shared-database"(page) {
    const connections = async () => {
      const { data } = await api.GET("/api/v1/org/databases/{database}", {
        params: { path: { database: "flows-db" } },
      });
      return data?.connections;
    };
    await api.POST("/api/v1/projects", { body: { name: "flows-app" } });
    await api.POST(
      "/api/v1/projects/{project}/environments/{environment}/services",
      {
        params: { path: { project: "flows-app", environment: "production" } },
        body: { name: "web", image: "nginx:1.28" },
      },
    );
    await open(page, "/acme/databases");
    await page.click(button(/^Add database/));
    await page.fill(field("Name"), "flows-db");
    await page.click(button(/^Add database/, "Add database"));
    await page.sees("No project uses it yet.");
    await until("the database runs", async () => {
      const path = { project: "flows-db", environment: "production" };
      const [live] = await releases({ ...path, service: "flows-db" });
      return live?.status === "active";
    });
    await page.click(button("Connect project"));
    await page.choose({ role: "combobox", name: "Project" }, "flows-app");
    await page.click(button(/^Connect/, "Connect a project to flows-db"));
    await until("the project has a database of its own there", async () =>
      (await connections())?.some(
        (c) => c.project === "flows-app" && c.access === "owner",
      ),
    );
    await page.click(button("Actions for flows-app"));
    await page.click(menuitem("Restore its data"));
    await page.sees("flows-db has no backup of flows-app yet.");
    await page.click(button("Cancel"));
    const [{ login } = {}] = (await connections()) ?? [];
    await page.click(button("Actions for flows-app"));
    await page.click(menuitem("New password"));
    await page.click(button("New password"));
    await until("only the new password works", async () => {
      const [c] = (await connections()) ?? [];
      return !!c && c.login !== login && !c.old_password;
    });
    await page.click(button("Actions for flows-app"));
    await page.click(menuitem("Remove access"));
    await page.click(button("Remove access"));
    await until("nobody is connected", async () => {
      const left = await connections();
      return left?.length === 0;
    });
    await page.click(button("Actions for flows-app"));
    await page.click(menuitem("Delete"));
    await page.fill(field(/^Type flows-app/), "flows-app");
    await page.click(button("Delete"));
    await until("its data is gone", async () => {
      const { data } = await api.GET("/api/v1/org/databases/{database}", {
        params: { path: { database: "flows-db" } },
      });
      return !data?.unused?.length;
    });
  },

  async "move-database"(page) {
    const at = { project: "flows-move", environment: "production" };
    const uses = async (service: string) => {
      const { data } = await api.GET("/api/v1/org/databases", {});
      return data?.some(
        (d) => d.service === service && d.projects?.includes(at.project),
      );
    };
    const live = async (project: string, service: string) => {
      const [now] = await releases({ ...at, project, service });
      return now?.status === "active";
    };
    await api.POST("/api/v1/org/databases", { body: { name: "flows-hub" } });
    await api.POST("/api/v1/projects", { body: { name: at.project } });
    await api.POST(
      "/api/v1/projects/{project}/environments/{environment}/services",
      { params: { path: at }, body: { name: "db", template: "postgres" } },
    );
    await until(
      "both databases run",
      async () =>
        (await live("flows-hub", "flows-hub")) &&
        (await live(at.project, "db")),
    );
    await open(page, "/acme/flows-hub/production/flows-hub");
    await page.click(button("Connect project"));
    await page.choose({ role: "combobox", name: "Project" }, at.project);
    await page.choose(
      { role: "combobox", name: "Database" },
      "New, with db's data",
    );
    await page.click(button(/^Move/, "Connect a project to flows-hub"));
    await until("the project uses the shared one", () => uses("flows-hub"));
    await page.click(button(`Actions for ${at.project}`));
    await page.click(menuitem("Move to its own database"));
    await page.sees("This replaces everything in db.");
    await page.click(button("Move"));
    await until(
      "it is back on its own",
      async () => !(await uses("flows-hub")),
    );
  },

  async search(page) {
    await open(page, "/acme/shop/production/web");
    let held: string | undefined;
    page.cdp.on("Fetch.requestPaused", (p) => {
      held = String(p.requestId);
    });
    // Another flow's search may have left the results in the cache.
    await page.cdp.send("Network.setCacheDisabled", { cacheDisabled: true });
    await page.cdp.send("Fetch.enable", {
      patterns: [{ urlPattern: "*PaletteDialog*" }],
    });
    await evaluate(
      page.cdp,
      `[...document.querySelectorAll("button")].find((b) => b.textContent.startsWith("Search")).click()`,
    );
    await until("the results are loading", async () => held !== undefined);
    // Keys typed before the results are there: into the search, not
    // shortcuts of the page ("d" deploys).
    await page.cdp.send("Input.insertText", { text: "dns" });
    // The page's own Ctrl+Enter listens on window, after document.
    const kept = await evaluate<boolean>(
      page.cdp,
      `(() => {
        let kept = false;
        document.addEventListener("keydown", (e) => { kept = e.defaultPrevented; }, { once: true });
        document.activeElement.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true, cancelable: true }));
        return kept;
      })()`,
    );
    if (!kept) throw new Error("Ctrl+Enter reaches the page, which applies");
    await page.cdp.send("Fetch.continueRequest", { requestId: held });
    await page.cdp.send("Fetch.disable");
    await page.cdp.send("Network.setCacheDisabled", { cacheDisabled: false });
    await page.sees({ role: "option", name: /^Domains · web production/ });
    await page.cdp.send("Input.insertText", { text: " web" });
    await page.sees({ role: "option", name: /^Domains · web production/ });
    await page.enter();
    await until("the section is open", () =>
      evaluate<boolean>(page.cdp, `location.hash === "#domains"`),
    );
  },

  async "search-rollback"(page) {
    const path = { ...shop, service: "worker" };
    const deployed = async () => {
      const { data } = await api.POST(
        "/api/v1/projects/{project}/environments/{environment}/services/{service}/releases",
        { params: { path }, body: {} },
      );
      await until("the deploy is live", async () => {
        const [now] = await releases(path);
        return now?.number === data?.number && now?.status === "active";
      });
    };
    const histories: string[] = [];
    page.cdp.on("Network.requestWillBeSent", (p) => {
      const { url } = p.request as { url: string };
      if (/\/releases(\?|$)/.test(url)) histories.push(url);
    });
    const [live] = await releases(path);
    if (!live) throw new Error("the seed has no release of worker");
    await open(page, "/acme/shop");
    await deployed();
    await page.click(button(/^Search/));
    await page.cdp.send("Input.insertText", { text: `worker r${live.number}` });
    const option: Target = {
      role: "option",
      name: new RegExp(`^Roll back worker production to r${live.number}\\b`),
    };
    await page.sees(option);
    if (histories.length > 0)
      throw new Error(`search read release histories: ${histories.join(" ")}`);

    // The connection drops: the palette says so and stays.
    const offline = (on: boolean) =>
      page.cdp.send("Network.setBlockedURLs", {
        urls: on ? ["*/releases?*"] : [],
      });
    await offline(true);
    await page.click(option);
    await page.enter();
    await page.sees("Can't reach Dock.");
    await page.sees(option);
    await offline(false);
    page.events = [];
    await page.enter();
    await page.click(button(`Roll back to r${live.number}`));
    await until(`${live.image_ref} is live again`, async () => {
      const [now] = await releases(path);
      return now?.source === "rollback" && now.status === "active";
    });
  },

  // Plain HTTP: a browser opens six connections, so tabs share the stream.
  async "many-tabs"(page) {
    await open(page, "/acme");
    await evaluate(page.cdp, "window.tabs = []");
    // Chrome opens one tab per user gesture.
    for (let i = 0; i < 8; i++)
      await page.cdp.send("Runtime.evaluate", {
        expression: `tabs.push(open("/acme"))`,
        userGesture: true,
      });
    const show = (text: string) =>
      evaluate<boolean>(
        page.cdp,
        `tabs.every((t) => t?.document.querySelector("#main")?.innerText.includes(${JSON.stringify(text)}))`,
      );
    try {
      await until("eight more tabs load", () => show("shop"));
      await api.POST("/api/v1/projects", { body: { name: "flows-tabs" } });
      await until("each hears of a change", () => show("flows-tabs"));
    } finally {
      await evaluate(page.cdp, "tabs.forEach((t) => t?.close())");
      await page.cdp.send("Page.bringToFront");
    }
  },

  // The tab's side of the shared stream, against a worker this flow plays.
  async "shared-stream"(page) {
    const { identifier } = await page.cdp.send<{ identifier: string }>(
      "Page.addScriptToEvaluateOnNewDocument",
      { source: `(${playWorker})()` },
    );
    const workers = () => evaluate<number>(page.cdp, "workers.length");
    const joins = async (act: () => Promise<unknown>) => {
      const before = await workers();
      await act();
      await until(
        "the tab joins again",
        async () => (await workers()) > before,
      );
    };
    const say = (type: string, more = {}) => {
      const event = { type, readyState: 1, pings: true, ...more };
      return evaluate(
        page.cdp,
        `workers.at(-1).port.onmessage({ data: ${JSON.stringify(event)} })`,
      );
    };
    // Only a reread asks for the organizations again.
    const rereads = async (after: () => Promise<unknown>) => {
      const before = await evaluate<number>(page.cdp, "orgReads");
      await after();
      await say("ready");
      await until("the tab rereads", () =>
        evaluate<boolean>(page.cdp, `orgReads > ${before}`),
      );
    };
    try {
      await open(page, "/acme");
      await until("the tab joins", async () => (await workers()) > 0);
      // The worker fails: the tab follows a stream of its own.
      await evaluate(page.cdp, "workers.at(-1).onerror()");
      await api.POST("/api/v1/projects", { body: { name: "flows-alone" } });
      await page.sees({ role: "link", name: "flows-alone" });

      await open(page, "/acme");
      await until("the tab joins", async () => (await workers()) > 0);
      await rereads(() => say("down"));
      await rereads(() => joins(() => say("lost")));
      await rereads(async () => {
        await say("ping");
        await joins(() => evaluate(page.cdp, "silence()"));
      });
      await evaluate(page.cdp, `sessionStorage.setItem("me", "bob")`);
      await say("error", { readyState: 2 });
      await until("a refused tab loads again as who is signed in now", () =>
        evaluate<boolean>(
          page.cdp,
          `sessionStorage.getItem("loads") === "3" && workers.at(-1)?.name.includes("user=bob")`,
        ),
      );
      await sleep(500);
      if (
        !(await evaluate(page.cdp, `sessionStorage.getItem("loads") === "3"`))
      )
        throw new Error("the refused tab loaded more than once");
    } finally {
      await page.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {
        identifier,
      });
      await evaluate(page.cdp, "sessionStorage.clear()");
    }
  },

  async "switch-org"(page) {
    const shopProject: Target = { role: "link", name: /^shop\b/ };
    const emptyHome = "Create a project, then add services";
    const switchTo = async (org: RegExp) => {
      await page.click(button(/^Organization: /));
      await page.click(menuitem(org));
    };
    await open(page, "/acme");
    await page.sees(shopProject);
    await switchTo(/^New organization/);
    await page.fill(field("Slug"), "flows-org");
    await page.enter();
    await page.sees(emptyHome);
    await switchTo(/acme/i);
    await page.sees(shopProject);
    await switchTo(/flows-org/);
    await page.sees(emptyHome);
  },

  // Each page asks for what it shows, once, and for a service's charts
  // without waiting for its releases.
  async "page-loads"(page) {
    const answers = (part: string) =>
      page.events.flatMap((e) =>
        e.kind === "response" && e.url.includes(part) ? [e.url] : [],
      );
    await open(page, "/acme/shop");
    if (answers("/audit?").length > 0)
      throw new Error("a project's services loaded its activity");
    await page.click({ role: "link", name: "Activity", in: "Project" });
    await page.sees({ role: "link", name: "All activity" });
    if (answers("/audit?").length !== 1)
      throw new Error("the Activity tab didn't load its activity once");

    await open(page, "/acme/shop");
    const held: string[] = [];
    page.cdp.on("Fetch.requestPaused", (p) => held.push(String(p.requestId)));
    await page.cdp.send("Fetch.enable", {
      patterns: [{ urlPattern: "*/services/web/releases*" }],
    });
    try {
      await page.click({
        role: "link",
        name: "web",
        in: "production services",
      });
      await until(
        "the charts load while the releases are held back",
        async () =>
          held.length > 0 &&
          answers("/services/web/stats?").length > 0 &&
          answers("/services/web/traffic?").length > 0,
      );
    } finally {
      for (const requestId of held)
        await page.cdp.send("Fetch.continueRequest", { requestId });
      await page.cdp.send("Fetch.disable");
    }
    await page.sees({ role: "link", name: /^CPU/ });
    await page.settled();
    const charts = [
      ...answers("/services/web/stats?"),
      ...answers("/services/web/traffic?"),
    ];
    if (new Set(charts).size !== charts.length)
      throw new Error(`a chart loaded twice: ${charts.join(" ")}`);
  },

  // A full load asks for the caller's organizations beside who they are.
  // The flow plays both answers, in either order.
  async "first-load"(page) {
    const shown: Target = { role: "link", name: /^shop\b/ };
    const orgs = (slug: string) => ({
      status: 200,
      body: [{ slug, name: slug, role: "admin", require_two_factor: false }],
    });
    const out = { status: 401 };
    // Only a browser that remembers an organization asks early.
    await open(page, "/acme");
    await guarded(page, async ({ asked, answer, fresh }) => {
      const load = async (act: () => Promise<void>) => {
        fresh();
        const loaded = open(page, "/acme");
        await act();
        await loaded;
      };
      const expect = (what: string, ...paths: string[]) => {
        if (asked.join(" ") !== paths.join(" "))
          throw new Error(`${what} asked for ${asked.join(" ")}`);
      };

      for (const order of [
        ["me", "orgs"],
        ["orgs", "me"],
      ]) {
        await load(async () => {
          await until("both are asked", async () => asked.length === 2);
          for (const path of order) {
            await answer(path);
            // A slow early answer is waited for, not asked for again.
            await sleep(1_000);
          }
        });
        await page.click(shown);
        await page.sees({ role: "link", name: "Activity", in: "Project" });
        await page.settled();
        expect("a load and a click", "me", "orgs");
      }

      for (const [what, first] of [
        ["failed", { status: 500 }],
        ["refused", out],
      ] as const) {
        await load(async () => {
          await answer("orgs", first);
          await answer("me");
          await answer("orgs");
        });
        await page.sees(shown);
        expect(`a load whose early answer ${what}`, "me", "orgs", "orgs");
      }

      // /me is asked again, perhaps as someone else, when the remembered
      // organization is gone or needs a second factor: the early answer,
      // from before that, is too old, also when acme is picked again.
      const factor = {
        status: 200,
        body: { kind: "user", name: "ada", two_factor_required: true },
      };
      for (const [what, first, ...rest] of [
        ["gone", { status: 404 }, "me", "orgs", "me", "orgs"],
        ["needs a second factor", factor, "orgs", "me", "orgs"],
      ] as const) {
        await load(async () => {
          await answer("orgs", orgs("ghost"));
          await answer("me", first);
          for (const path of rest) await answer(path);
        });
        await page.sees(shown);
        expect(`an organization that ${what}`, "me", "orgs", ...rest);
      }
      page.events = [];

      const trips = loginTrips(page);
      const signedOut = async (what: string, ...paths: string[]) => {
        await page.sees(field("Email"));
        await page.settled();
        if (trips.length !== 1)
          throw new Error(`${what}: ${trips.length} trips to the login page`);
        expect(what, ...paths);
        const said = await evaluate<string>(
          page.cdp,
          `[...document.querySelectorAll("[role=alert]")].map((e) => e.innerText.trim()).join("")`,
        );
        if (said) throw new Error(`${what}: the login page says ${said}`);
        trips.length = 0;
      };
      for (const early of [out, orgs("ghost")]) {
        const what = `signed out after orgs ${early.status}`;
        await load(async () => {
          await answer("orgs", early);
          await answer("me", out);
        });
        await signedOut(what, "me", "orgs");
      }
      await load(async () => {
        await until("both are asked", async () => asked.length === 2);
        await answer("me", out);
        await until("orgs is given up", async () => gaveUpOrgs(page));
      });
      await signedOut("signed out before orgs answers", "me", "orgs");
      await load(async () => {
        await answer("orgs", out);
        await answer("me");
        await answer("orgs", out);
      });
      await signedOut("the session ends after me", "me", "orgs", "orgs");

      await evaluate(page.cdp, `localStorage.setItem("dock.org", "acme")`);
      fresh();
      const loaded = open(page, "/console/servers");
      await answer("me");
      await loaded;
      expect("the console", "me");
    });
  },

  // Two people in one browser, with the server's own answers.
  async "first-load-people"(page) {
    const bob = { email: "bob@acme.example", password: "flows-password-bob" };
    const theirs = "Side projects";
    // Only a signed-in person may add another.
    const post = (path: string, body = {}) =>
      evaluate<{ id?: number }>(
        page.cdp,
        `fetch("/api/v1${path}", { method: "POST", headers: { "Content-Type": "application/json", "Dock-Org": "acme" }, body: ${JSON.stringify(JSON.stringify(body))} }).then((r) => r.json())`,
      );
    await open(page, "/acme");
    const { id } = await post("/users", {
      ...bob,
      name: "Bob",
      role: "deploy",
    });
    if (!id) throw new Error("couldn't add bob");
    const names = () =>
      evaluate<boolean>(
        page.cdp,
        `document.body.innerText.includes(${JSON.stringify(theirs)})`,
      );
    try {
      await page.click(button(/^Organization: /));
      await page.sees(menuitem(new RegExp(theirs)));

      // The session ends and Bob signs in. Ada's early answer was in by
      // then, or the way to the login page gives up the request for it.
      const ada = {
        status: 200,
        body: [{ slug: "acme", name: theirs, role: "admin" }],
      };
      for (const early of [true, false]) {
        await guarded(page, async ({ asked, answer, fresh }) => {
          const loaded = open(page, "/acme");
          await until("both are asked", async () => asked.length === 2);
          if (early) await answer("orgs", ada);
          await answer("me", { status: 401 });
          await loaded;
          if (!early && !gaveUpOrgs(page))
            throw new Error("ada's request goes on at the login page");
          fresh();
          await page.fill(field("Email"), bob.email);
          await page.fill(field("Password"), bob.password);
          await page.enter();
          await answer("me");
          await answer("orgs");
        });
        await page.sees({ role: "link", name: /^shop\b/ });
        await page.click(button(/^Organization: /));
        await page.sees(menuitem(/acme/i));
        if (await names()) throw new Error("bob sees ada's organizations");
      }
      await open(page, "/acme");
      await page.click(button(/^Organization: /));
      await page.sees(menuitem(/acme/i));
      if (await names()) throw new Error("bob sees ada's organizations");

      const { response } = await api.DELETE("/api/v1/org/members/{id}", {
        params: { path: { id } },
      });
      if (!response.ok) throw new Error("couldn't remove bob");
      await open(page, "/acme");
      await page.sees("You're not in an organization yet");

      await evaluate(
        page.cdp,
        `fetch("/api/v1/auth/logout", { method: "POST" })`,
      );
      await evaluate(page.cdp, `localStorage.setItem("dock.org", "acme")`);
      const trips = loginTrips(page);
      await open(page, "/acme");
      await page.sees(field("Email"));
      if (trips.length !== 1)
        throw new Error(`${trips.length} trips to the login page`);
    } finally {
      await page.signIn(base, dock.email, dock.password);
      await open(page, "/acme");
    }
  },

  async "error-done"(page) {
    const title = "ReferenceError: Stripe is not defined";
    const state = async () => {
      const { data } = await api.GET("/api/v1/errors", {
        params: { query: { state: "all" } },
      });
      return data?.issues?.find((i) => i.title === title)?.state;
    };
    // Errors are written once a minute.
    await until(
      "the seed's error is in",
      async () => !!(await state()),
      75_000,
    );
    const before = await state();
    await open(page, "/acme/errors?project=blog");
    await page.click(button(/new elsewhere$/));
    await page.click({ role: "link", name: new RegExp(`^${title}`) });
    await page.click(button(/^Done/));
    await page.click(menuitem(/^Expected/));
    await until("it is hidden", async () => (await state()) === "ignored");
    await page.sees("Hidden until it spikes, by");
    await page.click(button("Undo"));
    await until("it is open again", async () => (await state()) === before);
    await page.sees(button(/^Done/));
  },
};

const { values: flags, positionals } = parseArgs({
  allowPositionals: true,
  options: { ui: { type: "string", default: "dev" } },
});
const chosen = positionals.length > 0 ? positionals : Object.keys(flows);
const unknown = chosen.filter((name) => !flows[name]);
if (unknown.length > 0 || !["dev", "built"].includes(flags.ui)) {
  console.error(
    `flows: usage: flows.ts [--ui dev|built] [flow ...]; flows: ${Object.keys(flows).join(" ")}`,
  );
  process.exit(2);
}

const dir = mkdtempSync(join(tempRoot(), "dock-flows-"));
process.on("exit", () => {
  closeBrowsers();
  killOwned();
  rmSync(dir, { recursive: true, force: true });
});
for (const sig of ["SIGINT", "SIGTERM"] as const) {
  process.on(sig, () => process.exit(130));
}

const dock = await boot({
  dir,
  persistent: false,
  seed: true,
  vite: flags.ui === "dev",
  log: (s) => console.log(`flows: ${s}`),
});
const base = dock.ui ?? dock.api;
const api = createClient<paths>({
  baseUrl: dock.api,
  headers: { Authorization: `Bearer ${dock.token}`, "Dock-Org": seedOrg },
});

type ServicePath = { project: string; environment: string; service: string };

/** A service's releases, newest first. */
async function releases(path: ServicePath) {
  const { data } = await api.GET(
    "/api/v1/projects/{project}/environments/{environment}/services/{service}/releases",
    { params: { path } },
  );
  return (data ?? []).toSorted((a, b) => b.number - a.number);
}

async function service(path: ServicePath) {
  const { data } = await api.GET(
    "/api/v1/projects/{project}/environments/{environment}/services/{service}",
    { params: { path } },
  );
  if (!data) throw new Error(`no service ${path.service}`);
  return data;
}

function open(page: Page, route: string) {
  return page.open(base + route, 0);
}

/** Waits up to 15 s, or ms, for ok to hold in the API. */
async function until(
  what: string,
  ok: () => Promise<boolean | undefined>,
  ms = 15_000,
) {
  for (const end = Date.now() + ms; Date.now() < end; ) {
    if (await ok()) return;
    await sleep(100);
  }
  throw new Error(`not so after ${ms / 1000}s: ${what}`);
}

type Played = { status: number; body?: unknown };

type Guarded = {
  /** What the page asked for, in order: me or orgs. */
  asked: string[];
  /** Forgets what an earlier load asked for. */
  fresh: () => void;
  /**
   * Answers the oldest waiting call for path, once there is one, as
   * played or else as the server does.
   */
  answer: (path: string, as?: Played) => Promise<void>;
};

/** Holds the page's calls to /me and /orgs while act runs, which answers them. */
async function guarded(page: Page, act: (g: Guarded) => Promise<void>) {
  let on = true;
  const asked: string[] = [];
  const held: { path: string; requestId: string }[] = [];
  page.cdp.on("Fetch.requestPaused", (p) => {
    if (!on) return;
    const { url } = p.request as { url: string };
    const path = new URL(url).pathname.replace("/api/v1/", "");
    asked.push(path);
    held.push({ path, requestId: String(p.requestId) });
  });
  const send = ({ requestId }: { requestId: string }, as?: Played) =>
    (as
      ? page.cdp.send("Fetch.fulfillRequest", {
          requestId,
          responseCode: as.status,
          responseHeaders: [
            { name: "Content-Type", value: "application/json" },
          ],
          body: Buffer.from(
            JSON.stringify(
              as.body ?? {
                status: as.status,
                code: "played",
                detail: "Played",
              },
            ),
          ).toString("base64"),
        })
      : page.cdp.send("Fetch.continueRequest", { requestId })
    ).catch(() => {});
  await page.cdp.send("Fetch.enable", {
    patterns: ["me", "orgs"].map((p) => ({ urlPattern: `*/api/v1/${p}` })),
  });
  try {
    await act({
      asked,
      fresh: () => {
        asked.length = 0;
        held.length = 0;
      },
      answer: async (path, as) => {
        const at = () => held.findIndex((h) => h.path === path);
        await until(`${path} is asked`, async () => at() >= 0);
        for (const h of held.splice(at(), 1)) await send(h, as);
      },
    });
  } finally {
    on = false;
    for (const h of held) await send(h);
    await page.cdp.send("Fetch.disable");
  }
}

/** Whether the page cancelled a call to /orgs since its last open. */
const gaveUpOrgs = (page: Page) =>
  page.events.some(
    (e) => e.kind === "failed" && e.canceled && e.url.endsWith("/api/v1/orgs"),
  );

/** The page's moves to the login page from now on. */
function loginTrips(page: Page) {
  const trips: string[] = [];
  page.cdp.on("Page.navigatedWithinDocument", (p) => {
    if (new URL(String(p.url)).pathname === "/login") trips.push(String(p.url));
  });
  return trips;
}

const page = await Page.launch();
await page.size({ width: 1440, height: 900, scale: 1, mobile: false });
await page.signIn(base, dock.email, dock.password);

const shots = join(repo, ".data/flows");
rmSync(shots, { recursive: true, force: true });
let failed = 0;
for (const name of chosen) {
  const started = Date.now();
  const problems: string[] = [];
  try {
    await flows[name]?.(page);
    await page.settled();
  } catch (e) {
    problems.push(e instanceof Error ? e.message : String(e));
  }
  for (const f of findings(page.events, new URL(base).origin)) {
    if (f.level === "error") problems.push(f.text);
  }
  if (problems.length === 0) {
    console.log(`ok: ${name} (${Date.now() - started}ms)`);
    continue;
  }
  failed++;
  const { nodes } = await page.cdp.send<{ nodes: AxNode[] }>(
    "Accessibility.getFullAXTree",
  );
  const { data } = await page.cdp.send<{ data: string }>(
    "Page.captureScreenshot",
    { format: "png" },
  );
  mkdirSync(shots, { recursive: true });
  const shot = join(shots, `${name}.png`);
  writeFileSync(shot, Buffer.from(data, "base64"));
  console.log(outline(nodes).join("\n"));
  for (const p of problems) console.log(`FAIL: ${name}: ${p}`);
  console.log(`flows: ${shot}`);
}
if (failed) console.log(`FAIL: ${failed} of ${chosen.length} flow(s)`);
process.exitCode = failed ? 1 : 0;
page.close();
killOwned();
