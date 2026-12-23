import { Link } from "@tanstack/react-router";
import { Suspense, useState } from "react";
import { useRevokeToken } from "../../data/mutations";
import { useIsAdmin, useIsOperator } from "../../data/queries";
import type { Token } from "../../data/types";
import { useOrg } from "../../shell/location";
import { ago } from "../../ui/format";
import {
  Actor,
  actorKind,
  Confirm,
  Long,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  Panel,
} from "../../ui/kit";
import { AgentAccess } from "../access/AgentAccess";

/**
 * Tokens: the name opens its activity; its grants and groups (database
 * access among them, admins) and revoking are in the row's menu. `mine`
 * leaves out who created them, for the caller's own on their account.
 */
export function TokenTable({
  tokens,
  mine = false,
}: {
  tokens: Token[];
  mine?: boolean;
}) {
  if (tokens.length === 0) return <p className="text-mut">No tokens yet.</p>;
  return (
    <Panel>
      <table>
        <thead>
          <tr>
            <th>Name</th>
            <th>Scope</th>
            <th className="max-sm:hidden">Limited to</th>
            {!mine && <th className="max-md:hidden">Created by</th>}
            <th className="max-sm:hidden">Last used</th>
            <th className="max-sm:hidden">Expires</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {tokens.map((token) => (
            <TokenRow
              key={token.id}
              token={token}
              mine={mine}
              made={
                tokens.filter(
                  (t) => t.created_by === token.name && !t.revoked_at,
                ).length
              }
            />
          ))}
        </tbody>
      </table>
    </Panel>
  );
}

const longDay = (iso: string) =>
  new Date(iso).toLocaleDateString("en", {
    month: "short",
    day: "numeric",
    year: "numeric",
  });

function TokenRow({
  token,
  mine,
  made,
}: {
  token: Token;
  mine: boolean;
  made: number;
}) {
  const revoke = useRevokeToken();
  const admin = useIsAdmin();
  const org = useOrg();
  const operator = useIsOperator();
  const [confirming, setConfirming] = useState(false);
  const [access, setAccess] = useState(false);
  const expired =
    !!token.expires_at && Date.parse(token.expires_at) < Date.now();
  const dead = !!token.revoked_at || expired;
  const limit = token.project && (
    <>
      {token.project}
      {token.environment && (
        <>
          /<wbr />
          {token.environment}
        </>
      )}
    </>
  );
  const used = token.last_used_at ? ago(token.last_used_at) : "never";
  const expires = token.revoked_at
    ? "revoked"
    : !token.expires_at
      ? "never"
      : expired
        ? "expired"
        : longDay(token.expires_at);
  const manage = admin && !dead && token.origin === "manual";
  return (
    <>
      <tr className={`*:align-middle ${dead ? "text-faint" : ""}`}>
        <td className="py-2 max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
          <Long className="max-w-[clamp(160px,13vw,280px)]">
            <Link
              to={operator ? "/console/audit" : "/$org/activity"}
              params={{ org }}
              search={{ actor: token.name }}
              title={`What ${token.name} did`}
              className={dead ? "text-faint" : "text-info hover:underline"}
            >
              ◇ {token.name}
            </Link>
            {mine && token.origin === "cli_login" && (
              <span className="text-mut"> via dock login</span>
            )}
          </Long>
          <span className="block text-2xs text-mut sm:hidden">
            {limit ?? "all projects"} · used {used}
            {token.revoked_at || expired
              ? ` · ${expires}`
              : token.expires_at && ` · ends ${expires}`}
          </span>
          {!mine && (
            <span className="block text-2xs text-mut md:hidden">
              by {token.created_by}
              {token.origin === "cli_login" && " via dock login"}
            </span>
          )}
        </td>
        <td className="py-2">
          {token.scope}
          {token.operator && (
            <span
              className="block text-2xs text-warn"
              title="From before platform tokens: it also runs the platform until an operator splits it in Console › Tokens"
            >
              also runs the platform
            </span>
          )}
          {token.approver && (
            <span
              className="block text-2xs text-warn"
              title="A phone's login: it approves and rejects access requests. Revoke it if it isn't your phone"
            >
              approves access requests
            </span>
          )}
        </td>
        <td className="py-2 font-mono max-sm:hidden">
          <Long className="max-w-[clamp(144px,10vw,240px)]">
            {limit ?? <span className="font-sans text-mut">all projects</span>}
          </Long>
        </td>
        {!mine && (
          <td className="py-2 max-md:hidden">
            <Long className="max-w-[clamp(160px,13vw,240px)]">
              <Actor
                name={token.created_by}
                kind={actorKind(token.created_by)}
              />
              {token.origin === "cli_login" && (
                <span className="text-mut"> via dock login</span>
              )}
            </Long>
          </td>
        )}
        <td
          className={`py-2 max-sm:hidden ${token.last_used_at ? "" : "text-mut"}`}
        >
          {used}
        </td>
        <td
          className={`py-2 max-sm:hidden ${token.expires_at || token.revoked_at ? "" : "text-mut"}`}
        >
          {expires}
        </td>
        <td className="py-1.5 text-right sm:w-full">
          {(manage || !token.revoked_at) && (
            <MoreMenu label={`More for ${token.name}`}>
              {(close) => (
                <>
                  {manage && (
                    <>
                      <MoreItem
                        close={close}
                        cli={`dock token access ${token.name}`}
                        onClick={() => setAccess(!access)}
                      >
                        {access ? "Hide roles and groups" : "Roles and groups"}
                      </MoreItem>
                      <MoreSeparator />
                    </>
                  )}
                  {!token.revoked_at && (
                    <MoreItem
                      close={close}
                      danger
                      cli={`dock token revoke ${token.id}`}
                      onClick={() => setConfirming(true)}
                    >
                      Revoke…
                    </MoreItem>
                  )}
                </>
              )}
            </MoreMenu>
          )}
          <div className="contents text-left whitespace-normal">
            {confirming && (
              <Confirm
                danger
                action={`Revoke ${token.name}`}
                cli={`dock token revoke ${token.id}`}
                pending={revoke.isPending}
                error={revoke.error}
                onConfirm={() =>
                  revoke.mutate(token.id, {
                    onSuccess: () => setConfirming(false),
                  })
                }
                onCancel={() => setConfirming(false)}
              >
                Anything using it stops working right away
                {token.last_used_at
                  ? ` (last used ${ago(token.last_used_at)})`
                  : ""}
                .{made === 1 && " The token it created keeps working."}
                {made > 1 && ` The ${made} tokens it created keep working.`}{" "}
                This can't be undone.
              </Confirm>
            )}
          </div>
        </td>
      </tr>
      {access && (
        <tr>
          <td colSpan={mine ? 6 : 7}>
            <Suspense fallback={<p className="text-faint">Loading</p>}>
              <AgentAccess id={token.id} name={token.name} />
            </Suspense>
          </td>
        </tr>
      )}
    </>
  );
}
