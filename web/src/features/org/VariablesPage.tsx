import { useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import type { components } from "../../api/schema";
import { useIsAdmin, useRevealedQuery } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { Dialog } from "../../ui/Dialog";
import { ago, plural } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  ErrorText,
  Long,
  MoreItem,
  MoreMenu,
  Page,
  Panel,
} from "../../ui/kit";
import { Field, Fields, Footer, invalid, useValidation } from "../create/form";
import {
  orgQueries,
  useDeleteOrgVariable,
  useRedeployOrgVariable,
  useSetOrgVariable,
} from "./data";
import { OrgSettingsBar } from "./SettingsBar";

type Use = components["schemas"]["VariableUse"];

// biome-ignore lint/suspicious/noTemplateCurlyInString: the reference syntax, shown as is
const orgRef = "${{org.KEY}}";
type Rollout = components["schemas"]["OrgVariableRollout"];

const useName = (u: Use) =>
  `${u.project}/${u.environment}${u.service ? `/${u.service}` : " (shared)"}`;

/**
 * The organization's variables (`dock org env`): shared by every project,
 * used where a variable's value says ${{org.KEY}}, never added by
 * themselves. Admins set and reveal them; everyone sees where each is used.
 */
export function VariablesPage() {
  const admin = useIsAdmin();
  const [reveal, setReveal] = useState(false);
  const masked = useSuspenseQuery(orgQueries.variables(false)).data;
  // Values load beside the masked list, so a step-up (ADR 0057) or its
  const values = useRevealedQuery(orgQueries.variables(true), reveal && admin);
  const vars = (reveal && values.data) || masked;
  const [changed, setChanged] = useState<string>();
  const changedVar = vars.find((v) => v.key === changed);
  const [adding, setAdding] = useState(false);
  useShortcuts(
    admin
      ? [{ key: "n", label: "add variable", run: () => setAdding(true) }]
      : [],
  );
  return (
    <>
      <OrgSettingsBar
        actions={
          admin && (
            <>
              <Act
                cli="dock org env list --reveal"
                onClick={() => setReveal(!reveal)}
              >
                {reveal ? "Hide values" : "Reveal values"}
              </Act>
              <Button primary onClick={() => setAdding(true)}>
                Add variable <kbd>N</kbd>
              </Button>
            </>
          )
        }
      />
      <Page>
        {changedVar?.used_by && changedVar.used_by.length > 0 && (
          <Changed
            name={changedVar.key}
            uses={changedVar.used_by}
            onDone={() => setChanged(undefined)}
          />
        )}
        {admin && adding && (
          <VariableDialog
            taken={vars.map((v) => v.key)}
            onSaved={(key) => {
              setAdding(false);
              setChanged(key);
            }}
            onClose={() => setAdding(false)}
          />
        )}
        {reveal && <ErrorText error={values.error} />}
        {vars.length === 0 ? (
          <p className="text-mut">
            No organization variables yet. Every project can use them as{" "}
            <span className="font-mono text-fg">{orgRef}</span>
            {admin ? "." : "."}
          </p>
        ) : (
          <Panel className="@container">
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th className="@max-[760px]:hidden">Value</th>
                  <th className="@max-[760px]:hidden">Used by</th>
                  <th className="@max-[760px]:hidden">Updated</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {vars.map((v) => (
                  <VariableRow
                    key={v.key}
                    name={v.key}
                    value={v.value}
                    uses={v.used_by ?? []}
                    updated={v.updated_at}
                    admin={admin}
                    onChanged={() => setChanged(v.key)}
                  />
                ))}
              </tbody>
            </table>
          </Panel>
        )}
        {vars.length > 0 && (
          <p className="text-mut">
            Every project can use these as{" "}
            <span className="font-mono text-fg">{orgRef}</span>.
          </p>
        )}
      </Page>
    </>
  );
}

function Changed({
  name,
  uses,
  onDone,
}: {
  name: string;
  uses: Use[];
  onDone: () => void;
}) {
  const redeploy = useRedeployOrgVariable();
  const [result, setResult] = useState<Rollout>();
  return (
    <section
      aria-label={`${name} changed`}
      className="flex flex-col gap-2 rounded-panel border border-warn-edge bg-stage-bg px-3.5 py-3"
    >
      <p>
        <b className="font-semibold text-warn-text">{name} changed.</b>{" "}
        <span className="text-mut">
          {uses.length === 1
            ? "1 variable uses"
            : `${uses.length} variables use`}{" "}
          it; services get it on their next release.
        </span>
      </p>
      <p className="font-mono text-2xs text-faint">
        {uses.map(useName).join(" · ")}
      </p>
      {result ? (
        <p className="text-xs">
          {(result.started ?? []).map((r) => (
            <span key={`${r.project}/${r.environment}/${r.service}`}>
              <span className="text-ok">✓</span> {r.project}/{r.environment}/
              {r.service} release {r.number}{" "}
            </span>
          ))}
          {(result.skipped ?? []).map((r) => (
            <span
              key={`${r.project}/${r.environment}/${r.service}`}
              className="text-mut"
            >
              · {r.project}/{r.environment}/{r.service}: {r.reason}{" "}
            </span>
          ))}
        </p>
      ) : null}
      <div className="flex flex-wrap items-center gap-2">
        {!result && (
          <Act
            small
            primary
            cli={`dock org env redeploy ${name}`}
            disabled={redeploy.isPending}
            onClick={() => redeploy.mutate(name, { onSuccess: setResult })}
          >
            Redeploy now
          </Act>
        )}
        <Button small onClick={onDone}>
          {result ? "Done" : "Later"}
        </Button>
        <ErrorText error={redeploy.error} />
      </div>
    </section>
  );
}

function VariableRow({
  name,
  value,
  uses,
  updated,
  admin,
  onChanged,
}: {
  name: string;
  value?: string;
  uses: Use[];
  updated: string;
  admin: boolean;
  onChanged: () => void;
}) {
  const remove = useDeleteOrgVariable();
  const [asking, setAsking] = useState(false);
  const [editing, setEditing] = useState(false);
  const use =
    uses.length === 1 && uses[0]
      ? useName(uses[0])
      : plural(uses.length, "variable");
  return (
    <tr>
      <td className="py-2 font-mono @max-[760px]:w-full @max-[760px]:wrap-anywhere @max-[760px]:whitespace-normal">
        <Long className="@max-[760px]:w-auto @max-[760px]:max-w-none max-w-[clamp(160px,34cqw,420px)]">
          {name}
        </Long>
        <span className="block font-sans text-2xs text-mut @min-[760px]:hidden">
          {uses.length === 0 ? "not used" : `used by ${use}`} · updated{" "}
          {ago(updated)}
          {value !== undefined && (
            <span className="block font-mono">{value}</span>
          )}
        </span>
      </td>
      <td className="max-w-[clamp(120px,45cqw,420px)] py-2 @max-[760px]:hidden">
        <span
          className="block truncate font-mono text-faint"
          title={value || undefined}
        >
          {value ?? "••••••••"}
        </span>
      </td>
      <td
        className="py-2 @max-[760px]:hidden"
        title={uses.map(useName).join("\n") || undefined}
      >
        {uses.length === 0 ? (
          <span className="text-faint">not used</span>
        ) : (
          <span className="text-sec">{use}</span>
        )}
      </td>
      <td className="py-2 text-faint @max-[760px]:hidden">{ago(updated)}</td>
      <td className="py-1.5 text-right @min-[760px]:w-full">
        {admin && (
          <span className="inline-flex items-center gap-2">
            <Button small onClick={() => setEditing(true)}>
              Edit
            </Button>
            <MoreMenu label={`More for ${name}`}>
              {(close) => (
                <MoreItem
                  close={close}
                  danger
                  cli={`dock org env unset ${name}`}
                  disabled={uses.length > 0}
                  onClick={() => setAsking(true)}
                >
                  {uses.length > 0 ? "Remove (stop using it first)" : "Remove…"}
                </MoreItem>
              )}
            </MoreMenu>
          </span>
        )}
        {editing && (
          <VariableDialog
            name={name}
            value={value}
            onSaved={() => {
              setEditing(false);
              onChanged();
            }}
            onClose={() => setEditing(false)}
          />
        )}
        {asking && (
          <Confirm
            danger
            action={`Remove ${name}`}
            cli={`dock org env unset ${name}`}
            pending={remove.isPending}
            error={remove.error}
            onConfirm={() =>
              remove.mutate(name, { onSuccess: () => setAsking(false) })
            }
            onCancel={() => setAsking(false)}
          >
            Its value is gone for good. Nothing uses it now.
          </Confirm>
        )}
      </td>
    </tr>
  );
}

function VariableDialog({
  name: existing,
  value: current,
  taken = [],
  onSaved,
  onClose,
}: {
  /** The variable to change; without it, a new one. */
  name?: string;
  /** Its value, when revealed. */
  value?: string;
  /** The names a new one can't have. */
  taken?: string[];
  onSaved: (name: string) => void;
  onClose: () => void;
}) {
  const set = useSetOrgVariable();
  const [name, setName] = useState(existing ?? "");
  const [shown] = useState(current);
  const [value, setValue] = useState(shown ?? "");
  const v = useValidation();
  const exists = taken.includes(name);
  const nameError =
    v.required(!name, "Enter a name, like API_KEY.") ||
    v.required(exists, `${name} exists already. Edit it in the list.`);
  const blanksHidden = !!existing && shown === undefined && value === "";
  const valueError = v.required(
    blanksHidden,
    "Enter the new value. The current one is hidden.",
  );
  return (
    <Dialog
      title={existing ? `Change ${existing}` : "Add variable"}
      onClose={onClose}
    >
      <form
        ref={v.form}
        className="flex flex-col"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(!!name && !exists && !blanksHidden)) return;
          set.mutate(
            { key: name, value },
            { onSuccess: (r) => onSaved(r.key) },
          );
        }}
      >
        <Fields>
          {!existing && (
            <Field label="Name" error={nameError}>
              <input
                placeholder="API_KEY"
                value={name}
                onChange={(e) => setName(e.target.value.toUpperCase())}
                spellCheck={false}
                autoComplete="off"
                aria-invalid={!!nameError}
                className={`field w-full font-mono ${nameError ? "border-fail" : ""}`}
              />
            </Field>
          )}
          <Field label={existing ? "New value" : "Value"} error={valueError}>
            <textarea
              rows={3}
              value={value}
              onChange={(e) => setValue(e.target.value)}
              onKeyDown={(e) => {
                if (e.key !== "Enter" || e.shiftKey) return;
                e.preventDefault();
                e.currentTarget.form?.requestSubmit();
              }}
              spellCheck={false}
              autoComplete="off"
              aria-invalid={!!valueError}
              className={`field w-full font-mono ${invalid(valueError)}`}
            />
          </Field>
        </Fields>
        <Footer
          submit={existing ? "Save" : "Add variable"}
          pending={set.isPending}
          error={set.error}
          cli={[`dock org env set ${name || "NAME"}=…`]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
