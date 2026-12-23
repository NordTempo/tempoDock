// Open /tests/overflow.html under `pnpm dev`; no backend or test dependencies.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { queries } from "../data/queries";
import type { AuditEvent, Session } from "../data/types";
import { AuditTable } from "../features/audit/AuditTable";
import { Act as DataAct } from "../features/data/kit";
import { updateQuery } from "../features/update/data";
import { Sidebar } from "../shell/Sidebar";
import { Act, Page } from "./kit";
import "../index.css";

/** Throws a browser-visible failure, including in automation's console. */
function check(ok: boolean, message: string) {
  if (!ok) throw new Error(message);
}

if (new URLSearchParams(location.search).has("scrollbar")) {
  const style = document.createElement("style");
  style.textContent =
    "html { overflow-y: scroll; scrollbar-gutter: stable; } ::-webkit-scrollbar { width: 16px; }";
  document.head.append(style);
}

const host = document.getElementById("root");
if (!host) throw new Error("Missing test root");
const root = createRoot(host);
Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });
const queryClient = new QueryClient({
  defaultOptions: { queries: { enabled: false, staleTime: Infinity } },
});
let renders = 0;
/** Renders content on a console page, with the router its links need. */
const render = async (content: ReactNode) => {
  const router = createRouter({
    routeTree: createRootRoute({ component: () => content }),
    history: createMemoryHistory({ initialEntries: ["/console"] }),
  });
  await router.load();
  await act(() =>
    root.render(
      <QueryClientProvider client={queryClient}>
        <RouterProvider key={renders++} router={router} />
      </QueryClientProvider>,
    ),
  );
};
const interact = (action: () => void) => act(action);

const noOverflow = () =>
  check(
    document.documentElement.scrollWidth <=
      document.documentElement.clientWidth,
    "The document must not scroll horizontally",
  );

window.addEventListener("error", (event) => {
  document.title = `FAIL: ${event.message}`;
});

await document.fonts.ready;
const cli = `dock deploy --image registry.example.com/${"long-image".repeat(60)}`;
for (const Action of [Act, DataAct]) {
  for (const right of [false, true]) {
    await render(
      <div className={`g flex p-2 ${right ? "justify-end" : "justify-start"}`}>
        <Action cli={cli}>Deploy</Action>
      </div>,
    );
    const button = document.querySelector("button");
    if (!button) throw new Error("Missing action button");
    check(!document.querySelector(".cli"), "Idle hints must not exist");
    noOverflow();
    // React derives mouseenter from mouseover, just as a pointer would.
    await interact(() =>
      button.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })),
    );
    // The hint waits for the pointer to rest (CliHint's hoverMs).
    await act(() => new Promise((done) => setTimeout(done, 600)));
    const hint = document.querySelector(".cli");
    if (!hint) throw new Error("Hover must reveal the CLI hint");
    const box = hint.getBoundingClientRect();
    check(
      box.left >= 0 && box.right <= document.documentElement.clientWidth,
      "Hint must fit both edges",
    );
    check(hint.textContent === cli, "Long commands must remain readable");
    noOverflow();
    await interact(() =>
      button.dispatchEvent(new MouseEvent("mouseout", { bubbles: true })),
    );
    check(!document.querySelector(".cli"), "Pointer leave must close the hint");
    await interact(() => button.focus());
    check(
      !!document.querySelector(".cli"),
      "Keyboard focus must reveal the hint",
    );
    noOverflow();
    await interact(() =>
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })),
    );
    check(!document.querySelector(".cli"), "Escape must close the hint");
    await interact(() => button.blur());
    await interact(() => button.focus());
    await interact(() => window.dispatchEvent(new Event("scroll")));
    check(!document.querySelector(".cli"), "Scroll must close the hint");
    await interact(() => button.blur());
    await interact(() => button.focus());
    await interact(() => window.dispatchEvent(new Event("resize")));
    check(!document.querySelector(".cli"), "Resize must close the hint");
    await interact(() => button.blur());
  }
}

const event: AuditEvent = {
  id: 1,
  action: "release.deploy",
  actor: "cli:very-long-machine-name.example.com".repeat(8),
  actor_kind: "token",
  created_at: "2026-10-23T12:00:00Z",
  target: "project/production/service".repeat(8),
  summary: "Deploy a service",
};
for (const compact of [false, true]) {
  await render(
    <Page>
      <AuditTable events={[event]} compact={compact} />
    </Page>,
  );
  noOverflow();
  const scroll = document.querySelector<HTMLElement>(".overflow-x-auto");
  if (!scroll)
    throw new Error("Audit tables must have a local scroll container");
  if (!compact && innerWidth < 640) {
    check(
      scroll.scrollWidth <= scroll.clientWidth,
      "The full audit table must wrap to fit a phone",
    );
    continue;
  }
  check(
    scroll.scrollWidth > scroll.clientWidth,
    "Wide rows must stay available",
  );
  scroll.scrollLeft = 100;
  check(scroll.scrollLeft > 0, "Wide audit rows must remain scrollable");
}

// The console's menu keeps its width and its one-line rows, however long
// the new version's name is.
const session: Session = { kind: "user", name: "saile", operator: true };
queryClient.setQueryData(queries.session().queryKey, session);
queryClient.setQueryData(updateQuery().queryKey, {
  available: true,
  channel: "nightly",
  latest: `v0.85.0-nightly.${"20261223".repeat(4)}.6`,
  releases: [],
  servers: [],
  source: "",
  updater: true,
  version: "v0.85.0",
});
await render(<Sidebar mode="console" />);
const menu = document.querySelector("nav");
if (!menu) throw new Error("Missing console menu");
// Narrow screens fold the menu.
const fold = menu.querySelector<HTMLElement>("[aria-expanded=false]");
await interact(() => fold?.click());
check(
  menu.scrollWidth <= menu.clientWidth,
  "A long version must not make the menu scroll sideways",
);
const row = (name: string) => {
  const link = [...menu.querySelectorAll("a")].find((a) =>
    a.textContent?.startsWith(name),
  );
  if (!link?.offsetHeight) throw new Error(`Missing ${name} in the menu`);
  return link;
};
check(
  row("Updates").textContent !== "Updates",
  "The menu must say there is an update",
);
check(
  row("Updates").offsetHeight === row("Overview").offsetHeight,
  "Updates must stay one line in the menu",
);
noOverflow();
await render(
  <p>
    Passed: action hints, audit tables and the console menu at {innerWidth}px.
  </p>,
);
document.title = "PASS: horizontal overflow";
console.log(document.title, innerWidth);
