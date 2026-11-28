import { useNavigate } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { useKeydown } from "../../shell/keys";
import { Button, Check, Confirm, ErrorText } from "../../ui/kit";
import { SettingRow } from "../../ui/sections";
import { OpenValue } from "../settings/OpenValue";
import {
  type Builder,
  type BuilderPatch,
  type BuilderScope,
  kindsOf,
  mb,
  onlyOf,
  tightPerBuild,
  useRemoveBuilder,
  useUpdateBuilder,
} from "./data";

/**
 * A builder's settings (mock A3, with B's memory-per-build bar): caps,
 * parallel builds, timeout, what it builds and scans, and removing it.
 * Each row's value opens its form; Save sends one patch. New caps take
 * effect when nothing builds there.
 */
export function BuilderSettings({ builder: b }: { builder: Builder }) {
  const cores = b.cores ? `half its ${b.cores} cores` : "half its cores";
  const scans =
    b.scans_production && b.scans_non_production
      ? "all"
      : b.scans_production
        ? "production"
        : b.scans_non_production
          ? "non-production"
          : "none";
  return (
    <div className="flex max-w-[860px] flex-col">
      <h2 className="mt-2 mb-1 text-lg font-semibold">Caps</h2>
      <Edit
        id="memory"
        label="Memory"
        builder={b}
        value={
          <>
            {mb(b.memory_mb)}
            {b.parallel > 1 && (
              <span className="text-mut">
                {" "}
                · {mb(Math.floor(b.memory_mb / b.parallel))} a build
              </span>
            )}
            {b.pending && (
              <span className="text-mut"> · newer caps when idle</span>
            )}
          </>
        }
        form={(save) => <MemoryForm builder={b} save={save} />}
      />
      <Edit
        id="cpus"
        label="CPUs"
        builder={b}
        value={
          b.cpus ? (
            `${b.cpus}`
          ) : (
            <>
              {b.effective_cpus || ""}{" "}
              <span className="text-faint">default: {cores}</span>
            </>
          )
        }
        form={(save) => (
          <NumberForm
            label="CPUs"
            initial={b.cpus}
            step={0.5}
            min={0}
            unit="CPUs, 0 for half its cores (at least two)"
            cli={(n) => `dock builder update ${b.server} --cpus ${n}`}
            onSave={(n) => save({ cpus: n })}
          />
        )}
      />
      <Edit
        id="timeout"
        label="Build timeout"
        builder={b}
        value={
          <>
            {b.timeout_minutes} min
            {b.timeout_minutes === 30 && (
              <span className="text-faint"> default</span>
            )}
          </>
        }
        form={(save) => (
          <NumberForm
            label="Build timeout"
            initial={b.timeout_minutes}
            step={1}
            min={1}
            unit="minutes a build may run"
            cli={(n) => `dock builder update ${b.server} --timeout ${n}`}
            onSave={(n) => save({ timeout_minutes: n })}
          />
        )}
      />
      <Edit
        id="parallel"
        label="Parallel builds"
        builder={b}
        value={
          <>
            {b.parallel}
            {b.parallel === 1 && <span className="text-faint"> default</span>}
          </>
        }
        form={(save) => <ParallelForm builder={b} save={save} />}
      />
      <h2 className="mt-6 mb-1 text-lg font-semibold">What it builds</h2>
      <Edit
        id="kinds"
        label="Kinds"
        builder={b}
        value={kindsOf(b)}
        form={(save) => <KindsForm builder={b} save={save} />}
      />
      <Edit
        id="only"
        label="Limited to"
        builder={b}
        value={onlyOf(b) || <span className="text-faint">every org</span>}
        form={(save) => <OnlyForm builder={b} save={save} />}
      />
      <Edit
        id="scans"
        label="Scans"
        builder={b}
        value={scans}
        form={(save) => <ScansForm builder={b} initial={scans} save={save} />}
      />
      <h2 className="mt-6 mb-1 text-lg font-semibold">Remove</h2>
      <Remove builder={b} />
    </div>
  );
}

type Save = (patch: BuilderPatch) => void;

/** A setting row whose value opens its form, which saves one patch. */
function Edit({
  id,
  label,
  builder,
  value,
  form,
}: {
  id: string;
  label: string;
  builder: Builder;
  value: ReactNode;
  form: (save: Save) => ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const update = useUpdateBuilder();
  const save: Save = (patch) =>
    update.mutate(
      { server: builder.server, patch },
      { onSuccess: () => setOpen(false) },
    );
  return (
    <SettingRow id={id} label={label}>
      <OpenValue
        label={`Edit ${label.toLowerCase()}`}
        onOpen={open ? undefined : () => setOpen(true)}
      >
        {value}
      </OpenValue>
      {open && (
        <EditForm close={() => setOpen(false)} error={update.error}>
          {form(save)}
        </EditForm>
      )}
    </SettingRow>
  );
}

/** An open row's form, under its value: Esc or Cancel closes it. */
function EditForm({
  close,
  error,
  children,
}: {
  close: () => void;
  error: Error | null;
  children: ReactNode;
}) {
  useKeydown((e) => {
    if (e.key === "Escape") close();
  });
  return (
    <div className="mt-2 rounded-panel border border-line bg-panel p-3">
      {children}
      <div className="mt-2 flex items-center gap-2">
        <span className="min-w-0 flex-1">
          <ErrorText error={error} />
        </span>
        <Button type="button" small onClick={close}>
          Cancel
        </Button>
      </div>
    </div>
  );
}

/** Saves the form's value: the primary button, with its CLI as a title. */
function SaveButton({
  cli,
  disabled,
  label = "Save",
  onClick,
}: {
  cli: string;
  disabled?: boolean;
  label?: string;
  onClick: () => void;
}) {
  return (
    <Button
      primary
      small
      type="button"
      title={cli}
      disabled={disabled}
      onClick={onClick}
    >
      {label}
    </Button>
  );
}

function NumberForm({
  initial,
  label,
  step,
  min,
  unit,
  cli,
  onSave,
}: {
  label: string;
  initial: number;
  step: number;
  min: number;
  unit: string;
  cli: (n: number) => string;
  onSave: (n: number) => void;
}) {
  const [text, setText] = useState(String(initial));
  const n = Number(text);
  const ok = text !== "" && Number.isFinite(n) && n >= min;
  return (
    <div className="flex flex-wrap items-center gap-2">
      <input
        aria-label={label}
        className="field w-24"
        type="number"
        step={step}
        min={min}
        value={text}
        onChange={(e) => setText(e.target.value)}
      />
      <span className="text-mut">{unit}</span>
      <SaveButton cli={cli(n)} disabled={!ok} onClick={() => onSave(n)} />
    </div>
  );
}

/**
 * The memory split in parallel builds, one segment a build: amber when a
 * build would get under about 1 GB, with the warning under it.
 */
function PerBuild({
  memoryMB,
  parallel,
}: {
  memoryMB: number;
  parallel: number;
}) {
  const each = Math.floor(memoryMB / Math.max(parallel, 1));
  const tight = each < tightPerBuild;
  return (
    <div className="mt-2 flex flex-col gap-1.5">
      <div
        className="flex h-1.5 gap-px overflow-hidden rounded-full"
        aria-hidden
      >
        {Array.from(
          { length: Math.max(parallel, 1) },
          (_, i) => `build-${i + 1}`,
        ).map((id) => (
          <span key={id} className={`flex-1 ${tight ? "bg-warn" : "bg-sec"}`} />
        ))}
      </div>
      <p className={tight ? "text-warn-text" : "text-mut"}>
        {mb(each)} a build.
        {tight &&
          " Builds under about 1 GB often fail on memory: raise Memory or build fewer at once."}
      </p>
    </div>
  );
}

function MemoryForm({ builder: b, save }: { builder: Builder; save: Save }) {
  const [gb, setGb] = useState(String(b.memory_mb / 1024));
  const memoryMB = Math.round(Number(gb) * 1024);
  const ok = Number.isFinite(memoryMB) && memoryMB >= 512;
  return (
    <div>
      <div className="flex flex-wrap items-center gap-2">
        <input
          aria-label="Memory"
          className="field w-24"
          type="number"
          step={0.5}
          min={0.5}
          value={gb}
          onChange={(e) => setGb(e.target.value)}
        />
        <span className="text-mut">
          GB, shared by{" "}
          {b.parallel === 1
            ? "its one build"
            : `its ${b.parallel} builds at once`}
        </span>
        <SaveButton
          cli={`dock builder update ${b.server} --memory ${memoryMB}`}
          disabled={!ok}
          onClick={() => save({ memory_mb: memoryMB })}
        />
      </div>
      {ok && <PerBuild memoryMB={memoryMB} parallel={b.parallel} />}
      <p className="mt-1 text-mut">
        Applies when nothing builds: BuildKit restarts with the new caps.
      </p>
    </div>
  );
}

function ParallelForm({ builder: b, save }: { builder: Builder; save: Save }) {
  const [n, setN] = useState(b.parallel);
  return (
    <div>
      <div className="flex flex-wrap items-center gap-2">
        <select
          aria-label="Parallel builds"
          className="field py-[3px]"
          value={n}
          onChange={(e) => setN(Number(e.target.value))}
        >
          {Array.from({ length: 16 }, (_, i) => i + 1).map((v) => (
            <option key={v} value={v}>
              {v}
            </option>
          ))}
        </select>
        <span className="text-mut">
          builds at once, sharing {mb(b.memory_mb)} and{" "}
          {b.cpus || b.effective_cpus || "its"} CPUs
        </span>
        <SaveButton
          cli={`dock builder update ${b.server} --parallel ${n}`}
          onClick={() => save({ parallel: n })}
        />
      </div>
      <PerBuild memoryMB={b.memory_mb} parallel={n} />
      {n > 1 && (
        <p className="mt-1 text-mut">
          Builds beside another push through Docker, a few seconds more each.
        </p>
      )}
    </div>
  );
}

function KindsForm({ builder: b, save }: { builder: Builder; save: Save }) {
  const [k, setK] = useState({
    builds_production: b.builds_production,
    builds_non_production: b.builds_non_production,
    builds_previews: b.builds_previews,
  });
  const none = !Object.values(k).some(Boolean);
  const list = [
    k.builds_production && "production",
    k.builds_non_production && "non-production",
    k.builds_previews && "previews",
  ].filter(Boolean);
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-x-5 gap-y-2">
        <Check
          label="Production"
          checked={k.builds_production}
          onChange={(on) => setK({ ...k, builds_production: on })}
        />
        <Check
          label="Non-production"
          checked={k.builds_non_production}
          onChange={(on) => setK({ ...k, builds_non_production: on })}
        />
        <Check
          label="Previews"
          checked={k.builds_previews}
          onChange={(on) => setK({ ...k, builds_previews: on })}
        />
        <SaveButton
          cli={`dock builder update ${b.server} --builds ${list.length === 3 ? "all" : list.join(",")}`}
          disabled={none}
          onClick={() => save(k)}
        />
      </div>
      <p className="text-mut">
        {none
          ? "Pick at least one; to build nothing, remove the builder."
          : "Production builds get production's variables and secrets. What it doesn't take goes to other builders, the control plane last."}
      </p>
    </div>
  );
}

function OnlyForm({ builder: b, save }: { builder: Builder; save: Save }) {
  const [only, setOnly] = useState<BuilderScope[]>(b.only ?? []);
  const [text, setText] = useState("");
  const name = (o: BuilderScope) =>
    o.project ? `${o.org}/${o.project}` : o.org;
  // Exactly "org" or "org/project": "a//b" or "a/" would quietly
  // widen the limit to the whole org.
  const parsed = /^([^/\s]+)(?:\/([^/\s]+))?$/.exec(text.trim());
  const add = () => {
    if (!parsed) return;
    const [, org = "", project] = parsed;
    setOnly([...only, project ? { org, project } : { org }]);
    setText("");
  };
  return (
    <div className="flex flex-col gap-2">
      {only.length === 0 &&
        (b.limited ? (
          <p className="text-warn-text">
            It builds for no org now: the orgs and projects it was limited to
            were deleted. Add one, or save with none to build for every org.
          </p>
        ) : (
          <p className="text-mut">
            Every org. Add an org, or org/project, to build only for those.
          </p>
        ))}
      {only.map((o) => (
        <div key={name(o)} className="flex items-center gap-3">
          <span className="font-mono">{name(o)}</span>
          <span className="text-mut">
            {o.project ? "project" : "org, every project"}
          </span>
          <Button
            small
            type="button"
            onClick={() => setOnly(only.filter((x) => name(x) !== name(o)))}
          >
            Remove
          </Button>
        </div>
      ))}
      <div className="flex flex-wrap items-center gap-2">
        <input
          aria-label="Org or org/project"
          className="field w-60"
          placeholder="org or org/project"
          value={text}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              add();
            }
          }}
        />
        <Button
          small
          type="button"
          disabled={!parsed}
          reason={text.trim() ? "Use org or org/project." : undefined}
          onClick={add}
        >
          Add
        </Button>
        <SaveButton
          label={
            b.limited && only.length === 0 ? "Build for every org" : undefined
          }
          cli={`dock builder update ${b.server} --only "${only.map(name).join(",")}"`}
          onClick={() => save({ only })}
        />
      </div>
    </div>
  );
}

function ScansForm({
  builder: b,
  initial,
  save,
}: {
  builder: Builder;
  initial: string;
  save: Save;
}) {
  const [v, setV] = useState(initial);
  return (
    <div className="flex flex-wrap items-center gap-2">
      <select
        aria-label="Scans"
        className="field py-[3px]"
        value={v}
        onChange={(e) => setV(e.target.value)}
      >
        {["all", "production", "non-production", "none"].map((o) => (
          <option key={o} value={o}>
            {o}
          </option>
        ))}
      </select>
      <span className="text-mut">
        images it scans; each scanner keeps a vulnerability database of a few GB
      </span>
      <SaveButton
        cli={`dock builder update ${b.server} --scans ${v}`}
        onClick={() =>
          save({
            scans_production: v === "all" || v === "production",
            scans_non_production: v === "all" || v === "non-production",
          })
        }
      />
    </div>
  );
}

function Remove({ builder: b }: { builder: Builder }) {
  const [asking, setAsking] = useState(false);
  const remove = useRemoveBuilder();
  const navigate = useNavigate();
  return (
    <SettingRow id="remove" label="Remove builder" danger>
      <div className="flex flex-wrap items-center gap-3">
        <span className="min-w-0 flex-1 text-mut">
          Builds running there finish; new ones go to other builders. Its
          settings stay for if it builds again.
        </span>
        <Button danger small type="button" onClick={() => setAsking(true)}>
          Remove
        </Button>
      </div>
      {asking && (
        <Confirm
          danger
          action="Remove builder"
          title={`Stop building on ${b.server}?`}
          cli={`dock builder remove ${b.server}`}
          pending={remove.isPending}
          error={remove.error}
          onCancel={() => setAsking(false)}
          onConfirm={() =>
            remove.mutate(b.server, {
              onSuccess: () => navigate({ to: "/console/builders" }),
            })
          }
        >
          New builds go to other builders. If none builds what this one did,
          those deploys from source fail until one does.
        </Confirm>
      )}
    </SettingRow>
  );
}
