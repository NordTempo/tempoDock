import { type KeyboardEvent, type PointerEvent, useState } from "react";
import { Plot } from "./Plot";
import type { Span } from "./signals";
import { type Signals, timeText } from "./useSignals";

type Drag = { anchor: number; head: number; pointer?: number };

/**
 * A service's signals stacked on one time axis, with a line through all
 * of them where each release went live, so a change lines up with its
 * cause. Pointing (or the arrow keys) reads every signal at that moment;
 * dragging across (or Shift and the arrows, then Enter) picks a stretch
 * of time, and so does a release's name, which picks the time around it.
 * The figures on the left are over the picked stretch, else the range.
 */
export function SignalLanes({
  signals: { span, slices, markers, signals },
  picked,
  onPick,
}: {
  signals: Signals;
  picked: Span | undefined;
  onPick: (span: Span) => void;
}) {
  const [at, setAt] = useState<number | null>(null);
  const [drag, setDrag] = useState<Drag | null>(null);
  const [from, to] = span;
  const x = (t: number) =>
    `${Math.min(100, Math.max(0, ((t - from) / (to - from)) * 100))}%`;
  const last = slices.length - 1;
  const stretch = (d: Drag): Span => [
    slices[Math.min(d.anchor, d.head)]?.[0] ?? from,
    slices[Math.max(d.anchor, d.head)]?.[1] ?? to,
  ];
  const slice = at === null ? undefined : slices[at];
  const shown = drag ? stretch(drag) : (slice ?? picked ?? span);
  const band = drag ? stretch(drag) : picked;

  const sliceAt = (e: PointerEvent<HTMLElement>) => {
    const box = e.currentTarget.getBoundingClientRect();
    const share = (e.clientX - box.left) / box.width;
    return Math.min(last, Math.max(0, Math.floor(share * slices.length)));
  };
  const finish = (d: Drag) => {
    setDrag(null);
    onPick(stretch(d));
  };
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === "Escape" && (drag || at !== null)) {
      e.preventDefault();
      setDrag(null);
      setAt(null);
      return;
    }
    if (e.key === "Enter" && at !== null) {
      e.preventDefault();
      finish(drag ?? { anchor: at, head: at });
      return;
    }
    const now = at ?? last;
    const next = {
      ArrowLeft: now - 1,
      ArrowRight: now + 1,
      Home: 0,
      End: last,
    }[e.key];
    if (next === undefined) return;
    e.preventDefault();
    const head = Math.min(last, Math.max(0, next));
    setAt(head);
    setDrag(e.shiftKey ? { anchor: drag?.anchor ?? now, head } : null);
  };

  const said = [
    `${timeText(shown[0], span)}${shown[1] - shown[0] > 60_000 ? ` to ${timeText(shown[1], span)}` : ""}`,
    ...signals.map((s) => {
      const f = s.over(shown);
      return `${s.label} ${f ? `${f.value} ${f.of}` : "unknown"}`;
    }),
  ].join(", ");

  const room = timeText(from, span).length > 5 ? 0.2 : 0.12;
  let labelled = -1;
  const labels = [...markers].reverse().flatMap((m) => {
    const share = (m.t - from) / (to - from);
    if (labelled >= 0 && share - labelled < 0.045) return [];
    const roomy = labelled < 0 || share - labelled > room;
    labelled = share;
    return [{ ...m, roomy, share }];
  });

  return (
    <div className="grid grid-cols-[104px_minmax(0,1fr)] gap-x-3 sm:grid-cols-[212px_minmax(0,1fr)_52px] sm:gap-x-4">
      <span className="flex h-6 items-center text-2xs whitespace-nowrap text-mut tabular-nums">
        {(drag || slice) &&
          `${timeText(shown[0], span)}${drag ? ` to ${timeText(shown[1], span)}` : ""}`}
      </span>
      <div className="relative h-6">
        {labels.map((m) => (
          <button
            key={m.label}
            type="button"
            title={`${m.label} ${timeText(m.t, span)}. Shows the time around it.`}
            onClick={() =>
              onPick([
                Math.max(from, m.t - (to - from) / 24),
                Math.min(to, m.t + (to - from) / 12),
              ])
            }
            className={`absolute top-0 min-h-6 min-w-6 text-2xs whitespace-nowrap text-mut hover:text-fg ${m.share > 0.94 ? "-translate-x-full" : m.share < 0.03 ? "" : "-translate-x-1/2"}`}
            style={{ left: x(m.t) }}
          >
            {m.short}
            {m.roomy && (
              <span className="max-sm:hidden"> {timeText(m.t, span)}</span>
            )}
          </button>
        ))}
      </div>
      <span className="max-sm:hidden" />

      <div className="flex flex-col">
        {signals.map((s) => {
          const f = s.over(shown);
          return (
            <div
              key={s.key}
              className="flex h-[42px] items-center gap-x-2 border-t border-soft text-xs max-sm:flex-col max-sm:items-start max-sm:justify-center"
            >
              <span className="flex-1 text-mut max-sm:flex-none max-sm:text-2xs max-sm:leading-3">
                {s.label}
              </span>
              <span className="whitespace-nowrap text-mut tabular-nums max-sm:leading-4">
                {f ? (
                  <>
                    <b
                      className={`text-sm font-semibold ${f.bad ? "text-fail" : "text-fg"}`}
                    >
                      {f.value}
                    </b>{" "}
                    <span className="max-sm:hidden">{f.of}</span>
                  </>
                ) : (
                  <span title="Nothing measured then">·</span>
                )}
              </span>
            </div>
          );
        })}
      </div>
      <div
        role="slider"
        tabIndex={0}
        aria-label="Time: arrows read a moment, Shift and arrows then Enter pick a stretch"
        aria-valuemin={0}
        aria-valuemax={last}
        aria-valuenow={at ?? last}
        aria-valuetext={said}
        className="relative cursor-crosshair touch-pan-y outline-offset-2 select-none"
        onKeyDown={onKeyDown}
        onBlur={() => {
          setAt(null);
          setDrag(null);
        }}
        onPointerDown={(e) => {
          if (e.button !== 0) return;
          e.currentTarget.setPointerCapture(e.pointerId);
          const i = sliceAt(e);
          setAt(i);
          setDrag({ anchor: i, head: i, pointer: e.pointerId });
        }}
        onPointerMove={(e) => {
          const i = sliceAt(e);
          if (i !== at) setAt(i);
          if (drag?.pointer === e.pointerId && i !== drag.head)
            setDrag({ ...drag, head: i });
        }}
        onPointerUp={(e) => {
          if (drag?.pointer !== e.pointerId) return;
          if (drag.anchor === drag.head) setDrag(null);
          else finish(drag);
        }}
        onPointerCancel={() => setDrag(null)}
        onPointerLeave={() => {
          if (!drag) setAt(null);
        }}
      >
        {signals.map((s) => (
          <div key={s.key} className="h-[42px] border-t border-soft pt-1.5">
            <div className="relative h-full">
              <Plot signal={s} />
            </div>
          </div>
        ))}
        {markers.map((m) => (
          <span
            key={m.label}
            aria-hidden
            className="pointer-events-none absolute inset-y-0 border-l border-dashed border-dash"
            style={{ left: x(m.t) }}
          />
        ))}
        {band && (
          <span
            aria-hidden
            className="pointer-events-none absolute inset-y-0 border-x border-info bg-info/15"
            style={{
              left: x(band[0]),
              right: `calc(100% - ${x(band[1])})`,
            }}
          />
        )}
        {slice && !drag && (
          <span
            aria-hidden
            className="pointer-events-none absolute inset-y-0 w-px bg-mut"
            style={{ left: x((slice[0] + slice[1]) / 2) }}
          />
        )}
      </div>
      <div className="flex flex-col text-2xs whitespace-nowrap text-faint tabular-nums max-sm:hidden">
        {signals.map((s) => (
          <span key={s.key} className="h-[42px] border-t border-soft pt-1">
            {s.topText}
          </span>
        ))}
      </div>

      <span className="h-6 border-t border-soft" />
      <div className="relative h-6 border-t border-soft text-2xs text-faint tabular-nums">
        {[0, 1 / 3, 2 / 3].map((f) => (
          <span
            key={f}
            className={`absolute top-1 ${f ? "-translate-x-1/2" : ""}`}
            style={{ left: `${f * 100}%` }}
          >
            {timeText(from + (to - from) * f, span)}
          </span>
        ))}
        <span className="absolute top-1 right-0">now</span>
      </div>
      <span className="border-t border-soft max-sm:hidden" />
    </div>
  );
}
