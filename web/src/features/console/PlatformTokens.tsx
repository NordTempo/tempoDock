import { queryOptions, useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api, body, done, list } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/mutations";
import { useIsOperator } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { Dialog } from "../../ui/Dialog";
import { ago } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  CopyButton,
  MoreItem,
  MoreMenu,
  Page,
  PageBar,
  Panel,
} from "../../ui/kit";
import {
  autofocus,
  Field,
  Fields,
  Footer,
  invalid,
  useValidation,
} from "../create/form";

// The platform's tokens (ADR 0080): credentials that run the platform

type Token = components["schemas"]["Token"];
type Role = components["schemas"]["CreatePlatformTokenRequest"]["role"];

const tokensKey = ["console", "tokens"] as const;

export const platformTokensQuery = () =>
  queryOptions({
    queryKey: tokensKey,
    queryFn: () => list(api.GET("/api/v1/console/tokens")),
  });

const useCreate = () =>
  useAction(
    (req: { name: string; role: Role; expires_in_days: number }) =>
      body(api.POST("/api/v1/console/tokens", { body: req })),
    () => [tokensKey, ["audit"]],
  );

const useRevoke = () =>
  useAction(
    (id: number) =>
      done(
        api.DELETE("/api/v1/console/tokens/{id}", {
          params: { path: { id } },
        }),
      ),
    () => [tokensKey, ["audit"]],
    () => "Revoked",
  );

const useSplit = () =>
  useAction(
    (id: number) =>
      body(
        api.POST("/api/v1/console/tokens/{id}/split", {
          params: { path: { id } },
        }),
      ),
    () => [tokensKey, ["audit"]],
  );

function kind(t: Token) {
  if (t.platform === "login") return `platform login of ${t.user}`;
  if (t.platform) return `platform ${t.platform}`;
  if (t.origin === "cli_login") return `legacy: ${t.user}'s dock login`;
  return `legacy: org ${t.org}'s token`;
}

/** Console › Tokens. */
export function PlatformTokensPage() {
  const tokens = useSuspenseQuery(platformTokensQuery()).data;
  const operator = useIsOperator();
  const [creating, setCreating] = useState(false);
  const [secret, setSecret] = useState<{ name: string; secret: string }>();
  const [asking, setAsking] = useState<{
    t: Token;
    what: "revoke" | "split";
  }>();
  const revoke = useRevoke();
  const split = useSplit();
  const close = () => setAsking(undefined);
  useShortcuts(
    operator
      ? [{ key: "n", label: "create token", run: () => setCreating(true) }]
      : [],
  );
  return (
    <>
      <PageBar
        title="Tokens"
        actions={
          operator && (
            <Act
              primary
              cli="dock platform token create <name> --role operator|viewer"
              onClick={() => setCreating(true)}
            >
              Create token <kbd>N</kbd>
            </Act>
          )
        }
      />
      <Page>
        {secret && (
          <section className="flex flex-col gap-2 rounded-panel border border-ok-edge p-4">
            <p>
              <b className="font-semibold">Copy {secret.name} now.</b>{" "}
              <span className="text-mut">The secret is never shown again.</span>
            </p>
            <div className="flex flex-wrap items-center gap-2.5 rounded-ctl border border-line bg-side px-3 py-2.5">
              <code className="min-w-0 flex-1 overflow-x-auto font-mono whitespace-nowrap">
                {secret.secret}
              </code>
              <CopyButton text={secret.secret} primary />
            </div>
            <p className="font-mono text-xs text-mut">
              export DOCK_PLATFORM_TOKEN=… beside DOCK_TOKEN, or: dock login
              &lt;url&gt; --token-stdin
            </p>
            <div>
              <Button small onClick={() => setSecret(undefined)}>
                I've saved it
              </Button>
            </div>
          </section>
        )}
        {creating && (
          <CreateForm
            onCreated={(s) => {
              setCreating(false);
              setSecret(s);
            }}
            onCancel={() => setCreating(false)}
          />
        )}
        {asking?.what === "revoke" && (
          <Confirm
            danger
            title={`Revoke ${asking.t.name}?`}
            action="Revoke"
            cli={`dock platform token revoke ${asking.t.id}`}
            pending={revoke.isPending}
            error={revoke.error}
            onConfirm={() => revoke.mutate(asking.t.id, { onSuccess: close })}
            onCancel={close}
          >
            Whatever uses it can no longer run the platform.
          </Confirm>
        )}
        {asking?.what === "split" && (
          <Confirm
            title={`Split ${asking.t.name}?`}
            action="Split"
            cli={`dock platform token split ${asking.t.id}`}
            pending={split.isPending}
            error={split.error}
            onConfirm={() =>
              split.mutate(asking.t.id, {
                onSuccess: (r) => {
                  close();
                  if (r.platform.secret)
                    setSecret({
                      name: r.platform.token.name,
                      secret: r.platform.secret,
                    });
                },
              })
            }
            onCancel={close}
          >
            It stays the organization's, with its scope and limits, and stops
            running the platform.{" "}
            {asking.t.origin === "cli_login"
              ? "Its person runs dock login --platform for the platform."
              : "A new platform token with the operator role takes that over; put it where the old one ran platform commands."}
          </Confirm>
        )}
        {tokens.length === 0 ? (
          <p className="text-mut">
            No platform tokens. One lets a script or CI read or run the
            platform.
          </p>
        ) : (
          <Panel>
            <table>
              <thead>
                <tr>
                  <th>Token</th>
                  <th className="max-sm:hidden">What</th>
                  <th>Last used</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {tokens.map((t) => (
                  <tr key={t.id} className="*:align-middle hover:bg-hover">
                    <td className="py-2 max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
                      <span className="font-mono">{t.name}</span>
                      <span
                        className={`block text-2xs sm:hidden ${t.operator ? "text-warn" : "text-mut"}`}
                      >
                        {kind(t)}
                      </span>
                    </td>
                    <td
                      className={`py-2 max-sm:hidden ${t.operator ? "text-warn" : ""}`}
                    >
                      {kind(t)}
                    </td>
                    <td className="py-2 text-mut">
                      {t.last_used_at ? ago(t.last_used_at) : "never"}
                    </td>
                    <td className="py-1.5 text-right whitespace-nowrap sm:w-full">
                      {operator && (
                        <span className="inline-flex gap-2">
                          {t.operator && (
                            <Act
                              small
                              cli={`dock platform token split ${t.id}`}
                              onClick={() => setAsking({ t, what: "split" })}
                            >
                              Split
                            </Act>
                          )}
                          <MoreMenu label={`More for ${t.name}`}>
                            {(done) => (
                              <MoreItem
                                close={done}
                                danger
                                cli={`dock platform token revoke ${t.id}`}
                                onClick={() => setAsking({ t, what: "revoke" })}
                              >
                                Revoke…
                              </MoreItem>
                            )}
                          </MoreMenu>
                        </span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </Panel>
        )}
      </Page>
    </>
  );
}

function CreateForm({
  onCreated,
  onCancel,
}: {
  onCreated: (s: { name: string; secret: string }) => void;
  onCancel: () => void;
}) {
  const create = useCreate();
  const [name, setName] = useState("");
  const [role, setRole] = useState<Role>("viewer");
  const [days, setDays] = useState(90);
  const v = useValidation();
  const nameError = v.required(!name.trim(), "Name what uses it.");
  return (
    <Dialog title="Create platform token" onClose={onCancel}>
      <form
        ref={v.form}
        aria-label="Create platform token"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(!!name.trim())) return;
          create.mutate(
            { name: name.trim(), role, expires_in_days: days },
            {
              onSuccess: (c) =>
                onCreated({ name: c.token.name, secret: c.secret }),
            },
          );
        }}
      >
        <Fields>
          <Field label="Name" error={nameError}>
            <input
              ref={autofocus}
              className={`field ${invalid(nameError)}`}
              value={name}
              onChange={(e) => setName(e.target.value)}
              aria-invalid={!!nameError}
              placeholder="backup-check"
            />
          </Field>
          <Field label="Platform role">
            <select
              className="field"
              value={role}
              onChange={(e) =>
                setRole(e.target.value === "operator" ? "operator" : "viewer")
              }
            >
              <option value="viewer">viewer: reads the console</option>
              <option value="operator">operator: runs the platform</option>
            </select>
          </Field>
          <Field label="Expires in" note="Days. 0 for never.">
            <input
              className="field"
              type="number"
              min={0}
              value={days}
              onChange={(e) =>
                setDays(Math.max(0, Math.floor(Number(e.target.value))))
              }
            />
          </Field>
        </Fields>
        <Footer
          submit="Create token"
          pending={create.isPending}
          problem={v.problem([!name.trim() && "a name"])}
          error={create.error}
          cli={[
            `dock platform token create ${name.trim() || "<name>"} --role ${role}${days ? ` --expires ${days}d` : ""}`,
          ]}
          onClose={onCancel}
        />
      </form>
    </Dialog>
  );
}
