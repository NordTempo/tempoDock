import { useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useIsAdmin } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { Dialog } from "../../ui/Dialog";
import { plural } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  ErrorText,
  MoreItem,
  MoreMenu,
  Page,
  Panel,
} from "../../ui/kit";
import { Field, Fields, Footer, input } from "../create/form";
import { OrgSettingsBar } from "../org/SettingsBar";
import {
  type GitHubAppStatus,
  type GitHubInstallation,
  githubOrgQuery,
  useAssign,
  useCreateApp,
  useInstall,
  useRemoveApp,
} from "./data";

// GitHub in the org's settings (ADR 0062, 0105; mock O-A): one table of
// the Apps the org deploys through, each with its installations under it.
// The org's own Apps are its admins' to create, install and remove; their
// installations on the owner account are the org's. The platform's Apps
// stay the platform's: the org installs them on its own GitHub accounts
// and manages those installations. Services connect repositories from
// any of them, the org's own first.

export function OrgGitHubPage() {
  const { data } = useSuspenseQuery(githubOrgQuery());
  const admin = useIsAdmin();
  const [creating, setCreating] = useState(false);
  const apps = data.apps ?? [];
  const add = () => setCreating(true);
  useShortcuts(
    admin ? [{ key: "n", label: "create GitHub App", run: add }] : [],
  );
  return (
    <>
      <OrgSettingsBar
        actions={
          admin && (
            <Button primary onClick={add}>
              Create App <kbd>N</kbd>
            </Button>
          )
        }
      />
      <Page>
        {creating && <CreateDialog onClose={() => setCreating(false)} />}
        {apps.length === 0 ? (
          <p className="max-w-[70ch] text-mut">
            No GitHub App, so services connect their repositories with a token.
            Create one of your own, or ask a platform operator for a shared one.
          </p>
        ) : (
          <Panel>
            <table>
              <thead>
                <tr>
                  <th>App and accounts</th>
                  <th className="max-sm:hidden">Owner</th>
                  <th className="max-sm:hidden">Repositories</th>
                  <th className="max-sm:hidden">Used by</th>
                  <th className="max-sm:hidden">State</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {apps.map((a) => (
                  <AppRows key={a.app.slug} app={a} admin={admin} />
                ))}
              </tbody>
            </table>
          </Panel>
        )}
      </Page>
    </>
  );
}

function AppRows({ app: a, admin }: { app: GitHubAppStatus; admin: boolean }) {
  const install = useInstall();
  const remove = useRemoveApp();
  const [asking, setAsking] = useState(false);
  const own = !!a.app.org;
  const installations = a.installations ?? [];
  return (
    <>
      <tr>
        <td className="pt-3.5 pb-1.5 font-semibold max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
          <a
            href={a.app.url}
            target="_blank"
            rel="noreferrer"
            className="font-mono"
          >
            {a.app.slug}
          </a>{" "}
          <span className="text-xs font-normal text-faint">
            {own ? "this organization" : "platform"}
          </span>
        </td>
        <td className="pt-3.5 pb-1.5 text-mut max-sm:hidden">{a.app.owner}</td>
        <td className="max-sm:hidden" />
        <td className="max-sm:hidden" />
        <td className="max-sm:hidden" />
        <td className="pt-3 pb-1 text-right whitespace-nowrap sm:w-full">
          {admin && (
            <span className="inline-flex items-center gap-2">
              <Act
                small
                cli={`dock github install --app ${a.app.slug}`}
                disabled={install.isPending}
                onClick={() => install.mutate({ app: a.app.slug })}
              >
                Install
              </Act>
              {own && (
                <MoreMenu label={`More for ${a.app.slug}`}>
                  {(close) => (
                    <MoreItem
                      close={close}
                      danger
                      cli={`dock github app remove ${a.app.slug}`}
                      onClick={() => setAsking(true)}
                    >
                      Remove App…
                    </MoreItem>
                  )}
                </MoreMenu>
              )}
            </span>
          )}
          {asking && (
            <Confirm
              danger
              action={`Remove ${a.app.slug}`}
              cli={`dock github app remove ${a.app.slug}`}
              pending={remove.isPending}
              error={remove.error}
              onConfirm={() => remove.mutate(a.app.slug)}
              onCancel={() => {
                remove.reset();
                setAsking(false);
              }}
            >
              Dock forgets the App. Services connected through it stop deploying
              until they connect another way. Delete it on GitHub too.
            </Confirm>
          )}
        </td>
      </tr>
      {(install.error || a.installations_error) && (
        <tr>
          <td colSpan={6} className="py-1 pl-5 whitespace-normal">
            <ErrorText error={install.error} />
            {a.installations_error && (
              <span className="text-xs text-warn">
                GitHub couldn't list the installations: {a.installations_error}
              </span>
            )}
          </td>
        </tr>
      )}
      {installations.length === 0 ? (
        <tr>
          <td colSpan={6} className="py-2 pl-5 text-mut">
            Not installed for this organization.
          </td>
        </tr>
      ) : (
        installations.map((i) => (
          <InstallationRow
            key={i.id}
            installation={i}
            owner={own ? a.app.owner : undefined}
            admin={admin}
          />
        ))
      )}
    </>
  );
}

function InstallationRow({
  installation: i,
  owner,
  admin,
}: {
  installation: GitHubInstallation;
  owner?: string;
  admin: boolean;
}) {
  const unassign = useAssign();
  const [asking, setAsking] = useState(false);
  const state = !i.org ? (
    <span className="text-mut">not counted: not on {owner}</span>
  ) : i.missing ? (
    <span className="text-fail">removed on GitHub</span>
  ) : i.suspended ? (
    <span className="text-warn">suspended on GitHub</span>
  ) : (
    <span className="text-ok">installed</span>
  );
  return (
    <tr className="*:align-middle hover:bg-hover">
      <td className="py-2 pl-5 max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
        <span className="font-mono">
          {i.url ? (
            <a href={i.url} target="_blank" rel="noreferrer">
              {i.account}
            </a>
          ) : (
            i.account
          )}
        </span>
        <span className="block text-2xs text-mut sm:hidden">
          {state}
          {i.repositories && ` · ${i.repositories} repositories`} ·{" "}
          {plural(i.connections, "service")}
        </span>
      </td>
      <td className="max-sm:hidden" />
      <td className="py-2 text-mut max-sm:hidden">{i.repositories ?? "·"}</td>
      <td className="py-2 max-sm:hidden">{plural(i.connections, "service")}</td>
      <td className="py-2 max-sm:hidden">{state}</td>
      <td className="py-1.5 text-right sm:w-full">
        {admin && i.org && (
          <MoreMenu label={`More for ${i.account}`}>
            {(close) => (
              <MoreItem
                close={close}
                danger
                cli={`dock github unassign ${i.id}`}
                onClick={() => setAsking(true)}
              >
                Remove…
              </MoreItem>
            )}
          </MoreMenu>
        )}
        {asking && (
          <Confirm
            danger
            action="Remove"
            cli={`dock github unassign ${i.id}`}
            title={`Remove the installation on ${i.account}?`}
            pending={unassign.isPending}
            error={unassign.error}
            onConfirm={() =>
              unassign.mutate(
                { id: i.id, org: "" },
                { onSuccess: () => setAsking(false) },
              )
            }
            onCancel={() => setAsking(false)}
          >
            This organization stops using it. Services connected through it stop
            deploying on push until they connect another way. Uninstall the App
            on GitHub to remove it there too.
          </Confirm>
        )}
      </td>
    </tr>
  );
}

function CreateDialog({ onClose }: { onClose: () => void }) {
  const create = useCreateApp(false);
  const [owner, setOwner] = useState("");
  const flag = owner.trim() ? ` --owner ${owner.trim()}` : "";
  return (
    <Dialog title="Create GitHub App" onClose={onClose}>
      <form
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          create.mutate({ owner: owner.trim() || undefined });
        }}
      >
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
        </Fields>
        <p className="text-mut">
          The App is private: only that account can install it. GitHub asks you
          to confirm its name, then sends you back here.
        </p>
        <Footer
          submit="Continue on GitHub"
          pending={create.isPending}
          error={create.error}
          cli={[`dock github app create${flag}`]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
