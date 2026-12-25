import { useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import type { components } from "../../api/schema";
import { useOrgAdmin } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { Dialog } from "../../ui/Dialog";
import { plural } from "../../ui/format";
import { Button, Confirm, Long, Page, Panel } from "../../ui/kit";
import {
  Field,
  Fields,
  Footer,
  Group,
  invalid,
  nameProblem,
  toName,
  useValidation,
} from "../create/form";
import {
  orgQueries,
  type RunsOn,
  useRemoveOrgEnvironment,
  useSetOrgEnvironment,
} from "./data";
import {
  previews,
  RunsOnPicker,
  ServerTicks,
  setCli,
  type Ticks,
} from "./RunsOn";
import { OrgSettingsBar } from "./SettingsBar";

type Environment = components["schemas"]["OrgEnvironment"];

const fixed = ["production", previews];

/**
 * The organization's environments and the servers each runs on (`dock org
 * environment`). Admins only: nobody else sees server names.
 */
export function EnvironmentsPage() {
  if (!useOrgAdmin()) {
    return (
      <>
        <OrgSettingsBar />
        <Page>
          <p className="text-mut">
            Only the organization's admins see where its environments run.
          </p>
        </Page>
      </>
    );
  }
  return <Environments />;
}

function Environments() {
  const envs = useSuspenseQuery(orgQueries.environments()).data;
  const [adding, setAdding] = useState(false);
  const add = () => setAdding(true);
  useShortcuts([{ key: "n", label: "add environment", run: add }]);
  return (
    <>
      <OrgSettingsBar
        actions={
          <Button primary onClick={add}>
            Add environment <kbd>N</kbd>
          </Button>
        }
      />
      <Page>
        <Panel className="@container">
          <table>
            <thead>
              <tr>
                <th>Environment</th>
                <th>Runs on</th>
                <th className="text-right @max-[560px]:hidden">Projects</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {envs.map((e) => (
                <EnvironmentRow key={e.name} env={e} />
              ))}
            </tbody>
          </table>
        </Panel>
        {adding && (
          <AddEnvironment
            taken={envs.map((e) => e.name)}
            onClose={() => setAdding(false)}
          />
        )}
      </Page>
    </>
  );
}

function EnvironmentRow({ env }: { env: Environment }) {
  return (
    <tr>
      <td className="py-2 whitespace-nowrap">
        {env.name === previews ? (
          "PR previews"
        ) : (
          <Long className="@max-[560px]:w-auto @max-[560px]:max-w-none max-w-80">
            <span className="font-mono font-medium">{env.name}</span>
          </Long>
        )}
      </td>
      <td className="py-1.5 whitespace-normal">
        <RunsOnMenu env={env} />
      </td>
      <td className="py-2 text-right tabular-nums @max-[560px]:hidden">
        {env.projects}
      </td>
      <td className="py-1.5 text-right @min-[560px]:w-full">
        {!fixed.includes(env.name) && <Remove env={env} />}
      </td>
    </tr>
  );
}

function RunsOnMenu({ env }: { env: Environment }) {
  const set = useSetOrgEnvironment();
  const names = (env.servers ?? []).map((s) => s.name);
  return (
    <RunsOnPicker
      what={env.name === previews ? "PR previews" : env.name}
      value={{
        any_server: env.any_server,
        servers: env.any_server ? [] : names,
      }}
      none={names.length === 0}
      disabled={set.isPending}
      error={set.error}
      onChange={(to) => set.mutate({ name: env.name, ...to })}
    >
      {(ticks) => <OrgServerTicks {...ticks} />}
    </RunsOnPicker>
  );
}

/** ServerTicks for the servers the organization may use. */
function OrgServerTicks(props: Omit<Ticks, "servers">) {
  const servers = useSuspenseQuery(orgQueries.servers()).data;
  return <ServerTicks {...props} servers={servers} />;
}

function Remove({ env: { name, projects } }: { env: Environment }) {
  const remove = useRemoveOrgEnvironment();
  const [asking, setAsking] = useState(false);
  const cli = `dock org environment remove ${name}`;
  return (
    <>
      <Button
        small
        onClick={() => setAsking(true)}
        aria-label={`Remove ${name}`}
      >
        Remove
      </Button>
      {asking && (
        <Confirm
          danger
          action={`Remove ${name}`}
          cli={cli}
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() =>
            remove.mutate(name, { onSuccess: () => setAsking(false) })
          }
          onCancel={() => setAsking(false)}
        >
          {projects > 0 &&
            `${plural(projects, "project")} ${projects === 1 ? "has" : "have"} it and will keep it. `}
          Projects can no longer add it.
        </Confirm>
      )}
    </>
  );
}

function AddEnvironment({
  taken,
  onClose,
}: {
  taken: string[];
  onClose: () => void;
}) {
  const set = useSetOrgEnvironment();
  const [name, setName] = useState("");
  const [runsOn, setRunsOn] = useState<RunsOn>({
    any_server: true,
    servers: [],
  });
  const v = useValidation();
  const wrong = taken.includes(name)
    ? `${name} is already in the list.`
    : nameProblem("environment", name);
  const error = wrong ?? v.required(!name, "Enter a name.");
  return (
    <Dialog title="Add environment" onClose={onClose}>
      <form
        ref={v.form}
        className="flex flex-col"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(!!name && !wrong)) return;
          set.mutate({ name, ...runsOn }, { onSuccess: onClose });
        }}
      >
        <Fields>
          <Field label="Name" error={error}>
            <input
              data-autofocus
              placeholder="staging"
              value={name}
              onChange={(e) => setName(toName(e.target.value))}
              spellCheck={false}
              autoComplete="off"
              aria-invalid={!!error}
              className={`field w-full font-mono ${invalid(error)}`}
            />
          </Field>
          <Group label="Runs on">
            <OrgServerTicks value={runsOn} onChange={setRunsOn} />
          </Group>
        </Fields>
        <Footer
          submit="Add environment"
          pending={set.isPending}
          error={set.error}
          cli={[setCli(name, runsOn)]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
