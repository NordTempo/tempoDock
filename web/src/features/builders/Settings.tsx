import { useNavigate } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { useKeydown } from "../../shell/keys";
import { Act, Button, Check, Confirm, ErrorText } from "../../ui/kit";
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
        form={(edit) => <MemoryForm builder={b} edit={edit} />}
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
        form={(edit) => (
          <NumberForm
            edit={edit}
            label="CPUs"
            initial={b.cpus}
            step={0.5}
            min={0}
            unit="CPUs, 0 for half its cores (at least two)"
            cli={(n) => `dock builder update ${b.server} --cpus ${n}`}
            onSave={(n) => edit.save({ cpus: n })}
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
        form={(edit) => (
          <NumberForm
            edit={edit}
            label="Build timeout"
            initial={b.timeout_minutes}
            step={1}
            min={1}
            unit="minutes a build may run"
            cli={(n) => `dock builder update ${b.server} --timeout ${n}`}
            onSave={(n) => edit.save({ timeout_minutes: n })}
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
        form={(edit) => <ParallelForm builder={b} edit={edit} />}
      />
      <h2 className="mt-6 mb-1 text-lg font-semibold">What it builds</h2>
      <Edit
        id="kinds"
        label="Kinds"
        builder={b}
        value={kindsOf(b)}
        form={(edit) => <KindsForm builder={b} edit={edit} />}
      />
      <Edit
        id="only"
        label="Limited to"
        builder={b}
        value={onlyOf(b) || <span className="text-faint">every org</span>}
        form={(edit) => <OnlyForm builder={b} edit={edit} />}
      />
      <Edit
        id="scans"
        label="Scans"
        builder={b}
        value={scans}
        form={(edit) => <ScansForm builder={b} initial={scans} edit={edit} />}
      />
      <h2 className="mt-6 mb-1 text-lg font-semibold">Remove</h2>
      <Remove builder={b} />
    </div>
  );
}

/** An open row's form: what saves it, what closes it and how it went. */
type Editing = {
  save: (patch: BuilderPatch) => void;
  close: () => void;
  pending: boolean;
  error: Error | null;
};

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
  form: (edit: Editing) => ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const update = useUpdateBuilder();
  const edit: Editing = {
    save: (patch) =>
      update.mutate(
        { server: builder.server, patch },
        { onSuccess: () => setOpen(false) },
      ),
    close: () => {
      update.reset();
      setOpen(false);
    },
    pending: update.isPending,
    error: update.error,
  };
  return (
    <SettingRow id={id} label={label}>
      <OpenValue
        label={`Edit ${label.toLowerCase()}`}
        onOpen={open ? undefined : () => setOpen(true)}
      >
        {value}
      </OpenValue>
      {open && form(edit)}
    </SettingRow>
  );
}

/**
 * The frame of an open row's form: its controls, then Cancel and Save at
 * the bottom right. Enter saves, Escape closes.
 */
function EditForm({
  edit,
  cli,
  disabled,
  label = "Save",
  onSave,
  children,
}: {
  edit: Editing;
  cli: string;
  disabled?: boolean;
  label?: string;
  onSave: () => void;
  children: ReactNode;
}) {
  useKeydown((e) => {
    if (e.key === "Escape") edit.close();
  });
  return (
    <form
      className="mt-2 flex flex-col gap-2 rounded-panel border border-line bg-panel p-3"
      onSubmit={(e) => {
        e.preventDefault();
        if (!disabled && !edit.pending) onSave();
      }}
    >
      {children}
      <div className="flex flex-wrap items-center justify-end gap-2">
        <span className="min-w-0 flex-1">
          <ErrorText error={edit.error} />
        </span>
        <Button small onClick={edit.close}>
          Cancel
        </Button>
        <Act
          primary
          small
          type="submit"
          cli={cli}
          disabled={disabled || edit.pending}
        >
          {label}
        </Act>
      </div>
    </form>
  );
}

function NumberForm({
  edit,
  initial,
  label,
  step,
  min,
  unit,
  cli,
  onSave,
}: {
  edit: Editing;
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
    <EditForm edit={edit} cli={cli(n)} disabled={!ok} onSave={() => onSave(n)}>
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
      </div>
    </EditForm>
  );
}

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

function MemoryForm({ builder: b, edit }: { builder: Builder; edit: Editing }) {
  const [gb, setGb] = useState(String(b.memory_mb / 1024));
  const memoryMB = Math.round(Number(gb) * 1024);
  const ok = Number.isFinite(memoryMB) && memoryMB >= 512;
  return (
    <EditForm
      edit={edit}
      cli={`dock builder update ${b.server} --memory ${memoryMB}`}
      disabled={!ok}
      onSave={() => edit.save({ memory_mb: memoryMB })}
    >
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
      </div>
      {ok && <PerBuild memoryMB={memoryMB} parallel={b.parallel} />}
      <p className="text-mut">
        Applies when nothing builds: BuildKit restarts with the new caps.
      </p>
    </EditForm>
  );
}

function ParallelForm({
  builder: b,
  edit,
}: {
  builder: Builder;
  edit: Editing;
}) {
  const [n, setN] = useState(b.parallel);
  return (
    <EditForm
      edit={edit}
      cli={`dock builder update ${b.server} --parallel ${n}`}
      onSave={() => edit.save({ parallel: n })}
    >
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
      </div>
      <PerBuild memoryMB={b.memory_mb} parallel={n} />
      {n > 1 && (
        <p className="text-mut">
          Builds beside another push through Docker, a few seconds more each.
        </p>
      )}
    </EditForm>
  );
}

function KindsForm({ builder: b, edit }: { builder: Builder; edit: Editing }) {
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
    <EditForm
      edit={edit}
      cli={`dock builder update ${b.server} --builds ${list.length === 3 ? "all" : list.join(",")}`}
      disabled={none}
      onSave={() => edit.save(k)}
    >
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
      </div>
      <p className="text-mut">
        {none
          ? "Pick at least one; to build nothing, remove the builder."
          : "Production builds get production's variables and secrets. What it doesn't take goes to other builders, the control plane last."}
      </p>
    </EditForm>
  );
}

function OnlyForm({ builder: b, edit }: { builder: Builder; edit: Editing }) {
  const [only, setOnly] = useState<BuilderScope[]>(b.only ?? []);
  const [text, setText] = useState("");
  const name = (o: BuilderScope) =>
    o.project ? `${o.org}/${o.project}` : o.org;
  const parsed = /^([^/\s]+)(?:\/([^/\s]+))?$/.exec(text.trim());
  const add = () => {
    if (!parsed) return;
    const [, org = "", project] = parsed;
    setOnly([...only, project ? { org, project } : { org }]);
    setText("");
  };
  return (
    <EditForm
      edit={edit}
      label={b.limited && only.length === 0 ? "Build for every org" : undefined}
      cli={`dock builder update ${b.server} --only "${only.map(name).join(",")}"`}
      onSave={() => edit.save({ only })}
    >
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
      </div>
    </EditForm>
  );
}

function ScansForm({
  builder: b,
  initial,
  edit,
}: {
  builder: Builder;
  initial: string;
  edit: Editing;
}) {
  const [v, setV] = useState(initial);
  return (
    <EditForm
      edit={edit}
      cli={`dock builder update ${b.server} --scans ${v}`}
      onSave={() =>
        edit.save({
          scans_production: v === "all" || v === "production",
          scans_non_production: v === "all" || v === "non-production",
        })
      }
    >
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
          images it scans; each scanner keeps a vulnerability database of a few
          GB
        </span>
      </div>
    </EditForm>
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
