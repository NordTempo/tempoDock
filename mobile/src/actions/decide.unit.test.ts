import assert from "node:assert/strict";
import { test } from "node:test";
import { decision } from "./decide.ts";

test("only approve and deny decide", () => {
  assert.equal(decision("approve"), "approve");
  assert.equal(decision("deny"), "deny");
  for (const other of [undefined, "", "reject", "APPROVE", ["approve"]]) {
    assert.equal(decision(other), undefined);
  }
});
