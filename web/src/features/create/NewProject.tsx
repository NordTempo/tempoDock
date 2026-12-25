import { useNavigate } from "@tanstack/react-router";
import { lazy, Suspense, useState } from "react";
import { useOrg } from "../../shell/location";
import { Dialog } from "../../ui/Dialog";
import { FromTemplate } from "../templates/FromTemplate";
import { EnvironmentTicks, useOrgEnvironments } from "./environments";
import {
  autofocus,
  Choice,
  Field,
  Fields,
  Footer,
  Group,
  input,
  invalid,
  toName,
  useValidation,
} from "./form";
import { useCreateProject } from "./mutations";
import { useProjectNameProblem } from "./projectName";

const ComposeImport = lazy(() => import("../apply/ComposeImport"));

const starts = [
  ["empty", "Empty"],
  ["template", "Template"],
  ["compose", "Compose file"],
] as const;

/**
 * New project, in its own dialog: `dock project create` with a name and
 * the organization's environments it starts with, `dock template use
 * --new-project` in the first of them, or `dock import compose` from a
 * docker-compose.yml into it. Opens the new project (a template: its
 * main service).
 */
export function NewProject({ onClose }: { onClose: () => void }) {
  const org = useOrg();
  const create = useCreateProject();
  const navigate = useNavigate();
  const [name, setName] = useState("");
  const [envs, setEnvs] = useState(["production"]);
  const [start, setStart] = useState<(typeof starts)[number][0]>("empty");
  const v = useValidation();
  const problem = useProjectNameProblem(name, create.data?.id);
  const nameError = problem ?? v.required(!name, "Enter a name, like my-app.");
  const cli = `dock project create ${name || "<name>"}${envs.join() === "production" ? "" : envs.map((e) => ` --environment ${e}`).join("")}`;
  const createOnce = async () => {
    if (create.data) return;
    await create.mutateAsync({ name, environments: envs });
  };
  const target = envs[0] ?? "production";
  const generates =
    useOrgEnvironments().find((e) => e.name === target)?.generates_domains ??
    true;
  const fields = (creating: boolean) => {
    const error = creating ? undefined : nameError;
    return (
      <Fields>
        <Field label="Name" error={error}>
          <input
            ref={autofocus}
            value={name}
            disabled={creating || !!create.data}
            onChange={(e) => setName(toName(e.target.value))}
            placeholder="my-app"
            spellCheck={false}
            autoComplete="off"
            aria-invalid={!!error}
            className={`${input} ${invalid(error)}`}
          />
        </Field>
        <EnvironmentTicks
          value={envs}
          disabled={creating || !!create.data}
          onChange={setEnvs}
        />
        <fieldset disabled={creating} className="contents">
          <Group label="Start">
            <Choice
              label="Start"
              name="project-start"
              value={start}
              options={starts}
              onChange={setStart}
            />
          </Group>
        </fieldset>
      </Fields>
    );
  };
  if (start === "template") {
    return (
      <Dialog
        title="New project"
        onClose={onClose}
        className="m-auto max-w-[900px]"
      >
        <FromTemplate
          env={{ project: name, environment: target }}
          taken={[]}
          head={fields}
          missing={(!name || !!problem) && "a project name"}
          newProject={{ environments: envs }}
          generates={generates}
          onClose={onClose}
        />
      </Dialog>
    );
  }
  return (
    <Dialog title="New project" onClose={onClose} wide={start === "compose"}>
      <form
        ref={v.form}
        aria-label="New project"
        onSubmit={(e) => {
          e.preventDefault();
          if (start !== "empty") return;
          if (!v.check(!!name && !problem)) return;
          const open = async () => {
            await navigate({
              to: "/$org/$project",
              params: { org, project: name },
            });
            onClose();
          };
          if (create.data) void open();
          else create.mutate({ name, environments: envs }, { onSuccess: open });
        }}
      >
        {fields(create.isPending)}
        {start === "empty" ? (
          <Footer
            submit={create.isPending ? "Creating…" : "Create project"}
            pending={create.isPending}
            problem={v.problem([!name && "a name"], !!problem)}
            error={create.error}
            cli={[cli]}
            onClose={onClose}
          />
        ) : (
          <Suspense fallback={null}>
            <ComposeImport
              project={name}
              environment={target}
              before={envs.length > 1 ? createOnce : undefined}
              beforeCli={envs.length > 1 ? cli : undefined}
              ready={!!name && !problem}
              onClose={onClose}
            />
          </Suspense>
        )}
      </form>
    </Dialog>
  );
}
