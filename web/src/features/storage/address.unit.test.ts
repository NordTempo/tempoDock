// The Storage page's one address field (ADR 2026-12-15-sftp-webdav-backups).
// Run by `pnpm check:unit` (node --test): pure functions, no browser.
import assert from "node:assert/strict";
import { test } from "node:test";
import { formatAddress, parseAddress } from "./address.ts";

test("each kind reads from its address and writes back the same", () => {
  for (const [text, parsed] of [
    [
      "s3://fsn1.your-objectstorage.com/dock-images",
      {
        kind: "s3",
        endpoint: "https://fsn1.your-objectstorage.com",
        bucket: "dock-images",
      },
    ],
    [
      "s3+http://minio.lan:9000/backups",
      { kind: "s3", endpoint: "http://minio.lan:9000", bucket: "backups" },
    ],
    [
      "sftp://u41233@u41233.your-storagebox.de:23",
      {
        kind: "sftp",
        user: "u41233",
        endpoint: "u41233.your-storagebox.de:23",
      },
    ],
    [
      "https://nas.home.lan/remote.php/dav/files/dock",
      {
        kind: "webdav",
        endpoint: "https://nas.home.lan/remote.php/dav/files/dock",
      },
    ],
  ] as const) {
    assert.deepEqual(parseAddress(text), parsed);
    assert.equal(formatAddress({ bucket: "", ...parsed }), text);
  }
});

test("half an address says what it should look like", () => {
  assert.equal(parseAddress("sftp://host").kind, undefined);
  assert.match(parseAddress("sftp://host").error ?? "", /user@host/);
  assert.match(parseAddress("s3://host").error ?? "", /bucket/);
  assert.match(parseAddress("ftp://x").error ?? "", /s3:\/\//);
  assert.deepEqual(parseAddress("  "), { kind: undefined });
});
