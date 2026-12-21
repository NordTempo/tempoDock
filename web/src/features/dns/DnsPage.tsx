import { Link } from "@tanstack/react-router";
import {
  type FormEvent,
  lazy,
  type ReactNode,
  Suspense,
  useContext,
  useState,
} from "react";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { Dialog } from "../../ui/Dialog";
import { plural } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  ErrorText,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  Page,
  PageBar,
  Panel,
} from "../../ui/kit";
import {
  ConnectionCells,
  ConnectionRow,
  RetryFailed,
  Scope,
  ShareItem,
  TokenForm,
} from "../cloudflare/CloudflareConnection";
import {
  type Cloudflare,
  type CloudflareScope,
  useCloudflare,
} from "../cloudflare/data";
import {
  Field,
  Fields,
  Footer,
  input,
  invalid,
  useValidation,
} from "../create/form";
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
  const add = () =>
    tab === "redirects" ? setAddingRedirect(true) : setAdding("cloudflare");
  useShortcuts([
    {
      key: "n",
      label: tab === "redirects" ? "add redirect" : "add connection",
      run: add,
    },
  ]);
  const actions = (
    <>
      {tab === "connections" && scope === "platform" && any && <RetryFailed />}
      <Button primary onClick={add}>
        {tab === "redirects" ? "Add redirect" : "Add connection"} <kbd>N</kbd>
      </Button>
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
          {any ? (
            <Panel>
              <table>
                <thead>
                  <tr>
                    <th>Name</th>
                    <th className="max-sm:hidden">Provider</th>
                    <th className="max-sm:hidden">Zones</th>
                    <th className="max-sm:hidden">Used for</th>
                    {scope === "platform" && (
                      <th className="max-sm:hidden">Shared</th>
                    )}
                    <th className="max-sm:hidden">Status</th>
                    <th className="max-sm:hidden">Changed</th>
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
                        setEditing({ kind: "cloudflare", name: c.name })
                      }
                    />
                  ))}
                  {dns.map((c) => (
                    <DnsRow
                      key={`dns:${c.name}`}
                      connection={c}
                      onEdit={() => setEditing({ kind: "dns", name: c.name })}
                    />
                  ))}
                </tbody>
              </table>
            </Panel>
          ) : (
            <p className="max-w-[70ch] text-mut">
              {scope === "platform"
                ? "No connections, so DNS records are set by hand. Connect Cloudflare or another provider and Dock makes them for your domains."
                : "No connections of this organization's own. Domains can use the zones the platform shares; connect a provider to use your own."}
            </p>
          )}
          {adding && (
            <Dialog
              title="Add DNS connection"
              onClose={() => setAdding(undefined)}
            >
              {adding === "cloudflare" ? (
                <TokenForm
                  provider={
                    <ProviderField value={adding} onChange={setAdding} />
                  }
                  onClose={() => setAdding(undefined)}
                />
              ) : (
                <CredentialsForm
                  key={adding}
                  provider={adding}
                  choice={<ProviderField value={adding} onChange={setAdding} />}
                  onClose={() => setAdding(undefined)}
                />
              )}
            </Dialog>
          )}
          {editedCf && (
            <Dialog
              title={`New token for ${editedCf.name}`}
              onClose={() => setEditing(undefined)}
            >
              <TokenForm
                connection={editedCf}
                onSaved={setSaved}
                onClose={() => setEditing(undefined)}
              />
            </Dialog>
          )}
          {editedDns && (
            <Dialog
              title={`New credentials for ${editedDns.name}`}
              onClose={() => setEditing(undefined)}
            >
              <CredentialsForm
                provider={editedDns.provider}
                connection={editedDns}
                onClose={() => setEditing(undefined)}
              />
            </Dialog>
          )}
        </Page>
      )}
    </Scope.Provider>
  );
}

function ProviderField({
  value,
  onChange,
}: {
  value: Kind;
  onChange: (kind: Kind) => void;
}) {
  return (
    <Field label="Provider">
      <select
        value={value}
        onChange={(e) => {
          const kind = kinds.find((k) => k === e.target.value);
          if (kind) onChange(kind);
        }}
        className="field py-[5px]"
      >
        {kinds.map((k) => (
          <option key={k} value={k}>
            {kindTitle(k)}
          </option>
        ))}
      </select>
    </Field>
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
        className="tabs mx-auto flex w-full max-w-page gap-0.5 overflow-x-auto px-1 whitespace-nowrap sm:px-4"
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
  return (
    <tr className="*:align-middle hover:bg-hover">
      <ConnectionCells
        name={c.name}
        provider={providers[c.provider].title}
        zones={c.zones ?? []}
        change={refresh.data}
        usedFor={c.records > 0 ? plural(c.records, "domain") : undefined}
        shared={c.shared}
        status={c.status}
        reason={c.status_reason}
        updated={{ at: c.updated_at, by: c.updated_by }}
      />
      <td className="py-1.5 text-right sm:w-full">
        <span className="inline-flex items-center gap-2">
          <ErrorText error={refresh.error ?? update.error} />
          <Act
            small
            cli={`dock dns refresh ${c.name}${flag(scope)}`}
            disabled={refresh.isPending}
            onClick={() => refresh.mutate(c.name)}
          >
            {refresh.isPending ? "Refreshing…" : "Refresh zones"}
          </Act>
          <MoreMenu label={`More for ${c.name}`}>
            {(close) => (
              <>
                <MoreItem close={close} onClick={onEdit}>
                  Change credentials…
                </MoreItem>
                {scope === "platform" && (
                  <ShareItem
                    close={close}
                    shared={c.shared}
                    cli={`dock dns set ${c.name} --platform --shared=${!c.shared}`}
                    disabled={update.isPending}
                    onChange={(shared) =>
                      update.mutate({ name: c.name, change: { shared } })
                    }
                  />
                )}
                <MoreSeparator />
                <MoreItem
                  close={close}
                  danger
                  onClick={() => setConfirming(true)}
                >
                  Remove…
                </MoreItem>
              </>
            )}
          </MoreMenu>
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
  choice,
  onClose,
}: {
  provider: DNSProvider;
  /** The provider choice of a new connection, its first field. */
  choice?: ReactNode;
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
      className="flex flex-col gap-4"
      onSubmit={submit}
    >
      <Fields>
        {choice}
        {!connection && (
          <Field label="Name" error={nameError}>
            <input
              data-autofocus
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder={provider}
              spellCheck={false}
              aria-invalid={!!nameError}
              className={`${input} ${invalid(nameError)}`}
            />
          </Field>
        )}
        {provider === "ovh" && (
          <Field label="Endpoint">
            <select
              value={endpoint}
              onChange={(e) =>
                setEndpoint(endpoints.find((x) => x === e.target.value) ?? "")
              }
              className={input}
            >
              {connection && <option value="">unchanged</option>}
              {endpoints.map((e) => (
                <option key={e}>{e}</option>
              ))}
            </select>
          </Field>
        )}
        {p.fields.map((f) => {
          const error = v.required(
            !values[f]?.trim(),
            `Paste the ${fieldLabel(provider, f).toLowerCase()}.`,
          );
          return (
            <Field key={f} label={fieldLabel(provider, f)} error={error}>
              <input
                type={f === "key_id" ? "text" : "password"}
                value={values[f] ?? ""}
                onChange={(e) =>
                  setValues((old) => ({ ...old, [f]: e.target.value }))
                }
                autoComplete="new-password"
                aria-invalid={!!error}
                className={`${input} ${invalid(error)}`}
              />
            </Field>
          );
        })}
      </Fields>
      <p className="text-xs text-mut">
        {p.hint} Dock adds and removes only the values it made, and never
        changes a record that points somewhere else.
      </p>
      <Footer
        submit={
          pending
            ? "Checking the credentials…"
            : connection
              ? "Save credentials"
              : "Add connection"
        }
        pending={pending}
        problem={v.problem([
          !connection && !name.trim() && "a name",
          ...missing.map((f) => `the ${fieldLabel(provider, f).toLowerCase()}`),
        ])}
        error={add.error ?? update.error}
        cli={[cli]}
        onClose={onClose}
      />
    </form>
  );
}
