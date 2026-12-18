import assert from "node:assert/strict";
import { test } from "node:test";
import { pushTarget } from "./target.ts";

const accounts = [
  {
    key: "dock.example.com~acme",
    server: "https://dock.example.com",
    org: "acme",
  },
];

test("a push about an alert opens that alert", () => {
  assert.deepEqual(
    pushTarget({ account: "dock.example.com~acme", alert: 42 }, accounts),
    {
      pathname: "/alert/[account]/[id]",
      params: { account: "dock.example.com~acme", id: "42" },
    },
  );
});

test("a push about an error opens its issue page on the server", () => {
  assert.deepEqual(
    pushTarget(
      { account: "dock.example.com~acme", alert: 42, error: 9 },
      accounts,
    ),
    { web: "https://dock.example.com/acme/errors/9" },
  );
});

test("a group of alerts opens the Inbox", () => {
  assert.equal(pushTarget({ account: "dock.example.com~acme" }, accounts), "/");
});

test("a push for an account that signed out opens nothing", () => {
  assert.equal(
    pushTarget({ account: "old~org", alert: 1 }, accounts),
    undefined,
  );
  assert.equal(pushTarget("junk", accounts), undefined);
});

test("Approve on an access request's push opens its alert to approve", () => {
  assert.deepEqual(
    pushTarget(
      { account: "dock.example.com~acme", alert: 7 },
      accounts,
      "approve",
    ),
    {
      pathname: "/alert/[account]/[id]",
      params: { account: "dock.example.com~acme", id: "7", decide: "approve" },
    },
  );
  assert.deepEqual(
    pushTarget(
      { account: "dock.example.com~acme", alert: 7 },
      accounts,
      "other",
    ),
    {
      pathname: "/alert/[account]/[id]",
      params: { account: "dock.example.com~acme", id: "7" },
    },
  );
});
