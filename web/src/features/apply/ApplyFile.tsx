import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useProjectOverview, useSession } from "../../data/queries";
import { useOrg } from "../../shell/location";
import { Dialog } from "../../ui/Dialog";
import { plural } from "../../ui/format";
import { Button, Check, DialogFoot, ErrorText } from "../../ui/kit";
import { Field, Fields, input } from "../create/form";
import { usePlanFile, useStageFile } from "./data";
import { Plan } from "./PlanView";

/**
 * Apply file: `dock apply FILE` from the project overview (ADR 0049).
 * Paste or load a project file, see its plan, and stage it; each
 * environment's staged changes are then reviewed and applied there.
 * Loaded on first open.
 */
export default function ApplyFile({
  project,
  onClose,
}: {
  project: string;
  onClose: () => void;
}) {
  const org = useOrg();
  const session = useSession();
  const { environments } = useProjectOverview(project);
  const [file, setFile] = useState("");
  const [name, setName] = useState(`${project}.dock.toml`);
  const [environment, setEnvironment] = useState(session?.environment ?? "");
  const [prune, setPrune] = useState(false);
  const plan = usePlanFile();
  const stage = useStageFile();
  const busy = plan.isPending || stage.isPending;
  const request = {
    project,
    file,
    prune,
    ...(environment.trim() && { environment: environment.trim() }),
  };
  const flags = `${prune ? " --prune" : ""}${request.environment ? ` -e ${request.environment}` : ""}`;
  const cli = `dock apply ${name} -p ${project}`;

  const edit =
    <T,>(set: (value: T) => void) =>
    (value: T) => {
      set(value);
      plan.reset();
      stage.reset();
    };

  const staged = stage.data;
  const shown = staged?.plan ?? plan.data;
  const connects = (shown?.changes ?? []).some(
    (c) => c.kind === "shared_database",
  );

  return (
    <Dialog title={`Apply a project file to ${project}`} onClose={onClose} wide>
      <div className="flex flex-col gap-3.5">
        <Fields>
          <Field
            label="File"
            note={
              <label className="btn sm focus-within:ring-1 focus-within:ring-info">
                Load a file
                <input
                  type="file"
                  accept=".toml,.json,application/json,application/toml,text/plain"
                  className="sr-only"
                  onChange={async (e) => {
                    const picked = e.target.files?.[0];
                    if (!picked) return;
                    setName(picked.name);
                    edit(setFile)(await picked.text());
                  }}
                />
              </label>
            }
          >
            <textarea
              value={file}
              onChange={(e) => edit(setFile)(e.target.value)}
              placeholder={`version = 1\nproject = "${project}"\n\n[[environments]]\n  name = "production"`}
              rows={8}
              spellCheck={false}
              className="field w-full resize-y font-mono text-xs"
            />
          </Field>
          <Field label="Environment">
            <input
              value={environment}
              onChange={(e) => edit(setEnvironment)(e.target.value)}
              list="apply-file-environments"
              placeholder="every one in the file"
              spellCheck={false}
              autoComplete="off"
              disabled={!!session?.environment}
              className={input}
            />
          </Field>
          <datalist id="apply-file-environments">
            {environments.map((e) => (
              <option key={e.environment.id} value={e.environment.name} />
            ))}
          </datalist>
          <span />
          <Check
            label="Remove what the file doesn't mention"
            checked={prune}
            onChange={edit(setPrune)}
          />
        </Fields>
        {staged && (
          <div className="flex flex-col gap-1 text-xs">
            {(staged.staged ?? []).map((p) => (
              <p key={p.environment} className="flex flex-wrap gap-x-3">
                <span className="w-[14ch] font-mono">{p.environment}</span>
                {p.count > 0 ? (
                  <>
                    <span className="text-warn">
                      {plural(p.count, "change")} waiting to apply
                    </span>
                    <Link
                      to="/$org/$project/settings/variables/$environment"
                      params={{ org, project, environment: p.environment }}
                      className="lnk"
                      onClick={onClose}
                    >
                      Review and apply
                    </Link>
                  </>
                ) : (
                  <span className="text-mut">nothing waiting</span>
                )}
              </p>
            ))}
            <p className="text-mut">
              {connects
                ? "Shared databases are connected. Nothing else goes live until an environment's changes are applied."
                : "Nothing goes live until an environment's changes are applied."}
            </p>
          </div>
        )}
        {shown && <Plan plan={shown} staged={!!staged} />}
        <ErrorText error={plan.error ?? stage.error} />
        <DialogFoot
          className="sticky bottom-0 bg-panel"
          cli={plan.data ? `${cli}${flags}` : `${cli} --plan${flags}`}
          note={
            plan.data &&
            !staged && (
              <span className="text-mut">
                {connects
                  ? "Shared databases connect when you stage. The rest goes live when you apply it."
                  : "Staged changes go live when you apply them."}
              </span>
            )
          }
        >
          <Button onClick={onClose}>{staged ? "Done" : "Cancel"}</Button>
          {plan.data ? (
            !staged && (
              <Button
                primary
                disabled={busy || (plan.data.changes ?? []).length === 0}
                onClick={() => stage.mutate(request)}
              >
                Stage {plural((plan.data.changes ?? []).length, "change")}
              </Button>
            )
          ) : (
            <Button
              primary
              disabled={!file.trim() || busy}
              onClick={() => plan.mutate(request)}
            >
              Preview
            </Button>
          )}
        </DialogFoot>
      </div>
    </Dialog>
  );
}
