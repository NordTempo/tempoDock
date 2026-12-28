import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type FormEvent, type ReactNode, useState } from "react";
import { api, body, done } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/action";
import { keys, useSession } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { ago, since } from "../../ui/format";
import {
  Act,
  Button,
  Check,
  Confirm,
  CopyButton,
  ErrorText,
} from "../../ui/kit";
import { autofocus, Choice, input } from "../create/form";
import {
  canAdmin,
  EnvironmentPreviewsForm,
  OpenPreviews,
  PreviewLimits,
} from "../previews/BasePreviews";
import {
  type PreviewData,
  previewDataText,
  previewQueries,
  type ServicePreviews,
  servicePreviewsCli,
  useSetServicePreviews,
} from "../previews/data";
import { OpenValue } from "../settings/OpenValue";
import {
  commitText,
  type GitConnection,
  type GitProvider,
  gitPath,
  providerName,
  repoAddress,
  repoText,
  repoURL,
  useGitHubBranches,
  useGitHubPaths,
  useGitHubRepos,
  useGitSource,
} from "./api";
import { PickList, RepoPicker } from "./PickList";
import { WebhookSteps } from "./WebhookSteps";

type Schemas = components["schemas"];
type GitSource = Schemas["GitSource"];
type ConnectRequest = Schemas["GitConnectRequest"];
type ConnectResult = Schemas["GitConnectResult"];

/**
 * Settings' Source section (ADR 0018): where the service comes from, as
 * rows. Connected to a repository, one "Deploys from" row (repository ·
 * branch · path) that opens each of them, the webhook and its token; through
 * Dock's GitHub App (ADR 0031) they are picked from lists, through a
 * webhook they are typed. Then the image (only if one is set: the
 * repository is the source), the build, previews (ADR 0077) and commit
 * statuses. Unconnected, the image and a Repository row that connects
 * one. Changing the source needs deploy; previews need admin. Others see
 * it read-only. What pushes did is on Releases (LastPush), and deploying
 * a commit is in the header's Deploy.
 */
export function SourceSection({
  serviceRef: ref,
  image,
  imageSet,
  imageShown,
  build,
}: {
  serviceRef: ServiceRef;
  /**
   * The Image row, whether an image is set (or staged), and whether the
   * row shows beside a repository.
   */
  image: ReactNode;
  imageSet: boolean;
  imageShown: boolean;
  /** The Build row. */
  build: ReactNode;
}) {
  const client = useQueryClient();
  const session = useSession();
  const canEdit = session?.scope === "deploy" || session?.scope === "admin";
  const path = { params: { path: ref } };
  const source = useGitSource(ref);
  const [created, setCreated] = useState<ConnectResult | null>(null);
  const [confirming, setConfirming] = useState<"disconnect" | "rotate" | null>(
    null,
  );

  const setConnection = (connection: GitConnection | undefined) =>
    client.setQueryData<GitSource>(
      keys.git(ref),
      (old) => old && { ...old, connection },
    );
  const connect = useAction(
    async (req: ConnectRequest) => {
      const res = await body(api.PUT(gitPath, { ...path, body: req }));
      setConnection(res.connection);
      setConfirming(null);
      if (res.secret) setCreated(res);
      return res;
    },
    () => [],
  );
  const disconnect = useAction(
    async () => {
      await done(api.DELETE(gitPath, path));
      setConnection(undefined);
      setConfirming(null);
      setCreated(null);
    },
    () => [keys.previews(ref.project)],
  );

  const flags = `-s ${ref.service} -e ${ref.environment}`;
  const conn = source.data?.connection;
  const appReady = !!source.data?.app_ready;
  const connectCli = (
    repo: string,
    branch: string,
    dir: string,
    mode?: string,
    provider?: GitProvider,
  ) =>
    `dock git connect ${repo || "owner/repo"}${provider ? ` --provider ${provider}` : ""} --branch ${branch || "main"}${dir ? ` --dir ${dir}` : ""}${mode ? ` --mode ${mode}` : ""} ${flags}`;
  const save = (patch: Partial<ConnectRequest>, onDone: () => void) =>
    conn &&
    connect.mutate(
      { repo: conn.repo, branch: conn.branch, dir: conn.dir ?? "", ...patch },
      { onSuccess: onDone },
    );

  const known = source.data !== undefined || source.error !== null;
  return (
    <div className="flex flex-col">
      {source.error && <ErrorText error={source.error} />}
      <dl className="props rows">
        {known && !conn && image}
        {source.data && !conn && (
          <Row
            key="connect"
            label="Repository"
            hint="Connect one and every push to its branch deploys."
            canEdit={canEdit}
            value={
              <span className="text-mut">
                {imageSet
                  ? "none, it deploys the image above"
                  : "none, it builds what dock deploy sends"}
              </span>
            }
            edit={(close) => (
              <ConnectForm
                appReady={appReady}
                pending={connect.isPending}
                error={connect.error}
                connectCli={connectCli}
                onSubmit={(req) => connect.mutate(req)}
                onCancel={close}
              />
            )}
          />
        )}
        {conn && (
          <Row
            key="source"
            label="Deploys from"
            verb={canEdit ? "Edit" : "Show"}
            canEdit
            value={
              <>
                <span className="font-mono">
                  {[repoText(conn), conn.branch, conn.dir && `${conn.dir}/`]
                    .filter(Boolean)
                    .join(" · ")}
                </span>{" "}
                <span className="text-mut">
                  ·{" "}
                  {conn.last_push_at
                    ? `last push ${ago(conn.last_push_at)}`
                    : "no push yet"}
                </span>
              </>
            }
            edit={(close) => (
              <SourceEdit
                conn={conn}
                canEdit={canEdit}
                pending={connect.isPending}
                onClose={close}
                onDisconnect={() => {
                  close();
                  setConfirming("disconnect");
                }}
                onRotate={() => {
                  close();
                  setConfirming("rotate");
                }}
                editors={(done) => ({
                  repository: (
                    <RepoEdit
                      conn={conn}
                      appReady={appReady}
                      pending={connect.isPending}
                      error={connect.error}
                      connectCli={connectCli}
                      onSave={(req) => connect.mutate(req, { onSuccess: done })}
                      onCancel={done}
                    />
                  ),
                  branch:
                    conn.mode === "app" ? (
                      <BranchPick
                        repo={conn.repo}
                        current={conn.branch}
                        error={connect.error}
                        onPick={(branch) => save({ branch }, done)}
                        onCancel={done}
                        cli={(b) => connectCli(conn.repo, b, conn.dir ?? "")}
                      />
                    ) : (
                      <TextEdit
                        label="Branch or tag"
                        initial={conn.branch}
                        placeholder="main"
                        error={connect.error}
                        pending={connect.isPending}
                        cli={(b) => connectCli(conn.repo, b, conn.dir ?? "")}
                        onSave={(branch) => save({ branch }, done)}
                        onCancel={done}
                      />
                    ),
                  path:
                    conn.mode === "app" ? (
                      <PathPick
                        repo={conn.repo}
                        branch={conn.branch}
                        current={conn.dir ?? ""}
                        error={connect.error}
                        onPick={(dir) => save({ dir }, done)}
                        onCancel={done}
                        cli={(d) => connectCli(conn.repo, conn.branch, d)}
                      />
                    ) : (
                      <TextEdit
                        label="Path"
                        initial={conn.dir ?? ""}
                        placeholder="the repository root"
                        error={connect.error}
                        pending={connect.isPending}
                        cli={(d) => connectCli(conn.repo, conn.branch, d)}
                        onSave={(dir) => save({ dir }, done)}
                        onCancel={done}
                      />
                    ),
                  token: (
                    <TokenEdit
                      conn={conn}
                      pending={connect.isPending}
                      error={connect.error}
                      cli={connectCli(conn.repo, conn.branch, conn.dir ?? "")}
                      onSave={(token) => save({ token }, done)}
                      onCancel={done}
                    />
                  ),
                })}
              />
            )}
          />
        )}
        {conn && (
          <Row
            key="watch"
            label="Watches"
            hint="Pushes that change nothing here are skipped."
            canEdit={canEdit}
            value={
              conn.watch?.length ? (
                <span className="font-mono">{conn.watch.join(", ")}</span>
              ) : (
                <span className="text-mut">
                  {conn.dir ? `${conn.dir}/` : "the whole repository"}
                </span>
              )
            }
            edit={(close) => (
              <WatchEdit
                conn={conn}
                pending={connect.isPending}
                error={connect.error}
                cli={(w) =>
                  `${connectCli(conn.repo, conn.branch, conn.dir ?? "")} ${w.length ? w.map((p) => `--watch '${p.replaceAll("'", "'\\''")}'`).join(" ") : "--no-watch"}`
                }
                onSave={(watch) => save({ watch }, close)}
                onCancel={close}
              />
            )}
          />
        )}
        {conn && imageShown && image}
        {build}
        {source.data && (
          <PreviewsRow
            serviceRef={ref}
            branch={conn?.provider === "github" ? conn.branch : undefined}
            noBuild={
              conn
                ? `${providerName[conn.provider]} merge and pull requests don't build previews yet`
                : "Connect a repository first"
            }
            canEdit={canAdmin(session, ref)}
          />
        )}
        {conn && (
          <>
            <Row
              label="Commit statuses"
              hint="Pending, success or failure on each commit, shown on GitHub."
              canEdit={canEdit}
              value={
                conn.status ? (
                  "posted to GitHub"
                ) : (
                  <span className="text-mut">not posted</span>
                )
              }
              edit={(close) =>
                conn.mode !== "app" && !conn.token_set ? (
                  <span className="flex flex-col">
                    <span className="text-mut">
                      Needs a token with Commit statuses write: set it under
                      Deploys from.
                    </span>
                    <EditFoot error={null} onCancel={close} />
                  </span>
                ) : (
                  <form
                    aria-label="Edit commit statuses"
                    className="flex flex-col"
                    onSubmit={(e) => e.preventDefault()}
                    onKeyDown={(e) => e.key === "Escape" && close()}
                  >
                    <fieldset disabled={connect.isPending} className="min-w-0">
                      <Choice
                        label="Commit statuses"
                        name="git-status"
                        value={conn.status ? "on" : "off"}
                        options={[
                          ["on", "posted"],
                          ["off", "not posted"],
                        ]}
                        onChange={(v) => save({ status: v === "on" }, close)}
                      />
                    </fieldset>
                    <EditFoot error={connect.error} onCancel={close} />
                  </form>
                )
              }
            />
            {source.data?.same_repo && source.data.same_repo.length > 0 && (
              <Row
                label="Same repository"
                hint="This environment's other services from it."
                value={
                  <Siblings serviceRef={ref} siblings={source.data.same_repo} />
                }
              />
            )}
          </>
        )}
      </dl>
      {conn && confirming === "rotate" && (
        <Confirm
          action="New secret"
          cli={`${connectCli(conn.repo, conn.branch, conn.dir ?? "")} --rotate-secret`}
          pending={connect.isPending}
          error={connect.error}
          onConfirm={() =>
            connect.mutate({
              repo: conn.repo,
              branch: conn.branch,
              dir: conn.dir,
              rotate_secret: true,
            })
          }
          onCancel={() => setConfirming(null)}
        >
          Pushes are refused until the webhook on GitHub has the new secret.
        </Confirm>
      )}
      {conn && confirming === "disconnect" && (
        <Confirm
          danger
          action="Disconnect"
          cli={`dock git disconnect ${flags}`}
          pending={disconnect.isPending}
          error={disconnect.error}
          onConfirm={() => disconnect.mutate()}
          onCancel={() => setConfirming(null)}
        >
          Pushes stop deploying {ref.service}, and pull requests stop building
          it. Releases are kept.
          {conn.mode !== "app" &&
            " The token is deleted; delete the webhook on GitHub too."}
        </Confirm>
      )}
      {created?.secret && (
        <WebhookSetup result={created} onDone={() => setCreated(null)} />
      )}
      {source.data?.hooks_hint && (
        <p className="mt-2 text-warn text-xs">{source.data.hooks_hint}</p>
      )}
    </div>
  );
}

function Row({
  label,
  verb = "Edit",
  hint,
  value,
  after,
  edit,
  canEdit,
}: {
  label: string;
  verb?: "Edit" | "Show";
  hint?: string;
  value: ReactNode;
  after?: ReactNode;
  edit?: (close: () => void) => ReactNode;
  canEdit?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const opens = edit && canEdit;
  return (
    <>
      <dt>
        <span className="block text-sec">{label}</span>
      </dt>
      <dd>
        {open && edit ? (
          <span className="flex flex-col gap-1.5">
            {hint && <span className="text-xs text-mut">{hint}</span>}
            {edit(() => setOpen(false))}
          </span>
        ) : (
          <span className="flex items-start gap-3">
            <span className="min-w-0 flex-1">
              <OpenValue
                label={`${verb} ${label.toLowerCase()}`}
                onOpen={opens ? () => setOpen(true) : undefined}
              >
                <span className={opens ? "block truncate" : "block"}>
                  {value}
                </span>
              </OpenValue>
            </span>
            {after}
          </span>
        )}
      </dd>
    </>
  );
}

function EditFoot({
  error,
  cli,
  pending,
  submit,
  onCancel,
}: {
  error: Error | null;
  cli?: string;
  pending?: boolean;
  submit?: string;
  onCancel: () => void;
}) {
  return (
    <span className="mt-2 flex flex-wrap items-center gap-2">
      {submit && (
        <Act small primary type="submit" disabled={pending} cli={cli}>
          {submit}
        </Act>
      )}
      <Button small onClick={onCancel}>
        Cancel
      </Button>
      <span className="text-xs text-mut">Applies at once.</span>
      <ErrorText error={error} />
    </span>
  );
}

function TextEdit({
  label,
  initial,
  placeholder,
  error,
  pending,
  cli,
  onSave,
  onCancel,
}: {
  label: string;
  initial: string;
  placeholder: string;
  error: Error | null;
  pending: boolean;
  cli: (value: string) => string;
  onSave: (value: string) => void;
  onCancel: () => void;
}) {
  const [value, setValue] = useState(initial);
  return (
    <form
      aria-label={`Edit ${label.toLowerCase()}`}
      className="max-w-[760px]"
      onSubmit={(e) => {
        e.preventDefault();
        onSave(value.trim());
      }}
      onKeyDown={(e) => e.key === "Escape" && onCancel()}
    >
      <input
        aria-label={label}
        ref={autofocus}
        value={value}
        placeholder={placeholder}
        spellCheck={false}
        onChange={(e) => setValue(e.target.value)}
        className={`${input} w-full`}
      />
      <EditFoot
        error={error}
        cli={cli(value.trim())}
        pending={pending}
        submit="Save"
        onCancel={onCancel}
      />
    </form>
  );
}

/** Watch paths, one per line; empty goes back to the build directory. */
function WatchEdit({
  conn,
  error,
  pending,
  cli,
  onSave,
  onCancel,
}: {
  conn: GitConnection;
  error: Error | null;
  pending: boolean;
  cli: (watch: string[]) => string;
  onSave: (watch: string[]) => void;
  onCancel: () => void;
}) {
  const [value, setValue] = useState((conn.watch ?? []).join("\n"));
  const watch = value
    .split("\n")
    .map((l) => l.trim())
    .filter(Boolean);
  return (
    <form
      aria-label="Edit watch paths"
      className="max-w-[760px]"
      onSubmit={(e) => {
        e.preventDefault();
        onSave(watch);
      }}
      onKeyDown={(e) => e.key === "Escape" && onCancel()}
    >
      <textarea
        aria-label="Watch paths"
        ref={autofocus}
        rows={Math.min(10, Math.max(3, watch.length + 1))}
        value={value}
        placeholder={`${conn.dir ? `${conn.dir}/**` : "apps/web/**"}\npackages/ui/**\n!**/*.md`}
        spellCheck={false}
        autoComplete="off"
        onChange={(e) => setValue(e.target.value)}
        className="field w-full font-mono text-xs"
      />
      <p className="text-xs text-mut">
        One per line, from the repository root. ** is any depth, ! leaves files
        out. Empty watches {conn.dir ? `${conn.dir}/` : "the whole repository"}.
      </p>
      <EditFoot
        error={error}
        cli={cli(watch)}
        pending={pending}
        submit="Save"
        onCancel={onCancel}
      />
    </form>
  );
}

function BranchPick({
  repo,
  current,
  error,
  onPick,
  onCancel,
  cli,
}: {
  repo: string;
  current: string;
  error: Error | null;
  onPick: (branch: string) => void;
  onCancel: () => void;
  cli: (branch: string) => string;
}) {
  const branches = useGitHubBranches(repo);
  return (
    <div className="max-w-[760px]">
      {branches.error ? (
        <ErrorText error={branches.error} />
      ) : (
        <PickList
          items={branches.data?.branches ?? [current]}
          keyOf={(b) => b}
          textOf={(b) => b}
          label="Branches"
          onEscape={onCancel}
          loading={branches.isPending}
          placeholder={`Filter the branches of ${repo}, ↵ picks`}
          height="max-h-56"
          onPick={onPick}
          row={(b, on) => (
            <>
              <span
                className={`flex-1 font-mono ${on ? "text-fg" : "text-sec"}`}
              >
                {b}
              </span>
              {b === branches.data?.default_branch && (
                <span className="text-faint text-xs">default</span>
              )}
              {b === current && <span className="text-mut text-xs">now</span>}
            </>
          )}
        />
      )}
      <EditFoot error={error} cli={cli("<branch>")} onCancel={onCancel} />
    </div>
  );
}

function PathPick({
  repo,
  branch,
  current,
  error,
  onPick,
  onCancel,
  cli,
}: {
  repo: string;
  branch: string;
  current: string;
  error: Error | null;
  onPick: (dir: string) => void;
  onCancel: () => void;
  cli: (dir: string) => string;
}) {
  const paths = useGitHubPaths(repo, branch);
  const items = [
    ...(paths.data?.roots ?? []).map((r) => ({
      path: r.path,
      markers: r.markers ?? [],
      used: r.used_by ?? [],
    })),
    ...(paths.data?.dirs ?? []).map((d) => ({
      path: d,
      markers: [] as string[],
      used: [] as string[],
    })),
  ];
  return (
    <div className="max-w-[760px]">
      {paths.error ? (
        <ErrorText error={paths.error} />
      ) : (
        <PickList
          items={items}
          keyOf={(p) => p.path}
          textOf={(p) => p.path}
          label="Directories"
          onEscape={onCancel}
          loading={paths.isPending}
          placeholder={`Filter the directories on ${branch}, ↵ picks`}
          initial={current}
          height="max-h-56"
          typed={onPick}
          onPick={(p) => onPick(p.path)}
          row={(p, on) => (
            <>
              <span
                className={`min-w-0 flex-1 truncate font-mono ${on ? "text-fg" : "text-sec"}`}
              >
                {p.path || "/"}
              </span>
              <span className="font-mono text-faint text-xs">
                {p.markers.join(" · ")}
              </span>
              <span className="text-mut text-xs">
                {p.used.map((u) => u.split("/").at(-1)).join(", ")}
              </span>
            </>
          )}
        />
      )}
      {paths.data?.truncated && (
        <span className="text-warn-text text-xs">
          The repository is too big to list whole; type a directory that isn't
          listed.
        </span>
      )}
      <EditFoot error={error} cli={cli("<dir>")} onCancel={onCancel} />
    </div>
  );
}

function RepoEdit({
  conn,
  appReady,
  pending,
  error,
  connectCli,
  onSave,
  onCancel,
}: {
  conn: GitConnection;
  appReady: boolean;
  pending: boolean;
  error: Error | null;
  connectCli: (
    repo: string,
    branch: string,
    dir: string,
    mode?: string,
  ) => string;
  onSave: (req: ConnectRequest) => void;
  onCancel: () => void;
}) {
  const [mode, setMode] = useState<"app" | "webhook">(conn.mode);
  const repos = useGitHubRepos(mode === "app");
  const [repo, setRepo] = useState(conn.repo);
  return (
    <div className="flex max-w-[760px] flex-col gap-2">
      {appReady && (
        <Choice
          label="Through"
          name="git-mode"
          value={mode}
          options={[
            ["app", "GitHub App"],
            ["webhook", "Webhook"],
          ]}
          onChange={setMode}
        />
      )}
      {mode === "app" ? (
        repos.error ? (
          <ErrorText error={repos.error} />
        ) : (
          <RepoPicker
            onEscape={onCancel}
            loading={repos.isPending}
            repos={repos.data?.repos ?? []}
            onPick={(r) =>
              onSave(
                r.full_name === conn.repo
                  ? {
                      mode: "app",
                      repo: conn.repo,
                      branch: conn.branch,
                      dir: conn.dir,
                    }
                  : {
                      mode: "app",
                      repo: r.full_name,
                      branch: r.default_branch,
                      dir: "",
                    },
              )
            }
          />
        )
      ) : (
        <form
          aria-label="Webhook repository"
          onSubmit={(e: FormEvent) => {
            e.preventDefault();
            onSave({
              mode: "webhook",
              repo: repo.trim(),
              branch: conn.branch,
              dir: conn.dir,
            });
          }}
        >
          <input
            aria-label="Repository"
            value={repo}
            placeholder="owner/repo, or another repository's address"
            spellCheck={false}
            onChange={(e) => setRepo(e.target.value)}
            className={`${input} w-full`}
          />
          <EditFoot
            error={error}
            pending={pending}
            submit="Save"
            cli={connectCli(
              repo.trim(),
              conn.branch,
              conn.dir ?? "",
              appReady ? "webhook" : undefined,
            )}
            onCancel={onCancel}
          />
        </form>
      )}
      {mode === "app" && (
        <EditFoot
          error={error}
          cli={connectCli("<repo>", conn.branch, conn.dir ?? "")}
          onCancel={onCancel}
        />
      )}
    </div>
  );
}

function TokenEdit({
  conn,
  pending,
  error,
  cli,
  onSave,
  onCancel,
}: {
  conn: GitConnection;
  pending: boolean;
  error: Error | null;
  /** The command that connects the repository as it is now. */
  cli: string;
  onSave: (token: string) => void;
  onCancel: () => void;
}) {
  const [token, setToken] = useState("");
  return (
    <form
      aria-label="Edit token"
      className="max-w-[760px]"
      onSubmit={(e) => {
        e.preventDefault();
        onSave(token);
      }}
      onKeyDown={(e) => e.key === "Escape" && onCancel()}
    >
      <input
        type="password"
        aria-label="Token"
        autoComplete="new-password"
        ref={autofocus}
        value={token}
        placeholder={
          conn.token_set
            ? "a new token; empty removes it"
            : tokenHint[conn.provider]
        }
        onChange={(e) => setToken(e.target.value)}
        className={`${input} w-full`}
      />
      <span className="mt-1 block text-mut text-xs">
        Stored encrypted, never shown again.
      </span>

      <EditFoot
        error={error}
        pending={pending}
        submit={token ? "Save token" : conn.token_set ? "Remove token" : "Save"}
        cli={`${cli} ${token ? "--token-stdin" : "--remove-token"}`}
        onCancel={onCancel}
      />
    </form>
  );
}

function Siblings({
  serviceRef: ref,
  siblings,
}: {
  serviceRef: ServiceRef;
  siblings: Schemas["GitSibling"][];
}) {
  const org = useOrg();
  return (
    <span className="flex flex-wrap gap-x-4 gap-y-1">
      {siblings.map((s) => (
        <span key={s.service}>
          <Link
            to="/$org/$project/$environment/$service/settings"
            params={{
              org,
              project: ref.project,
              environment: ref.environment,
              service: s.service,
            }}
            className="font-mono"
          >
            {s.service}
          </Link>{" "}
          <span className="font-mono text-faint">{s.dir || "/"}</span>
        </span>
      ))}
    </span>
  );
}

type SourcePart = "repository" | "branch" | "path" | "token";

/**
 * "Deploys from" opened: what the connection is made of, a line each,
 * with a button that changes it in place for who `canEdit`. `editors`
 * makes each line's editor; it calls `done` to close it.
 */
function SourceEdit({
  conn,
  canEdit,
  pending,
  editors,
  onClose,
  onDisconnect,
  onRotate,
}: {
  conn: GitConnection;
  canEdit: boolean;
  pending: boolean;
  editors: (done: () => void) => Record<SourcePart, ReactNode>;
  onClose: () => void;
  onDisconnect: () => void;
  onRotate: () => void;
}) {
  const [part, setPart] = useState<SourcePart>();
  const change = (p: SourcePart, name: string) => ({
    editor: part === p && editors(() => setPart(undefined))[p],
    action: canEdit && (
      <Button small aria-label={`Change ${name}`} onClick={() => setPart(p)}>
        Change
      </Button>
    ),
  });
  const webhook = conn.mode === "webhook";
  return (
    <fieldset disabled={pending} data-editing className="min-w-0">
      <SourceLine label="Repository" {...change("repository", "repository")}>
        <a
          href={repoURL(conn)}
          target="_blank"
          rel="noreferrer"
          className="font-mono"
        >
          {repoText(conn)}
        </a>
      </SourceLine>
      <SourceLine
        label={webhook ? "Branch or tag" : "Branch"}
        {...change("branch", "branch")}
      >
        <span className="font-mono">{conn.branch}</span>
      </SourceLine>
      <SourceLine label="Path" {...change("path", "path")}>
        <span className="font-mono">{conn.dir ? `${conn.dir}/` : "/"}</span>
      </SourceLine>
      <SourceLine label="Last push">
        {conn.last_push_at ? ago(conn.last_push_at) : `none to ${conn.branch}`}
      </SourceLine>
      {webhook && (
        <>
          <SourceLine
            label="Webhook"
            action={
              <>
                {conn.webhook_url && <CopyButton text={conn.webhook_url} />}
                {canEdit && (
                  <Button small onClick={onRotate}>
                    New secret…
                  </Button>
                )}
              </>
            }
          >
            {conn.webhook_url ? (
              <span className="font-mono" title={conn.webhook_url}>
                {conn.webhook_url}
              </span>
            ) : (
              <span className="text-warn">no public address yet</span>
            )}
          </SourceLine>
          <SourceLine label="Token" {...change("token", "token")}>
            {conn.token_set ? "set" : "not set"}
          </SourceLine>
        </>
      )}
      <p className="mt-2 text-mut">
        {webhook
          ? "A push to a branch deploys it. A tag deploys when you press Deploy."
          : "Pushes to the branch deploy it, through the GitHub App."}
      </p>
      <div className="mt-2 flex flex-wrap items-center gap-2">
        <Button small onClick={onClose}>
          Close
        </Button>
        {canEdit && (
          <Button small danger onClick={onDisconnect}>
            Disconnect…
          </Button>
        )}
        <span className="text-mut text-xs">
          connected {ago(conn.created_at)} by {conn.created_by}
        </span>
      </div>
    </fieldset>
  );
}

function SourceLine({
  label,
  action,
  editor,
  children,
}: {
  label: string;
  action?: ReactNode;
  editor?: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="grid min-h-[34px] grid-cols-[84px_minmax(0,1fr)_auto] items-center gap-x-3 sm:grid-cols-[110px_minmax(0,1fr)_auto]">
      <span className="text-mut">{label}</span>
      {editor ? (
        <div className="col-span-2 py-1.5">{editor}</div>
      ) : (
        <>
          <span className="min-w-0 truncate">{children}</span>
          <span className="flex items-center gap-2">{action}</span>
        </>
      )}
    </div>
  );
}

/**
 * What GitHub's last push did (deployed, ignored and why) and a commit
 * queued behind the deploy in flight, for a service connected to a
 * repository: a line on Releases, since it is a record, not a setting.
 * Nothing until a push arrives.
 */
export function LastPush({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const conn = useGitSource(ref).data?.connection;
  if (!conn || (!conn.last_event && !conn.pending)) return null;
  return (
    <p className="flex flex-wrap gap-x-3 text-mut">
      {conn.last_event && (
        <span>
          Last push from GitHub:{" "}
          <span className="text-sec">{conn.last_event}</span>
          {conn.last_event_at && (
            <span className="text-faint"> · {since(conn.last_event_at)}</span>
          )}
        </span>
      )}
      {conn.pending && (
        <span>
          queued {commitText(conn.pending)}, waits for the current deploy
        </span>
      )}
    </p>
  );
}

/**
 * What the service does in previews (ADR 0077): whether pull requests
 * into its branch build it, forks too, the literal values copied, and
 * what its volumes start with. A service that builds them also shows
 * its environment's numbers, shared by every preview of it, and the open
 * previews.
 */
function PreviewsRow({
  serviceRef: ref,
  branch,
  noBuild,
  canEdit,
}: {
  serviceRef: ServiceRef;
  branch: string | undefined;
  noBuild: string;
  canEdit: boolean;
}) {
  const sp = useQuery(previewQueries.service(ref));
  const d = sp.data;
  if (sp.error) {
    return <Row label="Previews" value={<ErrorText error={sp.error} />} />;
  }
  if (!d) return null;
  const parts: ReactNode[] = [];
  if (d.build) parts.push(<span key="b">on</span>);
  else if (branch)
    parts.push(
      <span key="b" className="text-mut">
        off
      </span>,
    );
  if (d.build)
    parts.push(
      <span key="f" className="text-mut">
        {d.allow_forks ? "forks too" : "forks off"}
      </span>,
    );
  if (d.copy_variables.length > 0)
    parts.push(
      <span key="c">
        <span className="text-mut">copies </span>
        <span className="font-mono">{d.copy_variables.join(", ")}</span>
      </span>,
    );
  if (d.data !== "empty")
    parts.push(
      <span key="s">
        {previewDataText(d.data)} of {ref.environment}/{ref.service}
      </span>,
    );
  if (d.data === "masked" && d.masked?.columns)
    parts.push(
      <span key="m" className="text-mut">
        {d.masked.columns} columns masked
      </span>,
    );
  if (d.data !== "empty")
    parts.push(
      <span key="df" className="text-mut">
        {d.data_forks ? "forks get the data" : "forks start empty"}
      </span>,
    );
  if (parts.length === 0)
    parts.push(
      <span key="n" className="text-mut">
        copies nothing, volumes start empty
      </span>,
    );
  return (
    <>
      <Row
        label="Previews"
        hint={
          branch
            ? `Pull requests into ${branch}.`
            : "In other services' previews."
        }
        canEdit={canEdit}
        value={
          <span className="flex flex-wrap gap-x-1.5">
            {parts.map((p, i) => (
              <span key={(p as { key?: string }).key ?? i}>
                {i > 0 && <span className="text-faint">· </span>}
                {p}
              </span>
            ))}
          </span>
        }
        edit={(close) => (
          <PreviewsEdit
            serviceRef={ref}
            branch={branch}
            noBuild={noBuild}
            current={d}
            onDone={close}
          />
        )}
      />
      {d.build && <BaseRows serviceRef={ref} canEdit={canEdit} />}
    </>
  );
}

function BaseRows({
  serviceRef: ref,
  canEdit,
}: {
  serviceRef: ServiceRef;
  canEdit: boolean;
}) {
  const env = useQuery(previewQueries.environment(ref));
  const numbers = env.data;
  const settings = useQuery(previewQueries.settings(ref.project));
  const others = (settings.data?.services ?? [])
    .filter(
      (s) =>
        s.build &&
        s.environment === ref.environment &&
        s.service !== ref.service,
    )
    .map((s) => s.service);
  return (
    <>
      <Row
        label="Preview limits"
        hint={`Every preview of ${ref.environment}.`}
        canEdit={canEdit}
        value={
          env.error ? (
            <ErrorText error={env.error} />
          ) : (
            numbers && (
              <>
                <span className="font-mono">{ref.environment}</span>
                <span className="text-mut">'s previews: </span>
                <PreviewLimits numbers={numbers} />
              </>
            )
          )
        }
        edit={
          numbers &&
          ((close) => (
            <EnvironmentPreviewsForm
              env={ref}
              numbers={numbers}
              others={others}
              onDone={close}
            />
          ))
        }
      />
      <Row label="Open previews" value={<OpenPreviews env={ref} />} />
    </>
  );
}

function PreviewsEdit({
  serviceRef: ref,
  branch,
  noBuild,
  current,
  onDone,
}: {
  serviceRef: ServiceRef;
  branch: string | undefined;
  noBuild: string;
  current: ServicePreviews;
  onDone: () => void;
}) {
  const set = useSetServicePreviews();
  const [build, setBuild] = useState(current.build);
  const [forks, setForks] = useState(current.allow_forks);
  const [data, setData] = useState<PreviewData>(current.data);
  const [dataForks, setDataForks] = useState(current.data_forks);
  const [copies, setCopies] = useState(current.copy_variables.join(", "));
  const keys = copies.split(/[\s,]+/).filter(Boolean);
  const cli = servicePreviewsCli(
    `${build ? "on" : "off"}${build && forks ? " --forks" : ""}${keys.map((k) => ` --copy ${k}`).join("")}${data !== current.data ? ` --data ${data}` : ""}${data !== "empty" && dataForks ? " --data-forks" : ""}`,
    ref,
  );
  return (
    <form
      aria-label="Edit previews"
      className="flex max-w-[760px] flex-col gap-2"
      onSubmit={(e) => {
        e.preventDefault();
        set.mutate(
          {
            ref,
            req: {
              build,
              allow_forks: build && forks,
              copy_variables: keys,
              data,
              data_forks: data !== "empty" && dataForks,
            },
          },
          { onSuccess: onDone },
        );
      }}
      onKeyDown={(e) => e.key === "Escape" && onDone()}
    >
      <Check
        label={
          branch ? (
            <>
              Build a preview for pull requests into{" "}
              <span className="font-mono">{branch}</span>
            </>
          ) : (
            "Build pull requests"
          )
        }
        checked={build}
        disabled={!branch && !build}
        reason={noBuild}
        onChange={setBuild}
      />
      <Check
        label="Also pull requests from forks: they run code from anyone on GitHub"
        checked={build && forks}
        disabled={!build}
        onChange={setForks}
      />
      <PreviewDataChoice
        serviceRef={ref}
        current={current}
        value={data}
        onChange={setData}
      />
      <Check
        label="Forks get the data too; otherwise their previews start empty"
        checked={data !== "empty" && dataForks}
        disabled={data === "empty"}
        onChange={setDataForks}
      />
      <label className="flex flex-col gap-1">
        <span className="text-mut text-xs">
          Variables whose literal values previews copy; no other value is copied
        </span>
        <input
          value={copies}
          placeholder="none, e.g. PUBLIC_API_URL"
          spellCheck={false}
          onChange={(e) => setCopies(e.target.value)}
          className={`${input} w-full`}
        />
      </label>
      <EditFoot
        error={set.error}
        pending={set.isPending}
        submit="Save"
        cli={cli}
        onCancel={onDone}
      />
    </form>
  );
}

/**
 * Picks what a service's volumes start with in a new preview (ADR 0092),
 * with what that means under it: copies are for template databases (the
 * API names their sensitive marks), and real data turns the line into a
 * warning.
 */
function PreviewDataChoice({
  serviceRef: ref,
  current,
  value,
  onChange,
}: {
  serviceRef: ServiceRef;
  current: ServicePreviews;
  value: PreviewData;
  onChange: (v: PreviewData) => void;
}) {
  const org = useOrg();
  const db = current.masked;
  const options: (readonly [PreviewData, string])[] = [
    ["empty", "Empty"],
    ["snapshot", "Snapshot"],
  ];
  if (db) options.push(["masked", "Masked copy"], ["copy", "Copy"]);
  const base = `${ref.environment}/${ref.service}`;
  const toData = (
    <Link
      to="/$org/$project/$environment/$service/data"
      params={{ org, ...ref }}
      className="text-info hover:underline"
    >
      {db?.columns ? "Mark more in Data" : "Mark them in Data"}
    </Link>
  );
  let line: ReactNode = "Its volumes start empty.";
  if (value === "snapshot")
    line = (
      <span className="text-warn">
        ▲ Its newest snapshot, as it is: real data, sensitive columns included.
      </span>
    );
  if (value === "copy")
    line = (
      <span className="text-warn">
        ▲ Real data, sensitive columns included. Code in any pull request runs
        against it before anyone reviews it.
      </span>
    );
  if (value === "masked" && db)
    line =
      db.keys && db.keys > 0 ? (
        <span className="text-warn">
          {base} has {db.keys} sensitive key patterns, which a masked copy can't
          leave out yet: previews start empty.
        </span>
      ) : db.columns > 0 ? (
        <>
          A fresh copy of {base} when a preview opens, with {db.columns}{" "}
          sensitive columns in {db.tables} tables replaced as it is read.{" "}
          {toData}
        </>
      ) : (
        <>No sensitive columns are marked, so nothing is masked. {toData}</>
      );
  return (
    <div className="flex flex-col gap-1">
      <span className="text-mut text-xs">Data in previews</span>
      <Choice
        label="Data in previews"
        name="preview-data"
        value={value}
        options={options}
        onChange={onChange}
      />
      <span className="text-xs">{line}</span>
      {(value === "copy" || value === "masked") && current.copy_max_mb && (
        <span className="text-mut text-xs">
          Up to{" "}
          {current.copy_max_mb >= 1024
            ? `${current.copy_max_mb / 1024} GB`
            : `${current.copy_max_mb} MB`}
          ; a larger one starts empty · previews on {ref.environment}'s server
          only
        </span>
      )}
    </div>
  );
}

function ConnectForm({
  appReady,
  pending,
  error,
  connectCli,
  onSubmit,
  onCancel,
}: {
  appReady: boolean;
  pending: boolean;
  error: Error | null;
  connectCli: (
    repo: string,
    branch: string,
    dir: string,
    mode?: string,
    provider?: GitProvider,
  ) => string;
  onSubmit: (req: ConnectRequest) => void;
  onCancel: () => void;
}) {
  const [mode, setMode] = useState<"app" | "webhook">(
    appReady ? "app" : "webhook",
  );
  const [speaks, setSpeaks] = useState<"gitlab" | "gitea">("gitlab");
  const repos = useGitHubRepos(mode === "app");
  const [repo, setRepo] = useState<Schemas["GitHubRepo"] | null>(null);
  const [branch, setBranch] = useState("");
  const [typedRepo, setTypedRepo] = useState("");
  const [dir, setDir] = useState("");
  const [token, setToken] = useState("");
  const address = repoAddress(typedRepo);
  const unknown = !!address && !address.provider;
  const provider: GitProvider = address
    ? (address.provider ?? speaks)
    : "github";
  return (
    <div className="flex max-w-[760px] flex-col gap-2.5">
      {appReady && (
        <Choice
          label="Through"
          name="git-connect-mode"
          value={mode}
          options={[
            ["app", "GitHub App"],
            ["webhook", "Webhook, any host"],
          ]}
          onChange={setMode}
        />
      )}
      {mode === "app" && !repo && (
        <>
          {repos.error ? (
            <ErrorText error={repos.error} />
          ) : (
            <RepoPicker
              onEscape={onCancel}
              loading={repos.isPending}
              repos={repos.data?.repos ?? []}
              onPick={(r) => {
                setRepo(r);
                setBranch(r.default_branch);
              }}
            />
          )}
          <EditFoot error={error} onCancel={onCancel} />
        </>
      )}
      {mode === "app" && repo && (
        <>
          <span className="flex items-center gap-2">
            <span className="flex-1 font-mono text-fg">{repo.full_name}</span>
            <Button small onClick={() => setRepo(null)}>
              Another repository
            </Button>
          </span>
          <PathPick
            repo={repo.full_name}
            branch={branch}
            current=""
            error={error}
            onPick={(d) =>
              onSubmit({ mode: "app", repo: repo.full_name, branch, dir: d })
            }
            onCancel={onCancel}
            cli={(d) => connectCli(repo.full_name, branch, d)}
          />
          <span className="text-mut text-xs">
            Pick the directory to build at{" "}
            <span className="font-mono">{branch}</span>; ↵ connects. Change the
            branch after connecting.
          </span>
          {pending && <span className="text-mut text-xs">Connecting…</span>}
        </>
      )}
      {mode === "webhook" && (
        <form
          aria-label="Connect through a webhook"
          className="grid grid-cols-[100px_minmax(0,1fr)] items-center gap-x-3 gap-y-2"
          onSubmit={(e) => {
            e.preventDefault();
            onSubmit({
              mode: appReady && provider === "github" ? "webhook" : undefined,
              repo: typedRepo.trim(),
              branch: branch.trim() || "main",
              dir: dir.trim(),
              ...(token ? { token } : {}),
              ...(address ? { provider } : {}),
            });
          }}
        >
          <span className="text-mut text-xs">Repository</span>
          <input
            aria-label="Repository"
            ref={autofocus}
            value={typedRepo}
            placeholder="owner/repo, or the repository's address on GitLab, Gitea or Forgejo"
            spellCheck={false}
            onChange={(e) => setTypedRepo(e.target.value)}
            className={`${input} w-full`}
          />
          {address && (
            <>
              <span />
              <span className="text-mut text-xs">
                {address.provider ? `${providerName[address.provider]}, ` : ""}
                {address.host},{" "}
                {provider === "gitlab" ? "project" : "repository"}{" "}
                <span className="font-mono">{address.path || "?"}</span>
              </span>
            </>
          )}
          {unknown && (
            <>
              <span className="text-mut text-xs">Speaks</span>
              <Choice
                label="Speaks"
                name="git-connect-provider"
                value={speaks}
                options={[
                  ["gitlab", "GitLab"],
                  ["gitea", "Gitea or Forgejo"],
                ]}
                onChange={setSpeaks}
              />
            </>
          )}
          <span className="text-mut text-xs">Branch</span>
          <input
            aria-label="Branch"
            value={branch}
            placeholder="main"
            spellCheck={false}
            onChange={(e) => setBranch(e.target.value)}
            className={`${input} w-full`}
          />
          <span className="text-mut text-xs">Path</span>
          <input
            aria-label="Path"
            value={dir}
            placeholder="the repository root"
            spellCheck={false}
            onChange={(e) => setDir(e.target.value)}
            className={`${input} w-full`}
          />
          <span className="text-mut text-xs">Token</span>
          <input
            type="password"
            aria-label="Token"
            autoComplete="new-password"
            value={token}
            placeholder={`for a private repository: ${tokenHint[provider]}`}
            onChange={(e) => setToken(e.target.value)}
            className={`${input} w-full`}
          />
          <span className="col-span-2">
            <EditFoot
              error={error}
              pending={pending}
              submit="Connect"
              cli={connectCli(
                typedRepo.trim(),
                branch.trim(),
                dir.trim(),
                appReady && provider === "github" ? "webhook" : undefined,
                unknown ? provider : undefined,
              )}
              onCancel={onCancel}
            />
          </span>
        </form>
      )}
    </div>
  );
}

function WebhookSetup({
  result,
  onDone,
}: {
  result: ConnectResult;
  onDone: () => void;
}) {
  const conn = result.connection;
  const secret = result.secret ?? "";
  return (
    <div
      role="alert"
      className="mt-2 flex max-w-[860px] flex-col gap-2 rounded-panel bg-panel p-3"
    >
      <WebhookSteps conn={conn} secret={secret} />
      <span className="flex items-center gap-3">
        <span className="text-warn">The secret is not shown again.</span>
        <Button small onClick={onDone}>
          Done
        </Button>
      </span>
    </div>
  );
}

/** What a token needs on each host, for placeholders. */
const tokenHint: Record<GitProvider, string> = {
  github: "fine-grained, Contents read",
  gitlab: "project access token, read_api (api for statuses)",
  gitea: "access token, repository read (write for statuses)",
};
