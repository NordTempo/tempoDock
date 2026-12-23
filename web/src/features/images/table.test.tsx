// Open /tests/images.html under Vite at 320, 390, 768, 1024, 1280, 1400
// and 1920px; no backend. The real Images page over a fetch fixture: long
// image names, an image a dozen services use and a failed pull must not squeeze another
// image's name, cut a column off or make a row tall.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { createRoot } from "react-dom/client";
import type { Org, Session } from "../../data/types";
import type { ImageList, ImageListItem, ImageScan, ImageUse } from "./data";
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
const digest = `sha256:${"4f9c2ab17de0".repeat(6).slice(0, 64)}`;
const use = (project: string, service: string): ImageUse => ({
  project,
  service,
  environment: "production",
  production: true,
  live: true,
  release: 1,
});
let id = 0;
const item = (
  image: string,
  used_by: ImageUse[],
  scan: Partial<ImageScan> = {},
): ImageListItem => ({
  image,
  used_by,
  scan: {
    id: ++id,
    image,
    built: false,
    state: "scanned",
    scanned_at: at,
    distro: "alpine 3.24.1",
    critical: 16,
    high: 739,
    medium: 300,
    low: 100,
    other: 49,
    kev: 1,
    fixable: 0,
    packages: 80,
    base: { image: "node:22-alpine", digest, moved: false },
    ...scan,
  },
});

const short = "storefront/web r24";
const long = `registry.example.com/platform/checkout/payment-gateway-worker:2026.12.20-${"b7f3".repeat(10)}@${digest}`;
const everywhere = `ghcr.io/acme/runtime/node-service:22@${digest}`;
const list: ImageList = {
  database_built: at,
  images: [
    item(short, [use("storefront", "web")]),
    item(long, [use("checkout", "payment-gateway-worker")], {
      base: { image: "node:22-alpine", digest, moved: true },
    }),
    item(
      everywhere,
      ["storefront", "checkout", "back-office"].flatMap((project) =>
        ["web", "api", "worker", "scheduler"].map((s) => use(project, s)),
      ),
    ),
    item("notifications/mailer r3", [use("notifications", "mailer")], {
      state: "failed",
      scanned_at: undefined,
      error: `pull ghcr.io/acme/notifications/mailer@${digest}: error from registry: denied`,
    }),
  ],
};

const orgs: Org[] = [
  {
    slug: "a",
    name: "A",
    role: "admin",
    require_two_factor: false,
    created_at: at,
  },
];
const me: Session = { kind: "user", name: "ada", operator: true, org: "a" };
window.fetch = async (input) => {
  const request = input instanceof Request ? input : new Request(input);
  const path = new URL(request.url).pathname;
  if (path === "/api/v1/me") return Response.json(me);
  if (path === "/api/v1/orgs") return Response.json(orgs);
  if (path === "/api/v1/org/images") return Response.json(list);
  return Response.json([]);
};

const [{ setOrg }, { routeTree }] = await Promise.all([
  import("../../api/client"),
  import("../../routeTree.gen"),
]);
setOrg("a");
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
        history: createMemoryHistory({ initialEntries: ["/a/images"] }),
      })}
    />
  </QueryClientProvider>,
);
const table = () => document.querySelector("table");
for (let i = 0; i < 250 && !table(); i++)
  await new Promise((done) => setTimeout(done, 20));
await document.fonts.ready;

const name = (image: string) => {
  const el = document.querySelector<HTMLElement>(`[title="${image}"]`);
  if (!el) throw new Error(`No row names ${image}`);
  return el;
};
/** How many lines an element's text takes. */
const lines = (el: HTMLElement) => {
  const text = document.createRange();
  text.selectNodeContents(el);
  return new Set([...text.getClientRects()].map((r) => Math.round(r.bottom)))
    .size;
};

const where = `at ${innerWidth}px`;
check(lines(name(short)) === 1, `A short name must stay on one line ${where}`);
check(
  lines(name(long)) <= 5,
  `A long name must not be squeezed, ${lines(name(long))} lines ${where}`,
);
const firstLine = name(long).getClientRects()[0];
check(
  !!firstLine &&
    document.elementFromPoint(firstLine.left + 5, firstLine.top + 5) ===
      name(long),
  "Pointing at a shortened name must show the full one",
);
const panel = table()?.parentElement;
check(
  !!panel && panel.scrollWidth <= panel.clientWidth,
  `No column may be cut off: ${panel?.scrollWidth} in ${panel?.clientWidth}px ${where}`,
);
check(
  !!name(everywhere).closest("tr")?.textContent?.includes("and 10 more"),
  "An image with many users must name the first few and count the rest",
);

document.title = "PASS: images table";
const results = document.getElementById("results");
if (results) results.textContent = `PASS ${where}`;
console.log(document.title, innerWidth);
