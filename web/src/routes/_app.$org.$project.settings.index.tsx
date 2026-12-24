import { createFileRoute, redirect } from "@tanstack/react-router";
import { lazy, type ReactNode, Suspense, useState } from "react";
import {
  queries,
  useProjectOverview,
  useSeesPlatform,
  useSession,
} from "../data/queries";
import type { Environment, EnvironmentView, EnvRef } from "../data/types";
import { ComposeRow } from "../features/compose/ComposeRow";
import { composeQueries } from "../features/compose/data";
import { canCreateEnvironment } from "../features/create/access";
import { logDrainQueries } from "../features/logdrains/data";
import { LogDrains } from "../features/logdrains/LogDrains";
import { DeleteEnvironment } from "../features/overview/DeleteEnvironment";
import { SleepRow } from "../features/overview/EnvironmentSleep";
import { defaultEnvironment } from "../features/overview/load";
import { Placements } from "../features/overview/Placements";
import {
  ArchiveProject,
  Export,
  ProjectName,
} from "../features/overview/ProjectSettings";
import {
  environmentScoped,
  projectScoped,
} from "../features/overview/sections";
import { ClosePreview } from "../features/previews/PreviewParts";
import { VariablesEditor } from "../features/variables/VariablesEditor";
import { Act, Button, Page } from "../ui/kit";
import { SettingRow, SettingsSection } from "../ui/sections";

/** The sections only some environments' settings hold, by #hash. */
const holds: Record<string, (e: Environment) => boolean> = {
  sleep: (e) => e.kind === "non_production",
  close: (e) => !!e.preview,
};

const MovePanel = lazy(() => import("../features/move/MovePanel"));
const ApplyFile = lazy(() => import("../features/apply/ApplyFile"));
const SaveTemplate = lazy(() => import("../features/templates/SaveTemplate"));

// The settings the column beside them picks: with ?env=, that
// environment's (shared variables, server, sleep, compose, log drains,
// deleting it or closing its preview); without, the project's own (name, where new
// environments go, its config file, archiving it). A link to a section
// on the wrong side (#archive with an environment, #log-drains without)
// lands on the side that holds it, and on an environment that holds it.
export const Route = createFileRoute("/_app/$org/$project/settings/")({
  beforeLoad: async ({
    context: { queryClient },
    params,
    location,
    search,
  }) => {
    const hash = location.hash;
    if (search.env && projectScoped.has(hash)) {
      throw redirect({
        to: "/$org/$project/settings",
        params,
        hash,
        replace: true,
      });
    }
    if (!search.env && environmentScoped.has(hash)) {
      const overview = await queryClient.ensureQueryData(
        queries.overview(params.project),
      );
      const env =
        overview.environments.find((e) => holds[hash]?.(e.environment))
          ?.environment.name ?? defaultEnvironment(overview);
      if (env) {
        throw redirect({
          to: "/$org/$project/settings",
          params,
          search: { env },
          hash,
          replace: true,
        });
      }
    }
  },
  loaderDeps: ({ search }) => ({ env: search.env }),
  loader: async ({ context: { queryClient }, params, deps }) => {
    const [overview, session] = await Promise.all([
      queryClient.ensureQueryData(queries.overview(params.project)),
      queryClient.ensureQueryData(queries.session()),
    ]);
    const known = overview.environments.some(
      (e) => e.environment.name === deps.env,
    );
    if (!deps.env || !known) {
      if (session?.platform) {
        queryClient.prefetchQuery(queries.placements(params.project));
      }
      return;
    }
    const env = { project: params.project, environment: deps.env };
    queryClient.prefetchQuery(logDrainQueries.list(env));
    queryClient.prefetchQuery(composeQueries.source(env));
    await Promise.all([
      queryClient.ensureQueryData(queries.variables(env, null)),
      queryClient.ensureQueryData(queries.changes(env)),
    ]);
  },
  component: Settings,
});

function Settings() {
  const { project } = Route.useParams();
  const { env } = Route.useSearch();
  const overview = useProjectOverview(project);
  const view = overview.environments.find((e) => e.environment.name === env);
  return (
    <Page measure="max-w-[1000px]" gap="gap-8">
      {view ? (
        <EnvironmentSettings view={view} />
      ) : (
        <ProjectOwnSettings project={project} />
      )}
    </Page>
  );
}

function Scope({ name, what }: { name: string; what: ReactNode }) {
  return (
    <h2 className="flex flex-wrap items-baseline gap-x-3 text-xl font-semibold">
      <span className="font-mono">{name}</span>
      <span className="text-sm font-normal text-mut">{what}</span>
    </h2>
  );
}

function ProjectOwnSettings({ project }: { project: string }) {
  const overview = useProjectOverview(project);
  const session = useSession();
  const [applying, setApplying] = useState(false);
  const [saving, setSaving] = useState(false);
  const canApply =
    !!session &&
    session.scope !== "read" &&
    (!session.project || session.project === project);
  return (
    <>
      <Scope name={project} what="every environment" />
      <SettingsSection id="project" title="General">
        <SettingRow id="general" label="Name">
          <ProjectName project={overview.project} />
        </SettingRow>
        {session?.platform && (
          <SettingRow id="placement" label="New environments">
            <Suspense fallback={null}>
              <Placements project={project} />
            </Suspense>
          </SettingRow>
        )}
        <SettingRow id="config" label="Config file">
          <Export
            project={project}
            onApply={canApply ? () => setApplying(true) : undefined}
            onSaveTemplate={
              session?.scope === "admin" ? () => setSaving(true) : undefined
            }
          />
        </SettingRow>
      </SettingsSection>
      <SettingsSection
        id="archive"
        title={<span className="text-fail">Archive {project}</span>}
      >
        <ArchiveProject project={project} />
      </SettingsSection>
      {saving && (
        <Suspense fallback={null}>
          <SaveTemplate project={project} onClose={() => setSaving(false)} />
        </Suspense>
      )}
      {applying && (
        <Suspense fallback={null}>
          <ApplyFile project={project} onClose={() => setApplying(false)} />
        </Suspense>
      )}
    </>
  );
}

function EnvironmentSettings({ view }: { view: EnvironmentView }) {
  const overview = useProjectOverview(view.environment.project);
  const session = useSession();
  const { project, name } = view.environment;
  const env = { project, environment: name };
  const envKey = `${project}/${name}`;
  const canChange =
    !!session &&
    session.scope !== "read" &&
    (!session.project || session.project === project) &&
    (!session.environment || session.environment === name);
  return (
    <>
      <Scope name={name} what={`every service in ${name}`} />
      <SettingsSection id="variables" title="Shared variables">
        <VariablesEditor key={envKey} env={env} service={null} />
      </SettingsSection>
      <SettingsSection id="runs" title="Where it runs">
        <SettingRow id="server" label="Server">
          <EnvironmentServer environment={view.environment} />
        </SettingRow>
        {view.environment.kind === "non_production" && (
          <SettingRow id="sleep" label="Sleep">
            <SleepRow view={view} />
          </SettingRow>
        )}
        {!view.environment.preview && (
          <SettingRow id="compose" label="Compose">
            <Suspense fallback={null}>
              <ComposeRow key={envKey} env={env} canChange={canChange} />
            </Suspense>
          </SettingRow>
        )}
        <SettingRow id="log-drains" label="Log drains">
          <Suspense fallback={null}>
            <LogDrains key={envKey} env={env} />
          </Suspense>
        </SettingRow>
      </SettingsSection>
      {view.environment.preview
        ? canCreateEnvironment(session, project) && (
            <SettingsSection
              id="close"
              title={<span className="text-fail">Close {name}</span>}
            >
              <ClosePreviewRow env={env} />
            </SettingsSection>
          )
        : null}
      {!view.environment.preview && (
        <SettingsSection
          id="delete"
          title={<span className="text-fail">Delete {name}</span>}
        >
          <DeleteEnvironment
            environment={view.environment}
            only={
              overview.environments.filter((x) => !x.environment.preview)
                .length <= 1
            }
          />
        </SettingsSection>
      )}
    </>
  );
}

function ClosePreviewRow({ env }: { env: EnvRef }) {
  const [confirming, setConfirming] = useState(false);
  return (
    <div className="flex flex-col gap-2.5">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <span className="min-w-0 flex-1 text-mut">
          removes its services and volumes; the pull request's next push opens a
          new one
        </span>
        <Button danger onClick={() => setConfirming(true)}>
          Close preview
        </Button>
      </div>
      {confirming && (
        <ClosePreview env={env} onDone={() => setConfirming(false)} />
      )}
    </div>
  );
}

function EnvironmentServer({ environment: e }: { environment: Environment }) {
  const operator = useSeesPlatform();
  const [moving, setMoving] = useState(false);
  return (
    <div className="flex flex-col gap-2.5">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
        <span className="min-w-0 flex-1">
          {e.server ? (
            <span className="font-mono">{e.server}</span>
          ) : (
            <span className="text-mut">not placed yet</span>
          )}
          {e.moving && <span className="ml-2 text-xs text-prog">moving</span>}
        </span>
        {operator && (
          <Act
            small
            cli={`dock environment move ${e.name} --to <server> -p ${e.project}`}
            aria-expanded={moving}
            onClick={() => setMoving(!moving)}
          >
            {moving ? "Hide" : "Move"}
          </Act>
        )}
      </div>
      {moving && (
        <Suspense fallback={null}>
          <MovePanel
            env={{ project: e.project, environment: e.name }}
            server={e.server ?? ""}
            kind={e.kind}
            preview={!!e.preview}
            operator={operator}
          />
        </Suspense>
      )}
    </div>
  );
}
