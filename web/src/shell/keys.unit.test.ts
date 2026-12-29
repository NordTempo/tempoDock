import assert from "node:assert/strict";
import { test } from "node:test";
import { appModules } from "../../scripts/lib/appModules.ts";

const load = await appModules();
const { isModEnter } =
  await load<typeof import("./keys.ts")>("/src/shell/keys.ts");

const press = (init: Partial<KeyboardEvent>) =>
  isModEnter({
    key: "Enter",
    metaKey: false,
    ctrlKey: false,
    defaultPrevented: false,
    ...init,
  } as KeyboardEvent);

test("⌘↵ and Ctrl+Enter apply, a plain Enter doesn't", () => {
  assert.ok(press({ metaKey: true }));
  assert.ok(press({ ctrlKey: true }));
  assert.ok(!press({}));
});

test("⌘↵ that ran a query in the SQL editor doesn't also apply", () => {
  assert.ok(!press({ metaKey: true, defaultPrevented: true }));
});
