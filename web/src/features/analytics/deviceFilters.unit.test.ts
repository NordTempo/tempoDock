import assert from "node:assert/strict";
import { test } from "node:test";
import { deviceFilters } from "./deviceFilters.ts";
import type { Filter } from "./loaders";

const is = (dimension: string, value: string): Filter => ({
  dimension,
  op: "is",
  value,
});

test("a device filter in the bar applies, and beats the page's own tab", () => {
  const page = is("page", "/");
  const mobile = is("device", "mobile");
  const known = ["page", "device"];
  assert.deepEqual(deviceFilters([page, mobile, is("utm", "x")], known), {
    filters: [page, mobile],
    byFilter: true,
  });
  assert.deepEqual(deviceFilters([mobile], known, "desktop"), {
    filters: [mobile],
    byFilter: true,
  });
  assert.deepEqual(deviceFilters([page], known, "desktop"), {
    filters: [page, is("device", "desktop")],
    byFilter: false,
  });
});
