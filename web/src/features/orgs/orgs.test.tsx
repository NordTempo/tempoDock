// Open /tests/orgs.html under Vite at 320, 390, 640, 768, 1024, 1280,
// 1310, 1400 and 1920px; no backend. The real Organizations page over a fetch
// fixture: neither ten admins, long emails nor a long name may cut a
// column off the list or push the details or People wider.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { createRoot } from "react-dom/client";
import type { Session } from "../../data/types";
import type { ConsoleOrg, Member } from "./data";
import "../../index.css";

/** Fails both the browser title and console for automation. */
function check(ok: boolean, message: string) {
  if (!ok) throw new Error(message);
}
window.addEventListener("unhandledrejection", (event) => {
  document.title = `FAIL: ${String(event.reason)}`;
});
window.addEventListener("error", (event) => {
  document.title = `FAIL: ${event.message}`;
});

const at = "2026-12-20T10:00:00Z";
const gb = 1024 ** 3;
const emails = [
  "ada@acme.example",
  "bartholomew.featherstonehaugh-cholmondeley@engineering.acme.example",
  ...["grace", "linus", "margaret", "dennis", "barbara"].map(
    (name) => `${name}.long-surname@customers.acme.example`,
  ),
  ...["ken", "radia", "edsger"].map((name) => `${name}@acme.example`),
];
const org = (slug: string, more: Partial<ConsoleOrg>): ConsoleOrg => ({
  slug,
  name: slug,
  status: "active",
  admins: ["ada@acme.example"],
  owner: "ada@acme.example",
  created_at: at,
  members: 1,
  projects: 12,
  services: 148,
  usage: {
    cpu_percent: 1234,
    cpu_week_ago_percent: 100,
    memory_bytes: 101.5 * gb,
    volume_bytes: 838.5 * gb,
    volume_read_at: at,
    backup_bytes: 399 * gb,
    bandwidth_bytes: 976.5 * gb,
    images: 270,
  },
  ...more,
});
const long = "international-customer-platforms";
const orgs = [
  org("acme", { admins: emails, members: 14, owner: emails[1] }),
  org(long, {
    name: "International customer platforms and partner integrations",
    status: "suspended",
    suspended_at: at,
    suspended_by: emails[1],
  }),
  org("side-projects", { status: "no_admin", admins: null, members: 0 }),
];
const members = emails.map(
  (email, i): Member => ({
    id: i + 1,
    email,
    name: "",
    role: "admin",
    operator: false,
    two_factor: false,
    sessions: 1,
    tokens: 0,
    created_at: at,
  }),
);
const me: Session = {
  kind: "user",
  name: "ada",
  operator: true,
  platform: "operator",
  org: "acme",
};
window.fetch = async (input) => {
  const request = input instanceof Request ? input : new Request(input);
  const path = new URL(request.url).pathname;
  if (path === "/api/v1/me") return Response.json(me);
  if (path === "/api/v1/console/orgs") return Response.json(orgs);
  if (path === "/api/v1/console/orgs/acme/members")
    return Response.json(members);
  return Response.json([]);
};

const { routeTree } = await import("../../routeTree.gen");
const queryClient = new QueryClient({
  defaultOptions: { queries: { retry: false } },
});
const root = document.getElementById("root");
if (!root) throw new Error("#root is missing");
createRoot(root).render(
  <QueryClientProvider client={queryClient}>
    <RouterProvider
      router={createRouter({
        routeTree,
        context: { queryClient },
        history: createMemoryHistory({ initialEntries: ["/console/orgs"] }),
      })}
    />
  </QueryClientProvider>,
);

/** Waits for an element, up to five seconds. */
async function find(selector: string, text = ""): Promise<HTMLElement> {
  for (let i = 0; i < 250; i++) {
    const el = [...document.querySelectorAll<HTMLElement>(selector)].find((e) =>
      e.textContent?.includes(text),
    );
    if (el) return el;
    await new Promise((done) => setTimeout(done, 20));
  }
  throw new Error(`No ${selector} ${text}`);
}
const fits = (el: HTMLElement | null, what: string) =>
  check(
    !!el &&
      el.scrollWidth <= el.clientWidth &&
      el.getBoundingClientRect().right <= innerWidth,
    `${what} must fit: ${el?.scrollWidth} in ${el?.clientWidth}px, to ${el?.getBoundingClientRect().right} at ${innerWidth}px`,
  );

const table = await find("table");
await document.fonts.ready;
fits(table.parentElement, "Every column of the list");
for (const { slug } of orgs) {
  (await find("table a", slug)).click();
  fits(await find("#org-details", slug), `The details of ${slug}`);
}
(await find("table a", "acme")).click();
await find("#org-details h2", "acme");
(await find("#org-details button", "People")).click();
await find("dialog td", emails[9]);
fits(await find("dialog"), "People");

document.title = "PASS: organizations";
const results = document.getElementById("results");
if (results) results.textContent = `PASS at ${innerWidth}px`;
console.log(document.title, innerWidth);
