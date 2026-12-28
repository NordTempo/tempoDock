// Open /tests/hidden-variable.html under Vite; no backend. The real pages
// over a fetch fixture: saving a blank over a value nobody was shown must
// send nothing, for an organization's variable and a project's, and a
// typed value must still be sent.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { createRoot } from "react-dom/client";
import type { Session, Variable } from "../../data/types";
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
const me: Session = {
  kind: "user",
  name: "ada",
  operator: false,
  scope: "admin",
  org: "acme",
};
const variable: Variable = {
  key: "SHARED_KEY",
  scope: "environment",
  updated_at: at,
};
const writes: { path: string; body: unknown }[] = [];
window.fetch = async (input) => {
  const request = input instanceof Request ? input : new Request(input);
  const path = new URL(request.url).pathname;
  if (request.method !== "GET") {
    writes.push({ path, body: await request.json() });
    return Response.json({ key: "API_KEY", updated_at: at });
  }
  if (path === "/api/v1/me") return Response.json(me);
  if (path === "/api/v1/org/variables")
    return Response.json([{ key: "API_KEY", updated_at: at, used_by: [] }]);
  if (path.endsWith("/environments/production/variables"))
    return Response.json([variable]);
  if (path.endsWith("/changes"))
    return Response.json({ services: [], variables: [] });
  if (path.endsWith("/overview"))
    return Response.json({
      environments: [{ environment: { name: "production" }, services: [] }],
    });
  return Response.json([]);
};

const { VariablesPage } = await import("./VariablesPage");
const { VariablesEditor } = await import("../variables/VariablesEditor");
const queryClient = new QueryClient({
  defaultOptions: { queries: { retry: false } },
});
queryClient.setQueryData(["me"], me);
const root = document.getElementById("root");
if (!root) throw new Error("#root is missing");
const rootRoute = createRootRoute({
  component: () => (
    <>
      <VariablesPage />
      <VariablesEditor
        env={{ project: "shop", environment: "production" }}
        service={null}
      />
    </>
  ),
});
createRoot(root).render(
  <QueryClientProvider client={queryClient}>
    <RouterProvider
      router={createRouter({
        routeTree: rootRoute,
        history: createMemoryHistory({ initialEntries: ["/"] }),
      })}
    />
  </QueryClientProvider>,
);

/** Waits for an element, up to five seconds. */
async function find<T extends HTMLElement>(selector: string): Promise<T> {
  for (let i = 0; i < 250; i++) {
    const el = document.querySelector<T>(selector);
    if (el) return el;
    await new Promise((done) => setTimeout(done, 20));
  }
  throw new Error(`No ${selector}`);
}
const settle = () => new Promise((done) => setTimeout(done, 200));
function type(el: HTMLInputElement | HTMLTextAreaElement, text: string) {
  const proto = Object.getPrototypeOf(el);
  Object.getOwnPropertyDescriptor(proto, "value")?.set?.call(el, text);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}
const enter = (el: HTMLElement) =>
  el.dispatchEvent(
    new KeyboardEvent("keydown", { key: "Enter", bubbles: true }),
  );
const click = async (inside: string, text: string) => {
  await find(inside);
  const button = [
    ...document.querySelectorAll<HTMLElement>(`${inside} button`),
  ].find((b) => b.textContent?.startsWith(text));
  check(!!button, `${inside} has a button ${text}`);
  button?.click();
};
const sent = (...values: string[]) => {
  const bodies = writes.map((w) => JSON.stringify(w.body));
  return (
    bodies.length === values.length &&
    values.every((v, i) => bodies[i]?.includes(`"${v}"`))
  );
};

await click("tbody tr", "Edit");
const orgValue = await find<HTMLTextAreaElement>("dialog textarea");
enter(orgValue);
await settle();
check(writes.length === 0, "A blank must not replace an organization's value");
check(
  (await find("dialog")).textContent?.includes("The current one is hidden") ??
    false,
  "The dialog must say why it didn't save",
);
type(orgValue, "typed");
enter(orgValue);
await settle();
check(sent("typed"), "A typed organization value must be sent");

await click("#root", "Add variable");
type(await find("dialog input"), "API_KEY");
enter(await find("dialog textarea"));
await settle();
check(writes.length === 1, "A new variable must not replace one there is");
await click("dialog", "Cancel");
await settle();

await click("fieldset", "Edit");
enter(await find("fieldset input[aria-label='SHARED_KEY value']"));
await settle();
check(writes.length === 1, "A blank must not replace a project's value");
await click("fieldset", "Edit");
const value = await find<HTMLInputElement>(
  "fieldset input[aria-label='SHARED_KEY value']",
);
type(value, "typed too");
enter(value);
await settle();
check(sent("typed", "typed too"), "A typed project value must be sent");

document.title = "PASS: hidden variables";
