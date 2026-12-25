import { useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useIsAdmin } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { Dialog } from "../../ui/Dialog";
import { ago } from "../../ui/format";
import {
  Button,
  Confirm,
  Long,
  MoreItem,
  MoreMenu,
  Page,
  Panel,
} from "../../ui/kit";
import { Field, Fields, Footer, invalid, useValidation } from "../create/form";
import {
  orgQueries,
  useDeleteRegistryCredential,
  useSetRegistryCredential,
} from "./data";
import { OrgSettingsBar } from "./SettingsBar";

/**
 * The organization's registry credentials (`dock registry credentials`,
 * ADR 0051): deploys of images from a host listed here pull with its
 * username and password. Admins only: the API refuses everyone else.
 * Passwords are write-only.
 */
export function RegistriesPage() {
  if (!useIsAdmin()) {
    return (
      <>
        <OrgSettingsBar />
        <Page>
          <p className="text-mut">
            Only the organization's admins see registry credentials.
          </p>
        </Page>
      </>
    );
  }
  return <Registries />;
}

function Registries() {
  const creds = useSuspenseQuery(orgQueries.registryCredentials()).data;
  const [form, setForm] = useState<{ host: string; username: string }>();
  const add = () => setForm({ host: "", username: "" });
  useShortcuts([{ key: "n", label: "add registry login", run: add }]);
  return (
    <>
      <OrgSettingsBar
        actions={
          <Button primary onClick={add}>
            Add registry login <kbd>N</kbd>
          </Button>
        }
      />
      <Page>
        {creds.length === 0 ? (
          <p className="text-mut">
            No registry logins. Deploys pull every image anonymously.
          </p>
        ) : (
          <Panel className="@container">
            <table>
              <thead>
                <tr>
                  <th>Host</th>
                  <th>Username</th>
                  <th className="@max-[520px]:hidden">Updated</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {creds.map((c) => (
                  <CredentialRow
                    key={c.host}
                    host={c.host}
                    username={c.username}
                    updated={c.updated_at}
                    by={c.updated_by}
                    onReplace={() =>
                      setForm({ host: c.host, username: c.username })
                    }
                  />
                ))}
              </tbody>
            </table>
          </Panel>
        )}
        {form && (
          <CredentialDialog {...form} onClose={() => setForm(undefined)} />
        )}
      </Page>
    </>
  );
}

function CredentialRow({
  host,
  username,
  updated,
  by,
  onReplace,
}: {
  host: string;
  username: string;
  updated: string;
  by: string;
  onReplace: () => void;
}) {
  const remove = useDeleteRegistryCredential();
  const [asking, setAsking] = useState(false);
  return (
    <tr>
      <td className="py-2 font-mono">
        <Long className="@max-[520px]:w-auto @max-[520px]:max-w-none max-w-[clamp(160px,31cqw,380px)]">
          {host}
        </Long>
        <span className="block font-sans text-2xs text-mut @min-[520px]:hidden">
          updated {ago(updated)}
        </span>
      </td>
      <td className="py-2 font-mono">
        <Long className="@max-[520px]:w-auto @max-[520px]:max-w-none max-w-[clamp(160px,28cqw,320px)]">
          {username}
        </Long>
      </td>
      <td className="py-2 text-faint @max-[520px]:hidden" title={by}>
        {ago(updated)}
      </td>
      <td className="py-1.5 text-right whitespace-nowrap @min-[520px]:w-full">
        <span className="inline-flex gap-2">
          <Button small onClick={onReplace}>
            Replace
          </Button>
          <MoreMenu label={`More for ${host}`}>
            {(close) => (
              <MoreItem
                close={close}
                danger
                cli={`dock registry logout ${host}`}
                disabled={remove.isPending}
                onClick={() => setAsking(true)}
              >
                Remove login…
              </MoreItem>
            )}
          </MoreMenu>
        </span>
        {asking && (
          <Confirm
            danger
            action={`Remove the login for ${host}`}
            cli={`dock registry logout ${host}`}
            pending={remove.isPending}
            error={remove.error}
            onConfirm={() =>
              remove.mutate(host, { onSuccess: () => setAsking(false) })
            }
            onCancel={() => setAsking(false)}
          >
            Deploys of private images from {host} fail until a login is added
            again. Services already running keep running.
          </Confirm>
        )}
      </td>
    </tr>
  );
}

function CredentialDialog({
  host: replacing,
  username: current,
  onClose,
}: {
  /** The login to replace; "" for a new one. */
  host: string;
  username: string;
  onClose: () => void;
}) {
  const set = useSetRegistryCredential();
  const [typed, setHost] = useState(replacing);
  const [username, setUsername] = useState(current);
  const [secret, setSecret] = useState("");
  const host = typed.trim();
  const v = useValidation();
  const hostError = v.required(!host, "Enter the registry's host.");
  const userError = v.required(!username, "Enter a username.");
  const secretError = v.required(!secret, "Enter a password or token.");
  return (
    <Dialog
      title={
        replacing ? `Replace the login for ${replacing}` : "Add registry login"
      }
      onClose={onClose}
    >
      <form
        ref={v.form}
        className="flex flex-col"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(!!host && !!username && !!secret)) return;
          set.mutate(
            { host, username, password: secret },
            { onSuccess: onClose },
          );
        }}
      >
        <Fields>
          {!replacing && (
            <Field label="Host" error={hostError}>
              <input
                placeholder="ghcr.io"
                value={typed}
                onChange={(e) => setHost(e.target.value)}
                spellCheck={false}
                aria-invalid={!!hostError}
                className={`field w-full font-mono ${invalid(hostError)}`}
              />
            </Field>
          )}
          <Field label="Username" error={userError}>
            <input
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              spellCheck={false}
              autoComplete="off"
              aria-invalid={!!userError}
              className={`field w-full font-mono ${invalid(userError)}`}
            />
          </Field>
          <Field
            label="Password"
            note="Or an access token. Never shown again."
            error={secretError}
          >
            <input
              data-autofocus={replacing ? true : undefined}
              type="password"
              value={secret}
              onChange={(e) => setSecret(e.target.value)}
              autoComplete="new-password"
              aria-invalid={!!secretError}
              className={`field w-full font-mono ${invalid(secretError)}`}
            />
          </Field>
        </Fields>
        <Footer
          submit={replacing ? "Replace login" : "Add login"}
          pending={set.isPending}
          error={set.error}
          cli={[
            `dock registry login ${host || "HOST"} -u ${username || "NAME"} --password-stdin`,
          ]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
