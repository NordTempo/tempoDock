import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { useAction } from "../../data/action";
import { useServersIfOperator } from "../../data/queries";
import { useOrg } from "../../shell/location";
import { useOrgEnvironments } from "../create/environments";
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
} from "../create/form";
import { useProjectNameProblem } from "../create/projectName";
import { useCreateDatabase } from "./connections";
import { useDatabases } from "./data";
import type { CreateDatabase } from "./list";

const types = [
  ["postgres", "Postgres"],
  ["pgvector", "pgvector"],
  ["mysql", "MySQL"],
  ["mariadb", "MariaDB"],
] as const satisfies readonly (readonly [
  NonNullable<CreateDatabase["template"]>,
  string,
])[];

/**
 * `dock db create`: a database several projects can use. The name of one
 * that exists adds one to it for another environment. Opens its page.
 */
export function AddDatabase({
  environment: initial = "production",
  onClose,
}: {
  environment?: string;
  onClose: () => void;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const create = useCreateDatabase();
  const databases = useDatabases();
  const servers = useServersIfOperator().filter((s) => s.status !== "revoked");
  const v = useValidation();
  const [name, setName] = useState("");
  const [template, setTemplate] =
    useState<(typeof types)[number][0]>("postgres");
  const environments = useOrgEnvironments().map((e) => e.name);
  const [picked, setPicked] = useState(initial);
  const environment =
    environments.find((e) => e === picked) ?? environments[0] ?? "production";
  const [server, setServer] = useState("");

  const exists = databases.some(
    (d) => d.shared && d.project === name && d.environment === environment,
  );
  const nameError =
    useProjectNameProblem(name) ??
    (exists
      ? `${name} already has a database for ${environment}.`
      : v.required(!name, "Enter a name, like main."));
  const flags = [
    template === "postgres" ? "" : ` --type ${template}`,
    environment === "production" ? "" : ` -e ${environment}`,
    server && ` --server ${server}`,
  ]
    .filter(Boolean)
    .join("");

  const adding = useAction(
    async () => {
      await create.mutateAsync({
        name,
        template,
        environment,
        ...(server && { server }),
      });
      await navigate({
        to: "/$org/$project/$environment/$service",
        params: { org, project: name, environment, service: name },
      });
      onClose();
    },
    () => [],
  );

  return (
    <form
      ref={v.form}
      aria-label="Add database"
      onSubmit={(e) => {
        e.preventDefault();
        if (v.check(!!name && !nameError)) adding.mutate();
      }}
    >
      <Fields>
        <Field label="Name" error={nameError}>
          <input
            ref={autofocus}
            value={name}
            onChange={(e) => setName(toName(e.target.value))}
            placeholder="main"
            spellCheck={false}
            autoComplete="off"
            aria-invalid={!!nameError}
            className={`${input} ${invalid(nameError)}`}
          />
        </Field>
        <Group label="Type">
          <Choice
            label="Type"
            name="type"
            value={template}
            options={types}
            onChange={setTemplate}
          />
        </Group>
        <Field
          label="Environment"
          note="Projects connect from their environment of this name."
        >
          <select
            value={environment}
            onChange={(e) => setPicked(e.target.value)}
            className="field py-[5px] font-mono"
          >
            {environments.map((e) => (
              <option key={e}>{e}</option>
            ))}
          </select>
        </Field>
        {servers.length > 1 && (
          <Field
            label="Server"
            note="Only projects on the same server can connect."
          >
            <select
              value={server}
              onChange={(e) => setServer(e.target.value)}
              className="h-[31px]"
            >
              <option value="">Chosen by Dock</option>
              {servers.map((s) => (
                <option key={s.name} value={s.name}>
                  {s.name}
                </option>
              ))}
            </select>
          </Field>
        )}
      </Fields>
      <Footer
        submit="Add database"
        pending={adding.isPending}
        problem={v.problem([!name && "a name"], !!nameError)}
        error={adding.error}
        cli={[`dock db create ${name || "<name>"}${flags}`]}
        onClose={onClose}
      />
    </form>
  );
}
