import type { Merged } from "../data/queries.ts";
import { host } from "./describe.ts";
import { freshness } from "./freshness.ts";
import { Failure, Muted } from "./kit.tsx";

/**
 * The top of a list: one line when no server answers, else each failing
 * account's error; with `age`, how old the data is when that matters
 * (see freshness). Nothing when all is current.
 */
export function Status({
  of,
  age = false,
}: {
  of: Merged<unknown>;
  age?: boolean;
}) {
  const line = freshness(of, age);
  return (
    <>
      {of.offline
        ? null
        : of.failed.map(({ account, error }) => (
            <Failure key={account.key}>
              {host(account.server)}: {error.message}
            </Failure>
          ))}
      {line ? <Muted style={{ marginBottom: 4 }}>{line}</Muted> : null}
    </>
  );
}
