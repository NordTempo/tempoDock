import assert from "node:assert/strict";
import { test } from "node:test";
import { releaseWhat, rollbackTarget } from "./releases.ts";

const r = (
  number: number,
  status: "active" | "superseded" | "failed",
  image_id = `img${number}`,
  from_release?: number,
) => ({ number, status, image_id, from_release });

test("a rollback goes back to the newest replaced release", () => {
  const releases = [r(33, "failed"), r(32, "active"), r(31, "superseded")];
  assert.equal(rollbackTarget(releases)?.number, 31);
});

test("a rollback skips the release the serving one copies", () => {
  const releases = [
    r(33, "active", "img31", 31),
    r(32, "superseded"),
    r(31, "superseded"),
  ];
  assert.equal(rollbackTarget(releases)?.number, 32);
  assert.equal(
    rollbackTarget([r(33, "active", "img31", 31), r(31, "superseded")]),
    undefined,
  );
});

test("a release is named by its commit, else its image", () => {
  assert.equal(
    releaseWhat({
      commit: {
        sha: "5d1e0a2ffff",
        message: "fix cart price\n\nlong",
        author: "ada",
      },
      image_ref: "app:1",
      image_id: "sha256:abc",
    }),
    "5d1e0a2 fix cart price",
  );
  assert.equal(
    releaseWhat({ image_ref: "", image_id: "sha256:0123456789abcdef" }),
    "0123456789ab",
  );
});
