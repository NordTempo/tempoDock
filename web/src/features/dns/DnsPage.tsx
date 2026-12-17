import { Link } from "@tanstack/react-router";
import { type FormEvent, lazy, Suspense, useContext, useState } from "react";
import { useOrg } from "../../shell/location";
import { ago } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  ErrorText,
  Page,
  PageBar,
  Panel,
  SectionHead,
  StateText,
} from "../../ui/kit";
import {
  ConnectionRow,
  faint,
  RetryFailed,
  Scope,
  TokenForm,
  ZoneChange,
} from "../cloudflare/CloudflareConnection";
import {
  type Cloudflare,
  type CloudflareScope,
  useCloudflare,
} from "../cloudflare/data";
import { useValidation } from "../create/form";
import { OrgSettingsBar } from "../org/SettingsBar";
import {
  type DNSConnection,
  type DNSCredentials,
  type DNSProvider,
  fieldLabel,
  providers,
  useAddDNS,
  useDNS,
  useRefreshDNS,
  useRemoveDNS,
  useUpdateDNS,
} from "./data";

// The DNS page: every DNS connection of the level, Cloudflare's (tunnels,
// routes, redirects) and other providers' (A/AAAA records, wildcard
// certificates) in one table. The console's holds the platform's, an
// org's settings its own; ?tab=redirects holds the level's Cloudflare
// redirects.

const Redirects = lazy(() => import("../cloudflare/Redirects"));

/** The page's tabs; connections is the address without ?tab. */
export type DnsTab = "connections" | "redirects";

type Kind = "cloudflare" | DNSProvider;
type Editing = { kind: "cloudflare" | "dns"; name: string };

const kinds: Kind[] = [
  "cloudflare",
  "hetzner",
  "route53",
  "digitalocean",
  "ovh",
  "porkbun",
];
const kindTitle = (k: Kind) =>
  k === "cloudflare" ? "Cloudflare" : providers[k].title;

const flag = (scope: CloudflareScope) =>
  scope === "platform" ? " --platform" : "";

export function DnsPage({
  scope,
  tab,
}: {
  scope: CloudflareScope;
  tab: DnsTab;
}) {
  const cloudflare = useCloudflare(scope);
  const dns = useDNS(scope);
  const [adding, setAdding] = useState<Kind>();
  const [addingRedirect, setAddingRedirect] = useState(false);
  const [editing, setEditing] = useState<Editing>();
  const [saved, setSaved] = useState<Cloudflare>();
  const editedCf =
    editing?.kind === "cloudflare"
      ? cloudflare.find((c) => c.name === editing.name)
      : undefined;
  const editedDns =
    editing?.kind === "dns"
      ? dns.find((c) => c.name === editing.name)
      : undefined;
  const any = cloudflare.length + dns.length > 0;
  const edit = (e: Editing) => {
    setAdding(undefined);
    setEditing(e);
  };
  const actions =
    tab === "redirects" ? (
      <Button primary onClick={() => setAddingRedirect(true)}>
        Add redirect
      </Button>
    ) : (
      <>
        {scope === "platform" && any && <RetryFailed />}
        {!adding && (
          <Button
            primary
            onClick={() => {
              setEditing(undefined);
              setAdding("cloudflare");
            }}
          >
            Add connection
          </Button>
        )}
      </>
    );
  return (
    <Scope.Provider value={scope}>
      {scope === "platform" ? (
        <PageBar title="DNS" actions={actions} />
      ) : (
        <OrgSettingsBar actions={actions} />
      )}
      <Tabs />
      {tab === "redirects" ? (
        <Suspense>
          <Redirects
            scope={scope}
            adding={addingRedirect}
            onAdding={setAddingRedirect}
          />
        </Suspense>
      ) : (
        <Page>
          <section
            aria-labelledby="connections"
            className="flex flex-col gap-2"
          >
            <SectionHead id="connections">Connections</SectionHead>
            {any ? (
              <Panel>
                <table>
                  <thead>
                    <tr>
                      <th>Name</th>
                      <th>Provider</th>
                      <th>Account</th>
                      <th>Zones</th>
                      <th>Used for</th>
                      {scope === "platform" && <th>Shared</th>}
                      <th>Status</th>
                      <th>Changed</th>
                      <th />
                    </tr>
                  </thead>
                  <tbody>
                    {cloudflare.map((c) => (
                      <ConnectionRow
                        key={`cloudflare:${c.name}`}
                        connection={c}
                        saved={saved?.name === c.name ? saved : undefined}
                        onEdit={() =>
                          edit({ kind: "cloudflare", name: c.name })
                        }
                      />
                    ))}
                    {dns.map((c) => (
                      <DnsRow
                        key={`dns:${c.name}`}
                        connection={c}
                        onEdit={() => edit({ kind: "dns", name: c.name })}
                      />
                    ))}
                  </tbody>
                </table>
              </Panel>
            ) : (
              !adding && (
                <p className="max-w-[70ch] py-2 text-mut">
                  {scope === "platform"
                    ? "No connection. With a Cloudflare API token, Dock runs each server's tunnel and adds domains from your zones through it. With another provider's credentials, it points domains at a server's public addresses and gets wildcard certificates for base domains in its zones. Without one, DNS is set up by hand."
                    : "No connection of this organization's own. Domains can use the zones the platform shares; to add domains from your own zones, connect their DNS provider here."}
                </p>
              )
            )}
            {adding && (
              <div className="flex flex-col gap-3.5 border-t border-line pt-3.5">
                <fieldset className="flex flex-wrap items-center gap-1.5">
                  <legend className="sr-only">Provider</legend>
                  {kinds.map((k) => (
                    <Button
                      key={k}
                      small
                      primary={k === adding}
                      aria-pressed={k === adding}
                      onClick={() => setAdding(k)}
                    >
                      {kindTitle(k)}
                    </Button>
                  ))}
                </fieldset>
                {adding === "cloudflare" ? (
                  <TokenForm onClose={() => setAdding(undefined)} />
                ) : (
                  <CredentialsForm
                    key={adding}
                    provider={adding}
                    onClose={() => setAdding(undefined)}
                  />
                )}
              </div>
            )}
            {(editedCf || editedDns) && (
              <div className="border-t border-line pt-3.5">
                {editedCf && (
                  <TokenForm
                    key={editedCf.name}
                    connection={editedCf}
                    onSaved={setSaved}
                    onClose={() => setEditing(undefined)}
                  />
                )}
                {editedDns && (
                  <CredentialsForm
                    key={editedDns.name}
                    provider={editedDns.provider}
                    connection={editedDns}
                    onClose={() => setEditing(undefined)}
                  />
                )}
              </div>
            )}
          </section>
        </Page>
      )}
    </Scope.Provider>
  );
}

function Tabs() {
  const scope = useContext(Scope);
  const org = useOrg();
  const tabs = [
    { label: "Connections", search: { tab: undefined } },
    { label: "Redirects", search: { tab: "redirects" as const } },
  ];
  const active = { includeSearch: true, explicitUndefined: true };
  return (
    <div className="border-b border-line">
      <nav
        aria-label="DNS"
        className="tabs mx-auto flex w-full max-w-page gap-0.5 overflow-x-auto px-4 py-2 whitespace-nowrap sm:px-7"
      >
        {tabs.map((t) =>
          scope === "platform" ? (
            <Link
              key={t.label}
              to="/console/dns"
              search={t.search}
              activeOptions={active}
            >
              {t.label}
            </Link>
          ) : (
            <Link
              key={t.label}
              to="/$org/settings/dns"
              params={{ org }}
              search={t.search}
              activeOptions={active}
            >
              {t.label}
            </Link>
          ),
        )}
      </nav>
    </div>
  );
}

function DnsRow({
  connection: c,
  onEdit,
}: {
  connection: DNSConnection;
  onEdit: () => void;
}) {
  const scope = useContext(Scope);
  const refresh = useRefreshDNS(scope);
  const remove = useRemoveDNS(scope);
  const update = useUpdateDNS(scope);
  const [confirming, setConfirming] = useState(false);
  const zones = c.zones ?? [];
  return (
    <tr>
      <td className="py-2 font-mono">{c.name}</td>
      <td className="py-2">{providers[c.provider].title}</td>
      <td className="py-2">{faint}</td>
      <td className="py-2 font-mono whitespace-normal">
        {zones.length > 0 ? zones.join(", ") : faint}
        {refresh.data && <ZoneChange change={refresh.data} />}
      </td>
      <td className="py-2">
        {c.records > 0
          ? `${c.records} ${c.records === 1 ? "domain" : "domains"}`
          : faint}
      </td>
      {scope === "platform" && (
        <td className="py-2">
          <Act
            small
            cli={`dock dns set ${c.name} --platform --shared=${!c.shared}`}
            disabled={update.isPending}
            title="Shared: organizations may add domains from its zones"
            onClick={() =>
              update.mutate({ name: c.name, change: { shared: !c.shared } })
            }
          >
            {c.shared ? "Shared" : "Not shared"}
          </Act>
        </td>
      )}
      <td className="py-2 whitespace-normal">
        {c.status === "ok" ? (
          <StateText state={{ tone: "ok", glyph: "●", label: "working" }} />
        ) : (
          <>
            <StateText state={{ tone: "fail", glyph: "✕", label: "invalid" }} />{" "}
            <span className="text-mut">{c.status_reason}</span>
          </>
        )}
      </td>
      <td className="py-2 text-mut">
        {ago(c.updated_at)} · {c.updated_by}
      </td>
      <td className="w-full py-1.5 text-right">
        <span className="inline-flex items-center gap-3">
          <ErrorText error={refresh.error ?? update.error} />
          <Act
            small
            cli={`dock dns refresh ${c.name}${flag(scope)}`}
            disabled={refresh.isPending}
            onClick={() => refresh.mutate(c.name)}
          >
            {refresh.isPending ? "Refreshing…" : "Refresh zones"}
          </Act>
          <Button small onClick={onEdit}>
            Change credentials
          </Button>
          <Button danger small onClick={() => setConfirming(true)}>
            Remove
          </Button>
          {confirming && (
            <Confirm
              danger
              action={`Remove ${c.name}`}
              cli={`dock dns remove ${c.name}${flag(scope)}`}
              pending={remove.isPending}
              error={remove.error}
              onConfirm={() =>
                remove.mutate(c.name, {
                  onSuccess: () => setConfirming(false),
                })
              }
              onCancel={() => {
                remove.reset();
                setConfirming(false);
              }}
            >
              Dock forgets these credentials. Its domains move to another
              connection that has their zone; the records of the rest stay at{" "}
              {providers[c.provider].title}.
            </Confirm>
          )}
        </span>
      </td>
    </tr>
  );
}

const endpoints = ["ovh-eu", "ovh-ca", "ovh-us"] as const;

function CredentialsForm({
  provider,
  connection,
  onClose,
}: {
  provider: DNSProvider;
  connection?: DNSConnection;
  onClose: () => void;
}) {
  const scope = useContext(Scope);
  const add = useAddDNS(scope);
  const update = useUpdateDNS(scope);
  const p = providers[provider];
  const [name, setName] = useState(connection?.name ?? "");
  const [values, setValues] = useState<DNSCredentials>({});
  const [endpoint, setEndpoint] = useState<(typeof endpoints)[number] | "">(
    connection ? "" : endpoints[0],
  );
  const pending = add.isPending || update.isPending;
  const v = useValidation();
  const missing = p.fields.filter((f) => !values[f]?.trim());
  const nameError = v.required(
    !connection && !name.trim(),
    "Name the connection, like hetzner.",
  );

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!v.check((!!connection || !!name.trim()) && missing.length === 0))
      return;
    const credentials: DNSCredentials = {
      ...Object.fromEntries(p.fields.map((f) => [f, values[f]?.trim()])),
      ...(provider === "ovh" && endpoint && { endpoint }),
    };
    if (!connection) {
      add.mutate(
        { name: name.trim(), provider, credentials },
        { onSuccess: onClose },
      );
      return;
    }
    update.mutate(
      { name: connection.name, change: { credentials } },
      { onSuccess: onClose },
    );
  };

  const vars = p.fields.map((f) => `"$${f.toUpperCase()}"`).join(" ");
  const ovh = provider === "ovh" && endpoint ? ` --endpoint ${endpoint}` : "";
  const cli = connection
    ? `printf '%s\\n' ${vars} | dock dns set ${connection.name} --credentials-stdin${ovh}${flag(scope)}`
    : `printf '%s\\n' ${vars} | dock dns add ${name.trim() || "<name>"} --provider ${provider} --credentials-stdin${ovh}${flag(scope)}`;
  return (
    <form
      ref={v.form}
      aria-label={
        connection
          ? `New credentials for ${connection.name}`
          : `Add ${p.title} connection`
      }
      className="flex max-w-[760px] flex-col gap-3.5"
      onKeyDown={(e) => e.key === "Escape" && onClose()}
      onSubmit={submit}
    >
      <div className="flex flex-wrap gap-3">
        {!connection && (
          <label className="flex flex-[1_1_160px] flex-col gap-1.5">
            <span>Name</span>
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder={provider}
              aria-invalid={!!nameError}
              className={`field font-mono ${nameError ? "border-fail" : ""}`}
            />
            {nameError && (
              <span role="alert" className="text-xs text-fail">
                {nameError}
              </span>
            )}
          </label>
        )}
        {provider === "ovh" && (
          <label className="flex flex-[1_1_120px] flex-col gap-1.5">
            <span>Endpoint</span>
            <select
              value={endpoint}
              onChange={(e) =>
                setEndpoint(e.target.value as (typeof endpoints)[number] | "")
              }
              className="field font-mono"
            >
              {connection && <option value="">unchanged</option>}
              {endpoints.map((e) => (
                <option key={e}>{e}</option>
              ))}
            </select>
          </label>
        )}
        {p.fields.map((f) => {
          const error = v.required(
            !values[f]?.trim(),
            `Paste the ${fieldLabel(provider, f).toLowerCase()}.`,
          );
          return (
            <label key={f} className="flex flex-[3_1_240px] flex-col gap-1.5">
              <span>{fieldLabel(provider, f)}</span>
              <input
                type={f === "key_id" ? "text" : "password"}
                value={values[f] ?? ""}
                onChange={(e) =>
                  setValues((old) => ({ ...old, [f]: e.target.value }))
                }
                autoComplete="new-password"
                aria-invalid={!!error}
                className={`field font-mono ${error ? "border-fail" : ""}`}
              />
              {error && (
                <span role="alert" className="text-xs text-fail">
                  {error}
                </span>
              )}
            </label>
          );
        })}
      </div>
      <p className="text-mut">
        {p.hint} Dock adds and removes only the values it made, and never
        changes a record that points somewhere else.
      </p>
      <ErrorText error={add.error ?? update.error} />
      <div className="flex items-center gap-2.5">
        <Act primary type="submit" cli={cli} disabled={pending}>
          {pending
            ? "Checking the credentials…"
            : connection
              ? "Save credentials"
              : "Add connection"}
        </Act>
        <Button onClick={onClose}>Cancel</Button>
        <span className="text-xs text-fail">
          {v.problem([
            !connection && !name.trim() && "a name",
            missing.length > 0 &&
              missing
                .map((f) => fieldLabel(provider, f).toLowerCase())
                .join(", "),
          ])}
        </span>
      </div>
    </form>
  );
}
