// Open /tests/memory.html under Vite; no backend. A server's memory table
// while live updates re-sort it: parts that read the same (two
// organizations' shop/production/web, a database and its backup helper)
// keep one row each, and say what tells them apart.
import { flushSync } from "react-dom";
import { createRoot } from "react-dom/client";
import type { MemoryPart, ServerUsage } from "../../data/types";
import { MemoryBreakdown } from "./MemoryBreakdown";
import "../../index.css";

/** Fails both the browser title and console for automation. */
function check(ok: boolean, message: string) {
  if (!ok) throw new Error(message);
}
window.addEventListener("error", (event) => {
  document.title = `FAIL: ${event.message}`;
});

const app = (
  id: string,
  name: string,
  org: string,
  more: Partial<MemoryPart> = {},
): MemoryPart => ({
  id: `apps/${id}`,
  group: "apps",
  name,
  org,
  environment: "shop/production",
  bytes: 0,
  ...more,
});
const parts = [
  app("dock_p1_e1_s1_r4", "web", "acme"),
  app("dock_p2_e2_s5_r9", "web", "globex"),
  app("dock_p1_e1_s2_r1", "db", "acme"),
  app("dock_p1_e1_s2_wal", "db", "acme", { backup: true }),
  app("dock_p3_e3_s7_r2", "api", "acme", { environment: "blog/production" }),
];
/** The parts with new sizes, biggest first, as a live update sends them. */
const usage = (round: number): ServerUsage => ({
  time: "2026-12-20T10:00:00Z",
  cpu_percent: 12,
  load1: 0.4,
  cpus: 4,
  memory_used_bytes: 2 << 29,
  memory_total_bytes: 8 * 2 ** 30,
  disk_used_bytes: 0,
  disk_total_bytes: 0,
  disks: [],
  memory_parts: parts
    .map((p, i) => ({
      ...p,
      bytes: (1 + ((i * 2 + round * 3) % parts.length)) * (32 << 20),
    }))
    .sort((a, b) => b.bytes - a.bytes),
});

const host = document.getElementById("root");
if (!host) throw new Error("#root is missing");
const root = createRoot(host);
const show = (round: number) =>
  flushSync(() => root.render(<MemoryBreakdown usage={usage(round)} />));
show(0);
const toggle = host.querySelector<HTMLButtonElement>("button[aria-expanded]");
if (!toggle) throw new Error("The Apps group has no toggle");
flushSync(() => toggle.click());

/** The text of each part's cells: name, memory, share, environment. */
const rows = () =>
  [...host.querySelectorAll("tbody tr")]
    .slice(1)
    .map((tr) => [...tr.children].map((td) => td.textContent ?? ""));
for (let round = 1; round <= 12; round++) {
  show(round);
  check(
    rows().length === parts.length,
    `Update ${round} must leave ${parts.length} rows, not ${rows().length}`,
  );
}

const labels = rows().map((cells) => `${cells[0]} | ${cells[3]}`);
check(
  new Set(labels).size === parts.length,
  `No two rows may read the same: ${labels.join("; ")}`,
);
const places = rows().map((cells) => cells[3]);
check(
  places.includes("acme/shop/production") &&
    places.includes("globex/shop/production"),
  `An environment two organizations have must say whose it is: ${places.join("; ")}`,
);
check(
  places.includes("blog/production"),
  "An environment one organization has must not name it",
);

document.title = "PASS: memory table";
const results = document.getElementById("results");
if (results) results.textContent = `PASS at ${innerWidth}px`;
console.log(document.title, innerWidth);
