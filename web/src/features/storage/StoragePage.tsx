import { type FormEvent, useState } from "react";
import { since } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  ErrorText,
  Page,
  PageBar,
  Panel,
} from "../../ui/kit";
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
  return (
    <>
      <PageBar
        title="Storage"
        actions={
          !adding && (
            <Button
              primary
              onClick={() => {
                setEditing(undefined);
                setAdding(true);
              }}
            >
              Add storage
            </Button>
          )
        }
      />
      <Page>
        <section aria-label="Storage" className="flex flex-col gap-2">
          {storage.length > 0 ? (
            <Panel>
              <table>
                <thead>
                  <tr>
                    <th>Name</th>
                    <th>Address</th>
                    <th>Used by</th>
                    <th>Changed</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {storage.map((s) => (
                    <StorageRow
                      key={s.name}
                      storage={s}
                      onEdit={() => {
                        setAdding(false);
                        setEditing(s.name);
                      }}
                    />
                  ))}
                </tbody>
              </table>
            </Panel>
          ) : (
            !adding && (
              <p className="max-w-[70ch] text-mut">
                No storage yet. An S3-compatible bucket can hold the registry's
                images and the backups; an SFTP server or WebDAV folder can hold
                the backups. Until then they stay on the servers' disks.
              </p>
            )
          )}
          {adding && <StorageForm onClose={() => setAdding(false)} />}
          {edited && (
            <StorageForm
              key={edited.name}
              storage={edited}
              onClose={() => setEditing(undefined)}
            />
          )}
        </section>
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
  return (
    <tr>
      <td className="py-2 font-mono">{s.name}</td>
      <td className="py-2 font-mono">
        <span className="text-mut">{s.kind}</span> {address}
        {s.kind === "sftp" && (
          <span className="text-mut" title={`pinned host key ${s.host_key}`}>
            {" "}
            · {s.auth} · {s.host_key?.replace(/(SHA256:.{10}).+/, "$1…")}
          </span>
        )}
        {s.kind === "s3" && s.region && (
          <span className="text-mut"> · {s.region}</span>
        )}
      </td>
      <td className="py-2">
        {used ? (
          (s.used_by ?? []).join(", ")
        ) : (
          <span className="text-faint">·</span>
        )}
      </td>
      <td className="py-2 text-mut">
        {since(s.updated_at)} ago · {s.updated_by}
      </td>
      <td className="w-full py-1.5 text-right">
        <span className="inline-flex items-center gap-3">
          <Button small onClick={onEdit}>
            Change
          </Button>
          <Button
            danger
            small
            disabled={used}
            reason="in use; move what it holds first"
            onClick={() => setConfirming(true)}
          >
            Remove
          </Button>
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

function StorageForm({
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
    const input = fields();
    if (!input || kindChanged) return;
    if (confirmKey) {
      check.mutate(
        { ...input, ...(storage && { name: storage.name }) },
        { onSuccess: setChecked },
      );
      return;
    }
    if (!storage) {
      add.mutate(
        { ...input, ...(checked?.host_key && { host_key: checked.host_key }) },
        { onSuccess: onClose },
      );
      return;
    }
    const change: StorageChange = {
      ...(v.name.trim() !== storage.name && { name: v.name.trim() }),
      ...(input.endpoint !== storage.endpoint && { endpoint: input.endpoint }),
    };
    if (input.kind === "s3") {
      Object.assign(change, {
        ...(input.bucket !== storage.bucket && { bucket: input.bucket }),
        ...(input.region !== storage.region && { region: input.region }),
        ...(v.pathStyle !== storage.path_style && { path_style: v.pathStyle }),
        ...(input.access_key_id && { access_key_id: input.access_key_id }),
        ...(input.secret_access_key && {
          secret_access_key: input.secret_access_key,
        }),
      });
    } else {
      Object.assign(change, {
        ...(input.user && input.user !== storage.user && { user: input.user }),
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
    <form
      aria-label={storage ? `Change storage ${storage.name}` : "Add storage"}
      className="flex max-w-[760px] flex-col gap-3.5 border-t border-line pt-3.5"
      onKeyDown={(e) => e.key === "Escape" && onClose()}
      onSubmit={submit}
    >
      <div className="flex flex-wrap gap-3">
        <label className="flex flex-[1_1_160px] flex-col gap-1.5">
          <span>Name</span>
          <input
            // biome-ignore lint/a11y/noAutofocus: the form opens on request
            autoFocus
            value={v.name}
            onChange={set("name")}
            placeholder="storagebox"
            className="field font-mono"
          />
        </label>
        <label className="flex flex-[3_1_320px] flex-col gap-1.5">
          <span>
            Address{" "}
            <span className="text-mut">
              {parsed.error ?? "s3://, sftp:// or https:// for WebDAV"}
            </span>
          </span>
          <input
            value={v.address}
            onChange={set("address")}
            disabled={inUse}
            placeholder="sftp://u41233@u41233.your-storagebox.de:23"
            spellCheck={false}
            className="field font-mono"
          />
        </label>
      </div>
      {kind === "s3" && (
        <>
          <div className="flex flex-wrap gap-3">
            <label className="flex flex-[1_1_120px] flex-col gap-1.5">
              <span>
                Region <span className="text-mut">empty: us-east-1</span>
              </span>
              <input
                value={v.region}
                onChange={set("region")}
                placeholder="fsn1"
                className="field font-mono"
              />
            </label>
            <label className="flex flex-[1_1_180px] flex-col gap-1.5">
              <span>Access key ID</span>
              <input
                value={v.keyId}
                onChange={set("keyId")}
                placeholder={unchanged}
                autoComplete="off"
                className="field font-mono"
              />
            </label>
            <label className="flex flex-[1_1_180px] flex-col gap-1.5">
              <span>Secret access key</span>
              <input
                type="password"
                value={v.secret}
                onChange={set("secret")}
                placeholder={unchanged}
                autoComplete="new-password"
                className="field font-mono"
              />
            </label>
          </div>
          <label className="flex items-center gap-2">
            <input
              type="checkbox"
              checked={v.pathStyle}
              onChange={(e) =>
                setV((s) => ({ ...s, pathStyle: e.target.checked }))
              }
            />
            <span>
              Path-style addressing{" "}
              <span className="text-mut">
                https://endpoint/bucket; off puts the bucket in the host name
              </span>
            </span>
          </label>
        </>
      )}
      {kind === "sftp" && (
        <div className="flex flex-wrap gap-3">
          <label className="flex flex-[1_1_180px] flex-col gap-1.5">
            <span>
              Password <span className="text-mut">or a key</span>
            </span>
            <input
              type="password"
              value={v.password}
              onChange={set("password")}
              disabled={v.privateKey.trim() !== ""}
              placeholder={unchanged}
              autoComplete="new-password"
              className="field font-mono"
            />
          </label>
          <label className="flex flex-[2_1_300px] flex-col gap-1.5">
            <span>
              Private key{" "}
              <span className="text-mut">OpenSSH or PEM, no passphrase</span>
            </span>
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
          </label>
        </div>
      )}
      {kind === "webdav" && (
        <div className="flex flex-wrap gap-3">
          <label className="flex flex-[1_1_180px] flex-col gap-1.5">
            <span>User</span>
            <input
              value={v.user}
              onChange={set("user")}
              disabled={inUse}
              autoComplete="off"
              className="field font-mono"
            />
          </label>
          <label className="flex flex-[1_1_180px] flex-col gap-1.5">
            <span>
              Password <span className="text-mut">an app password works</span>
            </span>
            <input
              type="password"
              value={v.password}
              onChange={set("password")}
              placeholder={unchanged}
              autoComplete="new-password"
              className="field font-mono"
            />
          </label>
        </div>
      )}
      {checked?.fingerprint && (
        <p className="flex flex-wrap items-baseline gap-x-2.5 border border-line px-2.5 py-2">
          <span>Host key</span>
          <span className="font-mono">{checked.fingerprint}</span>
          <span className="text-mut">
            Compare it with your provider's. Dock signs in only after you trust
            it; a changed key stops backups until you trust the new one.
          </span>
        </p>
      )}
      {storage?.kind === "sftp" && (
        <label className="flex items-center gap-2">
          <input
            type="checkbox"
            checked={v.trust}
            onChange={(e) => {
              setChecked(undefined);
              setV((s) => ({ ...s, trust: e.target.checked }));
            }}
          />
          <span>
            Trust the host key it shows now{" "}
            <span className="text-mut">
              pinned {storage.host_key}; only after the server's key was
              replaced
            </span>
          </span>
        </label>
      )}
      {(kind === "sftp" || kind === "webdav") && (
        <p className="text-mut">
          Backups only. The registry and point-in-time restore need an S3
          bucket.
        </p>
      )}
      {kindChanged && (
        <p className="text-warn-text">
          A connection keeps its kind; add a new one for a{" "}
          {kind === "webdav" ? "WebDAV folder" : kind} instead.
        </p>
      )}
      {inUse && (
        <p className="text-mut">
          {(storage?.used_by ?? []).join(" and ")} keep data here, so the
          address and user stay. Move it with{" "}
          <span className="font-mono">dock registry migrate</span> or{" "}
          <span className="font-mono">dock backup move</span> to change it.
        </p>
      )}
      <ErrorText error={check.error ?? add.error ?? update.error} />
      <div className="flex items-center gap-2.5">
        <Act
          primary
          type="submit"
          cli={cli}
          disabled={pending || !kind || Boolean(kindChanged)}
        >
          {label}
        </Act>
        <Button onClick={onClose}>Cancel</Button>
      </div>
    </form>
  );
}
