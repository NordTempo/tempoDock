import { useState } from "react";
import { CliHint } from "../../ui/CliHint";
import { size } from "../../ui/format";
import { Confirm, ErrorText, Page, PageBar, Panel } from "../../ui/kit";
import {
  type Feature,
  type FeatureKey,
  useFeatures,
  useSwitchFeature,
} from "./features";

/**
 * What each feature is called, what it does, what turning it off keeps or
 * removes, and its CLI: the console's words for ADR 0101.
 */
const about: Record<
  FeatureKey,
  {
    label: string;
    detail: string;
    data: string | null;
    gone?: string;
    cli: (on: boolean, remove: boolean) => string;
  }
> = {
  scanning: {
    label: "Vulnerability scanning",
    detail:
      "Known vulnerabilities in every image, scanned while nothing deploys",
    data: "the vulnerability database",
    cli: (on, remove) =>
      on
        ? "dock scanning on"
        : `dock scanning off${remove ? " --remove-database" : ""}`,
  },
  analytics: {
    label: "Analytics",
    detail: "Page views, events, errors and replays from your sites",
    data: "every site's events, replays and errors",
    cli: (on, remove) =>
      on
        ? "dock analytics on"
        : `dock analytics off${remove ? " --remove-data --yes" : ""}`,
  },
  tracing: {
    label: "Tracing",
    detail: "Traces and app metrics from services that send them",
    data: null,
    gone: "its spans go with the trace store",
    cli: (on) => (on ? "dock tracing on" : "dock tracing off"),
  },
};

/**
 * The console's Features page (ADR 0101): every optional feature with the
 * servers it runs on, what it takes now and a switch. On switches at once;
 * off asks first, with the choice to keep or remove its data.
 */
export function FeaturesPage() {
  const features = useFeatures();
  const set = useSwitchFeature();
  const [asking, setAsking] = useState<FeatureKey | null>(null);
  const [remove, setRemove] = useState(false);
  const items = features.data?.items ?? [];
  const ask = (key: FeatureKey) => {
    set.reset();
    setRemove(false);
    setAsking(key);
  };
  return (
    <>
      <PageBar title="Features" />
      <Page>
        <ErrorText error={features.error} />
        <Panel>
          <table>
            <thead>
              <tr>
                <th className="w-full">Feature</th>
                <th className="max-sm:hidden">Runs on</th>
                <th className="text-right max-sm:hidden">Memory</th>
                <th className="text-right max-sm:hidden">Disk</th>
                <th className="text-right">On</th>
              </tr>
            </thead>
            <tbody>
              {items.map((f) => (
                <FeatureRows
                  key={f.key}
                  feature={f}
                  asking={asking === f.key}
                  remove={remove}
                  pending={set.isPending}
                  error={asking === f.key || !asking ? set.error : null}
                  onRemove={setRemove}
                  onSwitch={() =>
                    f.enabled
                      ? ask(f.key)
                      : set.mutate({
                          key: f.key,
                          enabled: true,
                          removeData: false,
                        })
                  }
                  onOff={() =>
                    set.mutate(
                      { key: f.key, enabled: false, removeData: remove },
                      { onSuccess: () => setAsking(null) },
                    )
                  }
                  onCancel={() => setAsking(null)}
                />
              ))}
            </tbody>
          </table>
        </Panel>
      </Page>
    </>
  );
}

function FeatureRows({
  feature: f,
  asking,
  remove,
  pending,
  error,
  onRemove,
  onSwitch,
  onOff,
  onCancel,
}: {
  feature: Feature;
  asking: boolean;
  remove: boolean;
  pending: boolean;
  error: Error | null;
  onRemove: (remove: boolean) => void;
  onSwitch: () => void;
  onOff: () => void;
  onCancel: () => void;
}) {
  const a = about[f.key];
  const disk = f.disk_bytes ?? null;
  const memory =
    f.enabled && f.memory_bytes != null
      ? size(f.memory_bytes)
      : `up to ${size(f.memory_limit_bytes)}`;
  return (
    <tr>
      <td className="py-2.5 whitespace-normal">
        {a.label}
        <span className="block text-xs text-mut">{a.detail}</span>
        <span className="block text-xs text-mut sm:hidden">
          {memory} memory
          {disk != null && `, ${size(disk)} disk`}
        </span>
        {!asking && <ErrorText error={error} />}
      </td>
      <td className="font-mono whitespace-nowrap text-sec max-sm:hidden">
        {f.servers?.join(", ") || "·"}
      </td>
      <td className="text-right whitespace-nowrap tabular-nums max-sm:hidden">
        {memory}
      </td>
      <td className="text-right whitespace-nowrap tabular-nums max-sm:hidden">
        {disk == null ? <span className="text-faint">·</span> : size(disk)}
      </td>
      <td className="text-right">
        <CliHint cli={a.cli(!f.enabled, false)} className="act">
          <Switch
            label={a.label}
            on={f.enabled}
            disabled={pending || asking}
            onClick={onSwitch}
          />
        </CliHint>
        {asking && (
          <Confirm
            title={`Turn ${a.label.toLowerCase()} off?`}
            action={
              remove && disk != null
                ? `Turn off and remove ${size(disk)}`
                : "Turn off"
            }
            cli={a.cli(false, remove)}
            danger
            pending={pending}
            error={error}
            onConfirm={onOff}
            onCancel={onCancel}
          >
            {a.data ? (
              <fieldset className="flex flex-col gap-1.5">
                <legend className="mb-1">
                  Its containers and jobs stop now, which frees their memory.
                </legend>
                <label className="flex items-center gap-2">
                  <input
                    type="radio"
                    name={`${f.key}-data`}
                    checked={!remove}
                    onChange={() => onRemove(false)}
                  />
                  Keep {a.data}
                  {disk != null && ` (${size(disk)})`}: on again, it is there
                </label>
                <label className="flex items-center gap-2">
                  <input
                    type="radio"
                    name={`${f.key}-data`}
                    checked={remove}
                    onChange={() => onRemove(true)}
                  />
                  Remove {a.data}
                  {disk != null && `: frees ${size(disk)}`}
                  {f.key === "scanning"
                    ? ", downloaded again when turned on"
                    : ", for good, also those a restored backup has waiting"}
                </label>
              </fieldset>
            ) : (
              <p>Its trace store stops now, and {a.gone}.</p>
            )}
          </Confirm>
        )}
      </td>
    </tr>
  );
}

function Switch({
  label,
  on,
  disabled,
  onClick,
}: {
  label: string;
  on: boolean;
  disabled: boolean;
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={on}
      aria-label={label}
      disabled={disabled}
      onClick={onClick}
      className="inline-flex items-center align-middle disabled:opacity-50"
    >
      <span
        aria-hidden
        className={`relative h-[17px] w-[30px] rounded-full ${on ? "bg-ok-edge" : "bg-edge"}`}
      >
        <span
          className={`absolute top-[2px] size-[13px] rounded-full ${on ? "left-[15px] bg-ok" : "left-[2px] bg-off"}`}
        />
      </span>
    </button>
  );
}
