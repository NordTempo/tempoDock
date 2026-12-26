import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api, body } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/mutations";
import {
  keys,
  queries,
  servicePath,
  useEnvironment,
  useProjects,
} from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { Dialog } from "../../ui/Dialog";
import { ErrorText } from "../../ui/kit";
import {
  autofocus,
  Field,
  Fields,
  Footer,
  input,
  invalid,
  nameProblem,
  useValidation,
} from "../create/form";
import { openCreate } from "../create/open";

type Plan = components["schemas"]["RenameServiceResult"];

const rename = (
  ref: ServiceRef,
  input: components["schemas"]["RenameServiceRequest"],
) =>
  body(
    api.POST(
      "/api/v1/projects/{project}/environments/{environment}/services/{service}/rename",
      { params: { path: servicePath(ref) }, body: input },
    ),
  );

/**
 * Renames a service: the new name, and what that does to the environment
 * from a dry run. With another project picked, it opens the move there. The
 * service's layout follows it to its new address.
 */
export default function RenameService({
  serviceRef: ref,
  onClose,
}: {
  serviceRef: ServiceRef;
  onClose: () => void;
}) {
  const { services } = useEnvironment(ref);
  const id = services.find((s) => s.service.name === ref.service)?.service.id;
  const projects = useProjects().filter((p) => p.kind === "project");
  const [name, setName] = useState(ref.service);
  const plan = useQuery({
    queryKey: [...keys.service(ref), "rename-plan"],
    queryFn: () => rename(ref, { name: ref.service, dry_run: true }),
    retry: false,
    staleTime: 0,
    gcTime: 0,
  });
  const run = useAction(
    (name: string) => rename(ref, { name, id }),
    () => [queries.overview(ref.project).queryKey, ["audit"]],
    (name) => `Renamed ${ref.service} to ${name}`,
  );
  const v = useValidation();
  const same = name === ref.service;
  const problem = nameProblem(
    "service",
    name,
    services.map((s) => s.service.name).filter((n) => n !== ref.service),
  );
  const nameError =
    problem ??
    v.required(!name, "Enter the new name.") ??
    v.required(same, "Type a name different from the current one.");
  return (
    <Dialog title={`Rename or move ${ref.service}`} onClose={onClose}>
      <form
        ref={v.form}
        aria-label={`Rename ${ref.service}`}
        onSubmit={(event) => {
          event.preventDefault();
          if (run.isPending || !v.check(!!name && !problem && !same)) return;
          run.mutate(name);
        }}
      >
        <Fields>
          <Field label="Project">
            <select
              value={ref.project}
              onChange={(event) => {
                onClose();
                openCreate({
                  kind: "move",
                  env: ref,
                  services: [ref.service],
                  to: event.target.value,
                  names: same || !name ? {} : { [ref.service]: name },
                });
              }}
              disabled={run.isPending}
              className="field py-[5px]"
            >
              {projects.map((p) => (
                <option key={p.id}>{p.name}</option>
              ))}
            </select>
          </Field>
          <Field label="Name" error={nameError}>
            <input
              ref={autofocus}
              value={name}
              onChange={(event) => setName(event.target.value)}
              spellCheck={false}
              autoComplete="off"
              aria-invalid={!!nameError}
              className={`${input} ${invalid(nameError)}`}
              disabled={run.isPending}
            />
          </Field>
        </Fields>
        <div className="mt-3 min-h-20">
          {plan.data ? (
            <Effects plan={plan.data} to={name || "<name>"} />
          ) : plan.error ? (
            <ErrorText error={plan.error} />
          ) : (
            <p className="text-mut">Finding what uses {ref.service}.</p>
          )}
        </div>
        <Footer
          submit={run.isPending ? "Renaming" : "Rename"}
          pending={run.isPending}
          disabled={!plan.isSuccess}
          reason={plan.error ? "It can't be renamed now." : ""}
          problem={v.problem([!name && "a name"], !!problem || same)}
          error={run.error}
          cli={[
            `dock service rename ${ref.service} ${name || "<name>"} -e ${ref.environment}`,
          ]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}

const mono = (text: string) => <span className="font-mono">{text}</span>;

/** What a rename does besides the name, a line each. */
function Effects({ plan, to }: { plan: Plan; to: string }) {
  const redeploys = plan.redeploys ?? [];
  const byHand = plan.by_hand ?? [];
  const alsoIn = plan.also_in ?? [];
  return (
    <ul className="flex flex-col gap-2">
      {plan.stops && (
        <li>
          <b>{plan.from} stops for a few seconds</b>. Its data stays.
        </li>
      )}
      {redeploys.length > 0 && (
        <li>
          {redeploys.join(", ")} {redeploys.length > 1 ? "are" : "is"} deployed
          again with the new address.
        </li>
      )}
      {byHand.length > 0 && (
        <li>
          {warn} {mono(byHand.join(", "))} {byHand.length > 1 ? "have" : "has"}{" "}
          {plan.from} typed in and {byHand.length > 1 ? "aren't" : "isn't"}{" "}
          changed. {to} answers to both names until nothing uses {plan.from}.
        </li>
      )}
      {plan.compose_file && (
        <li>
          {warn} Rename it in {mono(plan.compose_file)} too, or its next sync
          makes a new {plan.from}.
        </li>
      )}
      {alsoIn.length > 0 && (
        <li>
          {alsoIn.join(", ")} {alsoIn.length > 1 ? "have" : "has"} a {plan.from}{" "}
          too. Promoting between environments goes by name.
        </li>
      )}
    </ul>
  );
}

const warn = <span className="text-warn-text">▲</span>;
