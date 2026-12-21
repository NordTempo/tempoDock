import { type FormEvent, useState } from "react";
import { useShortcuts } from "../../shell/keys";
import { Dialog } from "../../ui/Dialog";
import { since } from "../../ui/format";
import {
  Button,
  Check,
  Confirm,
  MoreItem,
  MoreMenu,
  Page,
  PageBar,
  Panel,
} from "../../ui/kit";
import {
  Field,
  Fields,
  Footer,
  Group,
  input,
  invalid,
  useValidation,
} from "../create/form";
import { formatAddress, parseAddress, shortAddress } from "./address";
import {
  type NewStorage,
  type Storage,
  type StorageChange,
  type StorageCheck,
  useAddStorage,
  useCheckStorage,
  useRemoveStorage,
  useStorage,
  useUpdateStorage,
} from "./data";

// The console's Storage page (ADR 0034): S3-compatible buckets, SFTP
// servers and WebDAV folders, defined once by name, and what keeps data
// in each. One address field tells the kind; credentials are write-only.

export function StoragePage() {
  const storage = useStorage();
  const [adding, setAdding] = useState(false);
  const [editing, setEditing] = useState<string>();
  const edited = storage.find((s) => s.name === editing);
  useShortcuts([
    { key: "n", label: "add storage", run: () => setAdding(true) },
  ]);
  return (
    <>
      <PageBar
        title="Storage"
        actions={
          <Button primary onClick={() => setAdding(true)}>
            Add storage <kbd>N</kbd>
          </Button>
        }
      />
      <Page>
        {storage.length > 0 ? (
          <Panel>
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th className="max-sm:hidden">Address</th>
                  <th className="max-sm:hidden">Used by</th>
                  <th className="max-sm:hidden">Changed</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {storage.map((s) => (
                  <StorageRow
                    key={s.name}
                    storage={s}
                    onEdit={() => setEditing(s.name)}
                  />
                ))}
              </tbody>
            </table>
          </Panel>
        ) : (
          <p className="max-w-[70ch] text-mut">
            No storage. Backups and the registry's images stay on the servers'
            disks until you add a bucket, an SFTP server or a WebDAV folder.
          </p>
        )}
        {adding && <StorageDialog onClose={() => setAdding(false)} />}
        {edited && (
          <StorageDialog
            key={edited.name}
            storage={edited}
            onClose={() => setEditing(undefined)}
          />
        )}
      </Page>
    </>
  );
}

function StorageRow({
  storage: s,
  onEdit,
}: {
  storage: Storage;
  onEdit: () => void;
}) {
  const remove = useRemoveStorage();
  const [confirming, setConfirming] = useState(false);
  const used = (s.used_by ?? []).length > 0;
  const address = shortAddress(s);
  const detail =
    s.kind === "sftp"
      ? s.auth === "key"
        ? "private key"
        : "password"
      : s.kind === "s3"
        ? s.region
        : undefined;
  return (
    <tr className="*:align-middle hover:bg-hover">
      <td className="py-2 max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
        <span className="font-mono">{s.name}</span>
        <span className="block text-2xs text-mut sm:hidden">
          <span className="font-mono">
            {s.kind} {address}
          </span>
          {detail && ` · ${detail}`}
          <span className="block">
            {used ? `used by ${(s.used_by ?? []).join(", ")}` : "not used"} ·
            changed {since(s.updated_at)} ago by {s.updated_by}
          </span>
        </span>
      </td>
      <td className="py-2 font-mono whitespace-normal wrap-anywhere max-sm:hidden">
        <span className="text-mut">{s.kind}</span> {address}
        {detail && (
          <span
            className="text-mut"
            title={s.host_key && `pinned host key ${s.host_key}`}
          >
            {" "}
            · {detail}
          </span>
        )}
      </td>
      <td className="py-2 max-sm:hidden">
        {used ? (
          (s.used_by ?? []).join(", ")
        ) : (
          <span className="text-faint">·</span>
        )}
      </td>
      <td className="py-2 text-mut max-sm:hidden">
        {since(s.updated_at)} ago
        <div className="text-xs">{s.updated_by}</div>
      </td>
      <td className="py-1.5 text-right">
        <span className="inline-flex items-center gap-2">
          <Button small onClick={onEdit}>
            Change
          </Button>
          <MoreMenu label={`More for ${s.name}`}>
            {(close) => (
              <MoreItem
                close={close}
                danger
                disabled={used}
                onClick={() => setConfirming(true)}
              >
                {used
                  ? `Remove (holds ${(s.used_by ?? []).join(", ")})`
                  : "Remove…"}
              </MoreItem>
            )}
          </MoreMenu>
          {confirming && (
            <Confirm
              danger
              action={`Remove ${s.name}`}
              cli={`dock storage remove ${s.name}`}
              pending={remove.isPending}
              error={remove.error}
              onConfirm={() =>
                remove.mutate(s.name, { onSuccess: () => setConfirming(false) })
              }
              onCancel={() => {
                remove.reset();
                setConfirming(false);
              }}
            >
              Dock forgets the connection to <b>{address}</b>. What it holds
              stays as it is.
            </Confirm>
          )}
        </span>
      </td>
    </tr>
  );
}

type Values = {
  name: string;
  address: string;
  region: string;
  pathStyle: boolean;
  keyId: string;
  secret: string;
  user: string;
  password: string;
  privateKey: string;
  trust: boolean;
};

type TextKey = Exclude<keyof Values, "pathStyle" | "trust">;

function StorageDialog({
  storage,
  onClose,
}: {
  storage?: Storage;
  onClose: () => void;
}) {
  const add = useAddStorage();
  const update = useUpdateStorage();
  const check = useCheckStorage();
  const [checked, setChecked] = useState<StorageCheck>();
  const [v, setV] = useState<Values>({
    name: storage?.name ?? "",
    address: storage ? formatAddress(storage) : "",
    region: storage?.region ?? "",
    pathStyle: storage?.path_style ?? true,
    keyId: "",
    secret: "",
    user: storage?.kind === "webdav" ? (storage.user ?? "") : "",
    password: "",
    privateKey: "",
    trust: false,
  });
  const set = (k: TextKey) => (e: { target: { value: string } }) => {
    setChecked(undefined);
    setV((s) => ({ ...s, [k]: e.target.value }));
  };
  const parsed = parseAddress(v.address);
  const form = useValidation();
  const nameError = form.required(!v.name.trim(), "Enter a name.");
  const addressError =
    parsed.error ??
    form.required(
      !parsed.kind,
      "Enter where it is, starting with s3://, sftp:// or https://.",
    );
  const kind = parsed.kind;
  const inUse = (storage?.used_by?.length ?? 0) > 0;
  const pending = add.isPending || update.isPending || check.isPending;
  const kindChanged = storage !== undefined && kind && kind !== storage.kind;
  // An SFTP server shows its host key first, without Dock signing in, for
  // a yes before saving signs in with it pinned: when adding it, and when
  // trusting a new key.
  const confirmKey = kind === "sftp" && !checked && (!storage || v.trust);

  const fields = (): NewStorage | undefined => {
    switch (parsed.kind) {
      case "s3":
        return {
          name: v.name.trim(),
          kind: "s3",
          endpoint: parsed.endpoint,
          bucket: parsed.bucket,
          region: v.region.trim(),
          path_style: v.pathStyle,
          access_key_id: v.keyId.trim(),
          secret_access_key: v.secret.trim(),
        };
      case "sftp":
        return {
          name: v.name.trim(),
          kind: "sftp",
          endpoint: parsed.endpoint,
          user: parsed.user,
          ...(v.privateKey.trim()
            ? { private_key: v.privateKey }
            : { password: v.password }),
        };
      case "webdav":
        return {
          name: v.name.trim(),
          kind: "webdav",
          endpoint: parsed.endpoint,
          user: v.user.trim(),
          password: v.password,
        };
    }
  };

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const next = fields();
    if (!form.check(!!v.name.trim() && !!next && !kindChanged) || !next) return;
    if (confirmKey) {
      check.mutate(
        { ...next, ...(storage && { name: storage.name }) },
        { onSuccess: setChecked },
      );
      return;
    }
    if (!storage) {
      add.mutate(
        { ...next, ...(checked?.host_key && { host_key: checked.host_key }) },
        { onSuccess: onClose },
      );
      return;
    }
    const change: StorageChange = {
      ...(v.name.trim() !== storage.name && { name: v.name.trim() }),
      ...(next.endpoint !== storage.endpoint && { endpoint: next.endpoint }),
    };
    if (next.kind === "s3") {
      Object.assign(change, {
        ...(next.bucket !== storage.bucket && { bucket: next.bucket }),
        ...(next.region !== storage.region && { region: next.region }),
        ...(v.pathStyle !== storage.path_style && { path_style: v.pathStyle }),
        ...(next.access_key_id && { access_key_id: next.access_key_id }),
        ...(next.secret_access_key && {
          secret_access_key: next.secret_access_key,
        }),
      });
    } else {
      Object.assign(change, {
        ...(next.user && next.user !== storage.user && { user: next.user }),
        ...(v.privateKey.trim() && { private_key: v.privateKey }),
        ...(!v.privateKey.trim() && v.password && { password: v.password }),
        ...(v.trust &&
          checked?.host_key && {
            trust_host_key: true,
            host_key: checked.host_key,
          }),
      });
    }
    update.mutate({ name: storage.name, change }, { onSuccess: onClose });
  };

  const name = v.name.trim() || "<name>";
  const cli = storage
    ? v.name.trim() !== storage.name
      ? `dock storage rename ${storage.name} ${v.name.trim()}`
      : `dock storage set ${storage.name} ${
          storage.kind === "s3"
            ? "--access-key-id … --secret-access-key-stdin"
            : v.trust
              ? "--trust-host-key"
              : v.privateKey.trim()
                ? "--key-file …"
                : "--password-stdin"
        }`
    : parsed.kind === "sftp"
      ? `dock storage add ${name} --sftp ${parsed.user}@${parsed.endpoint} ${v.privateKey.trim() ? "--key-file …" : "--password-stdin"} --host-key ${checked?.fingerprint ? `SHA256:${checked.fingerprint.split("SHA256:")[1]}` : "…"}`
      : parsed.kind === "webdav"
        ? `dock storage add ${name} --webdav ${parsed.endpoint} --user ${v.user.trim() || "…"} --password-stdin`
        : `dock storage add ${name} --endpoint ${parsed.kind === "s3" ? parsed.endpoint : "<url>"} --bucket ${parsed.kind === "s3" ? parsed.bucket : "<bucket>"}${v.region.trim() ? ` --region ${v.region.trim()}` : ""}${v.pathStyle ? "" : " --path-style=false"} --access-key-id … --secret-access-key-stdin`;
  const unchanged = storage ? "unchanged" : "";
  const label = pending
    ? kind === "s3"
      ? "Checking the bucket…"
      : "Connecting…"
    : confirmKey
      ? "Connect"
      : storage
        ? v.trust && checked?.host_key
          ? "Trust and save"
          : "Save"
        : checked?.host_key
          ? "Trust and add"
          : "Add storage";

  return (
    <Dialog
      title={storage ? `Change ${storage.name}` : "Add storage"}
      onClose={onClose}
      wide
    >
      <form ref={form.form} className="flex flex-col gap-4" onSubmit={submit}>
        <Fields>
          <Field label="Name" error={nameError}>
            <input
              value={v.name}
              onChange={set("name")}
              placeholder="storagebox"
              spellCheck={false}
              aria-invalid={!!nameError}
              className={`${input} ${invalid(nameError)}`}
            />
          </Field>
          <Field
            label="Address"
            error={addressError}
            note={
              inUse
                ? `${(storage?.used_by ?? []).join(" and ")} keep data here, so it stays at this address. Move the data on their own page first.`
                : "s3:// for a bucket, sftp:// for a server, https:// for a WebDAV folder."
            }
          >
            <input
              value={v.address}
              onChange={set("address")}
              disabled={inUse}
              placeholder="sftp://u41233@u41233.your-storagebox.de:23"
              spellCheck={false}
              aria-invalid={!!addressError}
              className={`${input} ${invalid(addressError)}`}
            />
          </Field>
          {kind === "s3" && (
            <>
              <Field label="Region" note="Empty means us-east-1.">
                <input
                  value={v.region}
                  onChange={set("region")}
                  placeholder="fsn1"
                  spellCheck={false}
                  className={input}
                />
              </Field>
              <Field label="Access key ID">
                <input
                  value={v.keyId}
                  onChange={set("keyId")}
                  placeholder={unchanged}
                  autoComplete="off"
                  className={input}
                />
              </Field>
              <Field label="Secret access key">
                <input
                  type="password"
                  value={v.secret}
                  onChange={set("secret")}
                  placeholder={unchanged}
                  autoComplete="new-password"
                  className={input}
                />
              </Field>
              <Group
                label="Addressing"
                note="https://endpoint/bucket. Off puts the bucket in the host name."
              >
                <Check
                  label="Path-style"
                  checked={v.pathStyle}
                  onChange={(pathStyle) => setV((s) => ({ ...s, pathStyle }))}
                />
              </Group>
            </>
          )}
          {kind === "webdav" && (
            <Field label="User">
              <input
                value={v.user}
                onChange={set("user")}
                disabled={inUse}
                autoComplete="off"
                className={input}
              />
            </Field>
          )}
          {(kind === "sftp" || kind === "webdav") && (
            <Field
              label="Password"
              note={
                kind === "sftp"
                  ? "Or a private key below."
                  : "An app password works."
              }
            >
              <input
                type="password"
                value={v.password}
                onChange={set("password")}
                disabled={kind === "sftp" && v.privateKey.trim() !== ""}
                placeholder={unchanged}
                autoComplete="new-password"
                className={input}
              />
            </Field>
          )}
          {kind === "sftp" && (
            <Field label="Private key" note="OpenSSH or PEM, no passphrase.">
              <textarea
                rows={3}
                value={v.privateKey}
                onChange={set("privateKey")}
                placeholder={
                  storage ? unchanged : "-----BEGIN OPENSSH PRIVATE KEY-----"
                }
                spellCheck={false}
                autoComplete="off"
                className="field font-mono text-xs"
              />
            </Field>
          )}
          {storage?.kind === "sftp" && (
            <Group
              label="Host key"
              note={
                <>
                  Only after the server's key was replaced. Pinned now:{" "}
                  <span className="font-mono wrap-anywhere">
                    {storage.host_key}
                  </span>
                </>
              }
            >
              <Check
                label="Trust the key it shows now"
                checked={v.trust}
                onChange={(trust) => {
                  setChecked(undefined);
                  setV((s) => ({ ...s, trust }));
                }}
              />
            </Group>
          )}
        </Fields>
        {checked?.fingerprint && (
          <p className="flex flex-col gap-1 border border-line px-2.5 py-2">
            <span>
              Host key{" "}
              <span className="font-mono wrap-anywhere">
                {checked.fingerprint}
              </span>
            </span>
            <span className="text-mut">
              Compare it with your provider's. Dock signs in only after you
              trust it, and a changed key stops backups until you trust the new
              one.
            </span>
          </p>
        )}
        {(kind === "sftp" || kind === "webdav") && (
          <p className="text-xs text-mut">
            For backups only. The registry and point-in-time restore need an S3
            bucket.
          </p>
        )}
        {kindChanged && (
          <p className="text-warn-text">
            A connection keeps its kind. Add a new one for a{" "}
            {kind === "webdav" ? "WebDAV folder" : kind} instead.
          </p>
        )}
        <Footer
          submit={label}
          pending={pending}
          disabled={Boolean(kindChanged)}
          reason="Use an address of the same kind."
          problem={form.problem(
            [!v.name.trim() && "a name", !v.address.trim() && "an address"],
            !!addressError,
          )}
          error={check.error ?? add.error ?? update.error}
          cli={[cli]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
