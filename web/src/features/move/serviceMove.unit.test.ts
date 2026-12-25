// The progress of a move of services. Run by `pnpm check:unit`.
import assert from "node:assert/strict";
import { test } from "node:test";
import { movingFact, type ServiceMove } from "./serviceMove.ts";

test("a row says what its service is doing while the move runs", () => {
  const move = {
    id: 1,
    project: "tickets",
    environment: "production",
    to_project: "club",
    to_environment: "production",
    status: "running",
    step: "start",
    services: [
      { service: "db", name: "db", how: "stops", status: "started" },
      { service: "web", name: "web", how: "waits", status: "stopped" },
      { service: "site", name: "site", how: "beside", status: "healthy" },
    ],
    created_by: "ada@acme.example",
    started_at: "2026-12-25T10:00:00Z",
  } satisfies ServiceMove;
  const facts = ["db", "web", "site", "other"].map((s) => movingFact(move, s));
  assert.deepEqual(facts, [
    "restarting in club, its data stays in place",
    "restarting in club, its requests wait",
    "runs in club",
    undefined,
  ]);
  assert.equal(
    movingFact({ ...move, to_project: "" }, "site"),
    "runs in another project",
  );
  assert.equal(movingFact({ ...move, status: "succeeded" }, "db"), undefined);
});
