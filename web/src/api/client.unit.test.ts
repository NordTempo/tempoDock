import assert from "node:assert/strict";
import { test } from "node:test";
import { appModules } from "../../scripts/lib/appModules.ts";

const load = await appModules();
const { ApiError, body } =
  await load<typeof import("./client.ts")>("/src/api/client.ts");

const failure = (request: Parameters<typeof body>[0]) =>
  body(request).then(
    () => assert.fail("it succeeded"),
    (e: unknown) => {
      assert.ok(e instanceof ApiError);
      return e;
    },
  );

test("a network failure has a plain message, not fetch's own", async () => {
  const e = await failure(Promise.reject(new TypeError("Failed to fetch")));
  assert.equal(e.status, 0);
  assert.doesNotMatch(e.message, /Failed to fetch/);
});

test("a proxy's error page says Dock's server didn't answer", async () => {
  const e = await failure(
    Promise.resolve({
      error: "<html>bad gateway</html>",
      response: new Response(null, { status: 502, statusText: "Bad Gateway" }),
    }),
  );
  assert.equal(e.status, 502);
  assert.match(e.message, /didn't answer/);
});

test("a problem document's detail is the message", async () => {
  const e = await failure(
    Promise.resolve({
      error: { status: 409, code: "conflict", detail: "r5 is deploying" },
      response: new Response(null, { status: 409 }),
    }),
  );
  assert.equal(e.message, "r5 is deploying");
});
