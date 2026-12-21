import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useShortcuts } from "../../shell/keys";
import { Dialog } from "../../ui/Dialog";
import { ErrorBlock } from "../../ui/ErrorBlock";
import { ago, plural } from "../../ui/format";
import {
  Act,
  Button,
  Check,
  Confirm,
  CopyButton,
  ErrorText,
  MoreItem,
  MoreMenu,
  Page,
  PageBar,
  Panel,
  Prop,
} from "../../ui/kit";
import { Field, Fields, Footer, Group, input } from "../create/form";
import {
  type GitHubAppStatus,
  type GitHubInstallation,
  useAssign,
  useCreateApp,
  useGitHub,
  useInstall,
  useRemoveApp,
  useSetClientSecret,
} from "./data";

// and the org each deploys for (ADR 0031, 0105). The platform's Apps come
// installed a platform App (ADR 0066).

const shownApps = 30;

export function GitHubPage() {
  const { data: gh, refetch, isFetching } = useGitHub();
  const all = gh.apps ?? [];
  const apps = all.slice(0, shownApps);
  const [creating, setCreating] = useState(false);
  const add = () => setCreating(true);
  useShortcuts([
    {
      key: "n",
      label: "create platform App",
      disabled: !!gh.hooks_hint,
      run: add,
    },
  ]);
  return (
    <>
      <PageBar
        title="GitHub"
        actions={
          <>
            {apps.length > 0 && (
              <Act
                cli="dock github status"
                disabled={isFetching}
                onClick={() => refetch()}
              >
                Check again
              </Act>
            )}
            <Button
              primary
              disabled={!!gh.hooks_hint}
              reason="set Dock's address first"
              onClick={add}
            >
              Create platform App <kbd>N</kbd>
            </Button>
          </>
        }
      />
      <Page>
        {gh.hooks_hint && (
          <p className="text-warn">
            GitHub needs a public address to deliver pushes to.{" "}
            <Link to="/console/address" className="underline">
              Set Dock's address
            </Link>{" "}
            first.
          </p>
        )}
        {creating && <CreateDialog onClose={() => setCreating(false)} />}
        {apps.length === 0 && (
          <p className="max-w-[70ch] text-mut">
            No GitHub App. With one, pushes deploy, and commits and pull
            requests show how it went.
          </p>
        )}
        {apps.map((a) => (
          <AppSection
            key={a.app.slug}
            app={a}
            orgs={gh.orgs ?? []}
            callbackURL={gh.callback_url ?? ""}
          />
        ))}
        {all.length > apps.length && (
          <p className="text-mut">
            {all.length - apps.length} more organizations' Apps:{" "}
            <span className="font-mono">dock github status</span>
          </p>
        )}
      </Page>
    </>
  );
}

function AppSection({
  app: a,
  orgs,
  callbackURL,
}: {
  app: GitHubAppStatus;
  orgs: string[];
  callbackURL: string;
}) {
  const remove = useRemoveApp();
  const [asking, setAsking] = useState<"install" | "remove">();
  const app = a.app;
  return (
    <section
      aria-labelledby={`app-${app.slug}`}
      className="flex flex-col gap-2"
    >
      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
        <h2
          id={`app-${app.slug}`}
          className="font-mono text-lg font-semibold wrap-anywhere"
        >
          {app.slug}
        </h2>
        <span className="text-xs text-mut">
          {app.org ? `${app.org}'s own` : "for every organization"}
        </span>
        <span className="ml-auto flex items-center gap-2">
          {!app.org && (
            <Button small onClick={() => setAsking("install")}>
              Install…
            </Button>
          )}
          <MoreMenu label={`More for ${app.slug}`}>
            {(close) => (
              <MoreItem
                close={close}
                danger
                cli={`dock github app remove ${app.slug}`}
                onClick={() => setAsking("remove")}
              >
                Remove App…
              </MoreItem>
            )}
          </MoreMenu>
        </span>
      </div>
      <dl className="props">
        <Prop label="App">
          <a
            href={app.url}
            target="_blank"
            rel="noreferrer"
            className="underline underline-offset-3"
          >
            {app.name}
          </a>{" "}
          <span className="text-mut">
            on {app.owner} · created {ago(app.created_at)} by {app.created_by}
          </span>
        </Prop>
        <Prop label="Webhook">
          {a.webhook_url ? (
            <span className="flex flex-wrap items-center gap-2">
              <span className="min-w-0 font-mono wrap-anywhere">
                {a.webhook_url}
              </span>
              <CopyButton text={a.webhook_url} />
            </span>
          ) : (
            <span className="text-warn">no public address</span>
          )}
        </Prop>
        <Prop label="Permissions">
          <span className="text-mut">
            contents and metadata read, statuses and pull requests write, push
            events
          </span>
        </Prop>
        {!app.org && (
          <Prop label="Installs">
            {app.verifies_installs ? (
              "checked against the installer's GitHub account"
            ) : (
              <ClientSecretForm slug={app.slug} callbackURL={callbackURL} />
            )}
          </Prop>
        )}
      </dl>
      <Installations app={a} orgs={orgs} />
      {asking === "install" && (
        <InstallDialog
          app={app.slug}
          orgs={orgs}
          onClose={() => setAsking(undefined)}
        />
      )}
      {asking === "remove" && (
        <Confirm
          danger
          action={`Remove ${app.slug}`}
          cli={`dock github app remove ${app.slug}`}
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(app.slug)}
          onCancel={() => {
            remove.reset();
            setAsking(undefined);
          }}
        >
          Dock forgets the App. Services connected through it stop deploying
          until they are reconnected. Delete it on GitHub too.
        </Confirm>
      )}
    </section>
  );
}

function ClientSecretForm({
  slug,
  callbackURL,
}: {
  slug: string;
  callbackURL: string;
}) {
  const set = useSetClientSecret();
  const [secret, setSecret] = useState("");
  return (
    <div className="flex flex-col gap-1.5">
      <span className="text-warn">
        Not checked, so only install links an operator makes work.
      </span>
      <span className="text-mut">
        In the App's settings on GitHub, add the callback URL{" "}
        <span className="font-mono wrap-anywhere">{callbackURL}</span>{" "}
        <CopyButton text={callbackURL} /> and generate a client secret.
      </span>
      <form
        aria-label="Set the GitHub App's client secret"
        className="flex flex-wrap items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          set.mutate({ slug, secret: secret.trim() });
        }}
      >
        <input
          type="password"
          aria-label="Client secret"
          placeholder="client secret"
          autoComplete="new-password"
          value={secret}
          onChange={(e) => setSecret(e.target.value)}
          className="field min-w-0 flex-[1_1_200px] py-[5px] font-mono"
        />
        <Act
          small
          primary
          type="submit"
          cli={`dock github app secret ${slug}`}
          disabled={!secret.trim() || set.isPending}
        >
          Save
        </Act>
        <ErrorText error={set.error} />
      </form>
    </div>
  );
}

function Installations({
  app: a,
  orgs,
}: {
  app: GitHubAppStatus;
  orgs: string[];
}) {
  const assign = useAssign();
  const { refetch } = useGitHub();
  const installations = a.installations ?? [];
  return (
    <div className="flex flex-col gap-2">
      {a.installations_error && (
        <ErrorBlock
          error={
            new Error(
              `GitHub couldn't list the installations: ${a.installations_error}`,
            )
          }
          onRetry={() => refetch()}
        />
      )}
      {installations.length === 0 ? (
        <p className="text-mut">
          {a.app.org
            ? `Not installed yet. ${a.app.org}'s admins install it.`
            : "Not installed anywhere yet."}
        </p>
      ) : (
        <Panel>
          <table>
            <thead>
              <tr>
                <th>Installation</th>
                <th className="max-sm:hidden">Repositories</th>
                <th className="text-right max-sm:hidden">Services</th>
                <th className="sm:w-full">Organization</th>
              </tr>
            </thead>
            <tbody>
              {installations.map((i) => (
                <InstallationRow
                  key={i.id}
                  installation={i}
                  owner={a.app.org ? a.app.owner : undefined}
                  orgs={orgs}
                  pending={assign.isPending}
                  onAssign={(org) =>
                    assign.mutate({ id: i.id, org, app: a.app.slug })
                  }
                />
              ))}
            </tbody>
          </table>
        </Panel>
      )}
      <ErrorText error={assign.error} />
    </div>
  );
}

function InstallationRow({
  installation: i,
  owner,
  orgs,
  pending,
  onAssign,
}: {
  installation: GitHubInstallation;
  owner?: string;
  orgs: string[];
  pending: boolean;
  onAssign: (org: string) => void;
}) {
  const cli = (org: string) =>
    org ? `dock github assign ${i.id} ${org}` : `dock github unassign ${i.id}`;
  return (
    <tr className="*:align-middle hover:bg-hover">
      <td className="py-2 max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
        {i.url ? (
          <a
            href={i.url}
            target="_blank"
            rel="noreferrer"
            className="font-mono"
          >
            {i.account}
          </a>
        ) : (
          <span className="font-mono">{i.account}</span>
        )}
        {i.missing && <span className="text-warn"> uninstalled</span>}
        {i.suspended && <span className="text-warn"> suspended</span>}
        <span className="block text-2xs text-mut sm:hidden">
          {i.repositories ? `${i.repositories} repositories · ` : ""}
          {plural(i.connections, "service")}
        </span>
      </td>
      <td className="py-2 text-mut max-sm:hidden">
        {i.repositories || "unknown"}
      </td>
      <td className="py-2 text-right font-mono text-mut tabular-nums max-sm:hidden">
        {i.connections}
      </td>
      <td className="py-1.5 max-sm:whitespace-normal">
        {owner !== undefined ? (
          i.org ? (
            <span>{i.org}</span>
          ) : (
            <span className="text-mut">not counted: not on {owner}</span>
          )
        ) : (
          <select
            aria-label={`Organization for ${i.account}`}
            value={i.org ?? ""}
            disabled={pending}
            title={cli(i.org ?? "")}
            onChange={(e) => onAssign(e.target.value)}
            className={i.org ? "" : "text-warn"}
          >
            <option value="">unassigned</option>
            {orgs.map((o) => (
              <option key={o}>{o}</option>
            ))}
          </select>
        )}
      </td>
    </tr>
  );
}

function InstallDialog({
  app,
  orgs,
  onClose,
}: {
  app: string;
  orgs: string[];
  onClose: () => void;
}) {
  const install = useInstall();
  const [org, setOrg] = useState(orgs[0] ?? "");
  return (
    <Dialog title={`Install ${app}`} onClose={onClose}>
      <form
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          install.mutate({ org, app });
        }}
      >
        <Fields>
          <Field
            label="For"
            note="GitHub asks which account and repositories, then sends you back here."
          >
            <select
              value={org}
              onChange={(e) => setOrg(e.target.value)}
              className="field py-[5px]"
            >
              {orgs.map((o) => (
                <option key={o}>{o}</option>
              ))}
            </select>
          </Field>
        </Fields>
        <Footer
          submit="Continue on GitHub"
          pending={install.isPending}
          disabled={!org}
          reason="Create an organization first."
          error={install.error}
          cli={[`dock github install ${org || "<org>"} --app ${app}`]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}

function CreateDialog({ onClose }: { onClose: () => void }) {
  const create = useCreateApp(true);
  const [owner, setOwner] = useState("");
  const [isPublic, setPublic] = useState(false);
  const flag =
    (owner.trim() ? ` --owner ${owner.trim()}` : "") +
    (isPublic ? " --public" : "");
  return (
    <Dialog title="Create platform App" onClose={onClose}>
      <form
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          create.mutate({
            owner: owner.trim() || undefined,
            public: isPublic,
          });
        }}
      >
        <p className="text-mut">
          One App every organization can deploy through. It reads code, receives
          pushes, and posts statuses and comments. An organization can also make
          its own in its settings.
        </p>
        <Fields>
          <Field
            label="Owner"
            note="The GitHub organization that owns it. Empty means your account."
          >
            <input
              placeholder="your account"
              value={owner}
              onChange={(e) => setOwner(e.target.value)}
              spellCheck={false}
              className={input}
            />
          </Field>
          <Group
            label="Installs"
            note={
              isPublic
                ? "Organizations deploy from their own accounts. GitHub can't make it private again."
                : "Only the owner's account can install it. GitHub can make it public later."
            }
          >
            <Check
              label="Any GitHub account can install it"
              checked={isPublic}
              onChange={setPublic}
            />
          </Group>
        </Fields>
        <Footer
          submit="Continue on GitHub"
          pending={create.isPending}
          error={create.error}
          cli={[`dock github app create --platform${flag}`]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
