import { useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import type { components } from "../../api/schema";
import { useSession } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { Dialog } from "../../ui/Dialog";
import { day } from "../../ui/format";
import {
  Act,
  Confirm,
  CopyButton,
  ErrorText,
  Glyph,
  MoreItem,
  MoreMenu,
  Page,
  PageBar,
} from "../../ui/kit";
import {
  Field,
  Fields,
  Footer,
  input,
  invalid,
  useValidation,
} from "../create/form";
import { kindName, ProviderMark } from "../sso/ProviderMark";
import {
  type Provider,
  signInSettingsQuery,
  ssoProvidersQuery,
  useCreateSSOProvider,
  useDeleteSSOProvider,
  useSetSignInSettings,
  useUpdateSSOProvider,
} from "./signIn";

// The console's Sign-in page (ADR 0065, `dock sso`): the platform's

type Kind = Provider["kind"];

export function SignInPage() {
  const data = useSuspenseQuery(ssoProvidersQuery()).data;
  const providers = data.providers ?? [];
  const redirect = data.redirect_url;
  const signOut = data.logout_redirect_url;
  const [picked, setPicked] = useState<string>();
  const [form, setForm] = useState<"add" | "edit">();
  useShortcuts([
    { key: "n", label: "add a provider", run: () => setForm("add") },
  ]);
  const open = providers.find((p) => p.name === picked) ?? providers[0];
  return (
    <>
      <PageBar
        title="Sign-in"
        actions={
          <Act primary cli="dock sso add" onClick={() => setForm("add")}>
            Add provider <kbd>N</kbd>
          </Act>
        }
      />
      <Page gap="gap-0">
        <Switches
          redirect={redirect}
          signOut={signOut}
          hasProviders={providers.length > 0}
        />
        <div className="flex flex-col lg:flex-row">
          {providers.length > 0 && (
            <ul
              aria-label="Identity providers"
              className="flex flex-col border-line lg:w-[280px] lg:shrink-0 lg:border-r"
            >
              {providers.map((p) => (
                <li key={p.name}>
                  <button
                    type="button"
                    aria-current={p.name === open?.name || undefined}
                    onClick={() => setPicked(p.name)}
                    className="flex w-full items-center gap-2.5 border-b border-soft px-3 py-2.5 text-left hover:bg-hover aria-[current]:bg-sel"
                  >
                    <ProviderMark kind={p.kind} />
                    <span className="min-w-0 flex-1 truncate">{p.label}</span>
                    <span
                      className="font-mono text-xs text-faint"
                      title="People linked"
                    >
                      {p.linked}
                    </span>
                  </button>
                </li>
              ))}
            </ul>
          )}
          <section className="flex min-w-0 flex-1 flex-col gap-4 py-5 lg:px-6">
            {open ? (
              <ProviderView
                key={open.name}
                provider={open}
                last={providers.length === 1}
                onEdit={() => setForm("edit")}
              />
            ) : (
              <p className="max-w-[70ch] text-mut lg:-mx-6">
                No providers, so people sign in with a password or a passkey.
                Add one to let them use Google, GitHub, Microsoft or your own
                identity provider.
              </p>
            )}
          </section>
        </div>
        {form && (
          <ProviderForm
            provider={form === "edit" ? open : undefined}
            redirect={redirect}
            signOut={signOut}
            onClose={() => setForm(undefined)}
            onSaved={setPicked}
          />
        )}
      </Page>
    </>
  );
}

function Switches({
  redirect,
  signOut,
  hasProviders,
}: {
  redirect: string;
  signOut: string;
  hasProviders: boolean;
}) {
  const set = useSuspenseQuery(signInSettingsQuery()).data;
  const change = useSetSignInSettings();
  const me = useSession();
  const [asking, setAsking] = useState<"password" | "invite" | null>(null);
  const close = () => {
    change.reset();
    setAsking(null);
  };
  const passwordBlocked = !set.password_sign_in
    ? undefined
    : !hasProviders
      ? "add a provider first"
      : !me?.sso
        ? "sign in with a provider yourself first"
        : undefined;
  return (
    <div className="flex flex-col gap-2 border-b border-line pb-4">
      <dl className="props">
        <dt>Password sign-in</dt>
        <dd className="flex flex-wrap items-center gap-2">
          <OnOff on={set.password_sign_in} />
          <Act
            small
            cli={`dock sso password-sign-in ${set.password_sign_in ? "off" : "on"}`}
            disabled={change.isPending || !!passwordBlocked}
            reason={passwordBlocked}
            onClick={() =>
              set.password_sign_in
                ? setAsking("password")
                : change.mutate({ password_sign_in: true })
            }
          >
            Turn {set.password_sign_in ? "off" : "on"}
          </Act>
        </dd>
        <dt>Invite only</dt>
        <dd className="flex flex-wrap items-center gap-2">
          <OnOff on={set.invite_only} />
          <Act
            small
            cli={`dock sso invite-only ${set.invite_only ? "off" : "on"}`}
            disabled={change.isPending}
            onClick={() =>
              set.invite_only
                ? setAsking("invite")
                : change.mutate({ invite_only: true })
            }
          >
            Turn {set.invite_only ? "off" : "on"}
          </Act>
        </dd>
        <dt>Redirect URL</dt>
        <dd className="flex min-w-0 flex-wrap items-center gap-2">
          <code className="min-w-0 font-mono text-xs text-sec [overflow-wrap:anywhere]">
            {redirect}
          </code>
          <CopyButton text={redirect} />
        </dd>
        <dt>Sign-out URL</dt>
        <dd className="flex min-w-0 flex-wrap items-center gap-2">
          <code className="min-w-0 font-mono text-xs text-sec [overflow-wrap:anywhere]">
            {signOut}
          </code>
          <CopyButton text={signOut} />
        </dd>
      </dl>
      <p className="text-xs text-mut">
        {set.invite_only
          ? "Providers sign in people with an account here, and make accounts only for people with an open invite."
          : "Providers make an account for anyone they sign in, in no organization until an admin invites or adds them."}
        {!set.password_sign_in &&
          " Passwords are off; to turn them back on from the server: "}
        {!set.password_sign_in && (
          <code className="font-mono text-fg">
            sudo dock admin password-sign-in on
          </code>
        )}
      </p>
      {!asking && <ErrorText error={change.error} />}
      {asking === "password" && (
        <Confirm
          action="Turn off password sign-in"
          cli="dock sso password-sign-in off"
          pending={change.isPending}
          error={change.error}
          onConfirm={() =>
            change.mutate({ password_sign_in: false }, { onSuccess: close })
          }
          onCancel={close}
        >
          The sign-in page shows only the providers and passkeys, and invite
          links make no password accounts. People signed in now stay signed in.
          If every provider breaks, someone with shell access to the server runs{" "}
          <b className="font-mono">sudo dock admin password-sign-in on</b>.
        </Confirm>
      )}
      {asking === "invite" && (
        <Confirm
          action="Turn off invite only"
          cli="dock sso invite-only off"
          pending={change.isPending}
          error={change.error}
          onConfirm={() =>
            change.mutate({ invite_only: false }, { onSuccess: close })
          }
          onCancel={close}
        >
          Anyone a provider signs in gets an account, in no organization. Like
          any account, they can create an organization of their own and deploy
          to your servers. Keep invite only on unless your providers sign in
          only your own people.
        </Confirm>
      )}
    </div>
  );
}

function OnOff({ on }: { on: boolean }) {
  return on ? (
    <span className="text-ok">
      <Glyph char="●" /> on
    </span>
  ) : (
    <span className="text-mut">
      <Glyph char="○" /> off
    </span>
  );
}

const setupHint: Record<Kind, string> = {
  google:
    "In Google Cloud: APIs & Services, Credentials, Create credentials, OAuth client ID, Web application. Add the redirect URL as an authorized redirect URI.",
  github:
    "At GitHub: Settings, Developer settings, OAuth Apps, New OAuth App. The redirect URL is its authorization callback URL. Dock signs people in with the account's primary verified email.",
  microsoft:
    "In Entra ID: App registrations, New registration, single tenant, with the redirect URL and the sign-out URL as Web redirect URIs; then a client secret, and in Token configuration the optional ID token claims email and xms_edov. Dock signs in only people whose email xms_edov vouches for.",
  gitlab:
    "In GitLab: Edit profile (or a group, or the instance's Admin area), Applications, with the scopes openid, email and profile and the redirect URL.",
  okta: "In Okta: Applications, Create App Integration, OIDC, Web Application, with the redirect URL as a sign-in redirect URI and the sign-out URL as a sign-out redirect URI.",
  auth0:
    "In Auth0: Applications, Create Application, Regular Web Application. Add the redirect URL to its Allowed Callback URLs and the sign-out URL to its Allowed Logout URLs; signing out of Auth0 too needs RP-Initiated Logout End Session Endpoint Discovery on in the tenant's Advanced settings.",
  keycloak:
    "In the realm: Clients, Create client, OpenID Connect, Client authentication on, with the redirect URL as a valid redirect URI and the sign-out URL as a valid post logout redirect URI.",
  authentik:
    "In authentik: Applications, Create with provider, OAuth2/OpenID, Confidential, with the redirect URL and the sign-out URL as a post logout redirect URI. The realm is the application's slug.",
  oidc: "Register a web application with the scopes openid, email and profile and the redirect URL, and the sign-out URL as its post-logout redirect URI if it has an end-session endpoint. The issuer must match the provider's tokens exactly, trailing slash included.",
};

function ProviderView({
  provider: p,
  last,
  onEdit,
}: {
  provider: Provider;
  last: boolean;
  onEdit: () => void;
}) {
  const remove = useDeleteSSOProvider();
  const passwordsOff = !useSuspenseQuery(signInSettingsQuery()).data
    .password_sign_in;
  const [asking, setAsking] = useState(false);
  const stays = last && passwordsOff;
  return (
    <>
      <div className="flex flex-wrap items-center gap-2">
        <h2 className="flex-1 text-lg font-semibold">{p.label}</h2>
        <Act small cli={`dock sso set ${p.name}`} onClick={onEdit}>
          Edit
        </Act>
        <MoreMenu label={`More for ${p.label}`}>
          {(close) => (
            <MoreItem
              close={close}
              danger
              cli={`dock sso remove ${p.name}`}
              disabled={stays}
              onClick={() => setAsking(true)}
            >
              {stays
                ? "Remove (the last provider while passwords are off)"
                : "Remove…"}
            </MoreItem>
          )}
        </MoreMenu>
      </div>
      <dl className="props">
        <dt>Kind</dt>
        <dd>{kindName[p.kind]}</dd>
        <dt>Name</dt>
        <dd className="font-mono">{p.name}</dd>
        {p.kind !== "google" && p.issuer && (
          <>
            <dt>Issuer</dt>
            <dd className="font-mono [overflow-wrap:anywhere]">{p.issuer}</dd>
          </>
        )}
        <dt>Client ID</dt>
        <dd className="font-mono [overflow-wrap:anywhere]">{p.client_id}</dd>
        <dt>Client secret</dt>
        <dd className="text-mut">set, never shown</dd>
        <dt>People linked</dt>
        <dd>{p.linked}</dd>
        <dt>Added</dt>
        <dd className="text-mut">
          {day(p.created_at)} by {p.created_by}
        </dd>
      </dl>
      <div className="flex flex-col gap-1.5">
        <span className="text-xs text-faint">On the sign-in page</span>
        <span className="flex max-w-[340px] items-center justify-center gap-2.5 rounded-ctl border border-edge px-3.5 py-2.5 font-medium">
          <ProviderMark kind={p.kind} />
          Continue with {p.label}
        </span>
      </div>
      {asking && (
        <Confirm
          danger
          action={`Remove ${p.label}`}
          cli={`dock sso remove ${p.name}`}
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(p.name)}
          onCancel={() => {
            remove.reset();
            setAsking(false);
          }}
        >
          The sign-in page loses <b>Continue with {p.label}</b>, and the{" "}
          {p.linked === 1 ? "person" : `${p.linked} people`} signed in through
          it are signed out. They keep their accounts and memberships, and sign
          in another way.
        </Confirm>
      )}
    </>
  );
}

const kinds: { kind: Kind; label: string }[] = [
  { kind: "google", label: "Google" },
  { kind: "github", label: "GitHub" },
  { kind: "microsoft", label: "Microsoft" },
  { kind: "gitlab", label: "GitLab" },
  { kind: "okta", label: "Okta" },
  { kind: "auth0", label: "Auth0" },
  { kind: "keycloak", label: "Keycloak" },
  { kind: "authentik", label: "Authentik" },
  { kind: "oidc", label: "Custom" },
];

const defaultLabel: Record<Kind, string> = {
  google: "Google",
  github: "GitHub",
  microsoft: "Microsoft",
  gitlab: "GitLab",
  okta: "Okta",
  auth0: "Auth0",
  keycloak: "Keycloak",
  authentik: "Authentik",
  oidc: "",
};

/** What a kind asks for to find its provider (ADR 0081). */
type WhereKey = "tenant" | "domain" | "realm" | "issuer";
type WhereField = {
  key: WhereKey;
  label: string;
  placeholder: string;
  optional?: boolean;
};

const whereFields: Record<Kind, WhereField[]> = {
  google: [],
  github: [],
  microsoft: [
    {
      key: "tenant",
      label: "Tenant",
      placeholder: "contoso.onmicrosoft.com or its tenant ID",
    },
  ],
  gitlab: [
    {
      key: "domain",
      label: "GitLab URL",
      placeholder: "gitlab.com",
      optional: true,
    },
  ],
  okta: [{ key: "domain", label: "Okta domain", placeholder: "acme.okta.com" }],
  auth0: [
    { key: "domain", label: "Auth0 domain", placeholder: "acme.eu.auth0.com" },
  ],
  keycloak: [
    { key: "domain", label: "Keycloak URL", placeholder: "id.example.com" },
    { key: "realm", label: "Realm", placeholder: "staff" },
  ],
  authentik: [
    { key: "domain", label: "authentik URL", placeholder: "auth.example.com" },
    { key: "realm", label: "Application slug", placeholder: "dock" },
  ],
  oidc: [
    {
      key: "issuer",
      label: "Issuer URL",
      placeholder: "https://id.example.com/realms/staff",
    },
  ],
};

const inText = (f: WhereField) =>
  f.key === "domain" ? f.label : f.label[0]?.toLowerCase() + f.label.slice(1);

const whereFlag: Record<WhereKey, string> = {
  tenant: "--tenant",
  domain: "--domain",
  realm: "--realm",
  issuer: "--issuer",
};

function ProviderForm({
  provider,
  redirect,
  signOut,
  onClose,
  onSaved,
}: {
  provider?: Provider;
  redirect: string;
  signOut: string;
  onClose: () => void;
  onSaved: (name: string) => void;
}) {
  const create = useCreateSSOProvider();
  const update = useUpdateSSOProvider();
  const action = provider ? update : create;
  const [kind, setKind] = useState<Kind>(provider?.kind ?? "google");
  const [name, setName] = useState("");
  const [label, setLabel] = useState(provider?.label ?? "");
  const stored: Record<WhereKey, string> = {
    tenant: provider?.tenant ?? "",
    domain: provider?.domain ?? "",
    realm: provider?.realm ?? "",
    issuer: provider?.issuer ?? "",
  };
  const [where, setWhere] = useState(stored);
  const [clientID, setClientID] = useState(provider?.client_id ?? "");
  const [secret, setSecret] = useState("");
  const custom = kind === "oidc";
  const fields = whereFields[kind];
  const finalName = name.trim() || (custom ? "" : kind);
  const whereChanged = fields.filter(
    (f) => where[f.key].trim() !== stored[f.key],
  );
  const whereSet = fields.filter((f) => where[f.key].trim());

  const changed: components["schemas"]["UpdateSSOProviderRequest"] = provider
    ? {
        ...(label.trim() !== provider.label && { label: label.trim() }),
        ...Object.fromEntries(
          whereChanged.map((f) => [f.key, where[f.key].trim()]),
        ),
        ...(clientID.trim() !== provider.client_id && {
          client_id: clientID.trim(),
        }),
        ...(secret && { client_secret: secret }),
      }
    : {};
  const whereReady = fields.every((f) => f.optional || where[f.key].trim());
  const ready = provider
    ? Object.keys(changed).length > 0 &&
      !!label.trim() &&
      !!clientID.trim() &&
      whereReady
    : !!finalName &&
      !!clientID.trim() &&
      !!secret &&
      whereReady &&
      (!custom || !!label.trim());
  const flags = [
    !provider && (custom || finalName !== kind) && `--kind ${kind}`,
    ...(provider ? whereChanged : whereSet).map(
      (f) => `${whereFlag[f.key]} ${where[f.key].trim()}`,
    ),
    !provider &&
      fields
        .filter((f) => !f.optional && !where[f.key].trim())
        .map((f) => `${whereFlag[f.key]} <${f.key}>`)
        .join(" "),
    ((!provider && label.trim()) || changed.label !== undefined) &&
      `--label "${label.trim()}"`,
    (!provider || changed.client_id !== undefined) &&
      `--client-id ${clientID.trim() || "<id>"}`,
    (!provider || changed.client_secret) && "--client-secret-stdin",
  ]
    .filter(Boolean)
    .join(" ");
  const cli = provider
    ? `dock sso set ${provider.name} ${flags}`
    : `dock sso add ${finalName || "<name>"} ${flags}`;

  const v = useValidation();
  const idError = v.required(!clientID.trim(), "Paste the client ID.");
  const secretError = v.required(
    !provider && !secret,
    "Paste the client secret.",
  );
  const labelError = v.required(
    !label.trim() && (custom || !!provider),
    "Enter what the button says.",
  );
  const nameError = v.required(!provider && !finalName, "Enter a name.");
  const whereError = (f: WhereField) =>
    v.required(!f.optional && !where[f.key].trim(), `Enter the ${inText(f)}.`);
  const unchanged = !!provider && Object.keys(changed).length === 0;
  const saved = (p: Provider) => {
    onSaved(p.name);
    onClose();
  };
  const urls = [
    ["Redirect URL", redirect],
    ...(setupHint[kind].includes("sign-out URL")
      ? [["Sign-out URL", signOut] as const]
      : []),
  ] as const;
  return (
    <Dialog
      title={provider ? `Change ${provider.label}` : "Add provider"}
      onClose={onClose}
      wide
    >
      <form
        ref={v.form}
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(ready) || !ready) return;
          if (provider) {
            update.mutate(
              { name: provider.name, ...changed },
              { onSuccess: saved },
            );
            return;
          }
          create.mutate(
            {
              name: finalName,
              kind,
              ...(label.trim() && { label: label.trim() }),
              ...Object.fromEntries(
                whereSet.map((f) => [f.key, where[f.key].trim()]),
              ),
              client_id: clientID.trim(),
              client_secret: secret,
            },
            { onSuccess: saved },
          );
        }}
      >
        {!provider && (
          <div
            role="radiogroup"
            aria-label="Kind"
            className="flex flex-wrap gap-x-4 gap-y-2"
          >
            {kinds.map((k) => (
              <label
                key={k.kind}
                className={`flex cursor-pointer items-center gap-2 border-b-2 pb-1.5 ${kind === k.kind ? "border-fg text-fg" : "border-transparent text-mut hover:text-fg"}`}
              >
                <input
                  type="radio"
                  name="kind"
                  className="sr-only"
                  checked={kind === k.kind}
                  onChange={() => {
                    setKind(k.kind);
                    setLabel("");
                    setWhere(stored);
                  }}
                />
                <ProviderMark kind={k.kind} />
                {k.label}
              </label>
            ))}
          </div>
        )}
        <div className="flex flex-col gap-1.5 text-xs text-mut">
          <p>{setupHint[kind]}</p>
          {urls.map(([what, url]) => (
            <span key={what} className="flex flex-wrap items-center gap-2">
              {what}
              <code className="min-w-0 font-mono text-sec wrap-anywhere">
                {url}
              </code>
              <CopyButton text={url} />
            </span>
          ))}
        </div>
        <Fields>
          {fields.map((f) => (
            <Field
              key={f.key}
              label={f.label}
              note={f.optional ? "Empty means gitlab.com." : undefined}
              error={whereError(f)}
            >
              <input
                aria-invalid={!!whereError(f)}
                value={where[f.key]}
                onChange={(e) =>
                  setWhere({ ...where, [f.key]: e.target.value })
                }
                placeholder={f.placeholder}
                spellCheck={false}
                className={`${input} ${invalid(whereError(f))}`}
              />
            </Field>
          ))}
          <Field label="Client ID" error={idError}>
            <input
              data-autofocus
              aria-invalid={!!idError}
              value={clientID}
              onChange={(e) => setClientID(e.target.value)}
              spellCheck={false}
              className={`${input} ${invalid(idError)}`}
            />
          </Field>
          <Field label="Client secret" error={secretError}>
            <input
              type="password"
              autoComplete="new-password"
              aria-invalid={!!secretError}
              value={secret}
              onChange={(e) => setSecret(e.target.value)}
              placeholder={provider ? "unchanged" : undefined}
              className={`${input} ${invalid(secretError)}`}
            />
          </Field>
          <Field
            label="Shown as"
            error={labelError}
            note={`The button says Continue with ${label.trim() || defaultLabel[kind] || "…"}.`}
          >
            <input
              aria-invalid={!!labelError}
              value={label}
              maxLength={40}
              onChange={(e) => setLabel(e.target.value)}
              placeholder={defaultLabel[kind] || "Example ID"}
              className={`field py-[5px] ${invalid(labelError)}`}
            />
          </Field>
          {!provider && (
            <Field
              label="Name"
              error={nameError}
              note="For the CLI: lowercase letters, digits and dashes."
            >
              <input
                aria-invalid={!!nameError}
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={custom ? "corp" : kind}
                spellCheck={false}
                className={`${input} ${invalid(nameError)}`}
              />
            </Field>
          )}
        </Fields>
        <Footer
          submit={
            provider
              ? "Save"
              : `Add ${label.trim() || defaultLabel[kind] || "provider"}`
          }
          pending={action.isPending}
          disabled={unchanged}
          reason="Nothing changed yet."
          problem={v.problem(
            [
              ...fields.map(
                (f) =>
                  !f.optional && !where[f.key].trim() && `the ${inText(f)}`,
              ),
              !!idError && "the client ID",
              !!secretError && "the client secret",
              !!labelError && "what the button says",
              !!nameError && "a name",
            ],
            false,
          )}
          error={action.error}
          cli={[cli]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
