import { Glyph, Menu } from "../../ui/kit";
import { type State, toneText } from "../../ui/status";
import type { Need } from "./needs";
import { ProblemList } from "./Problems";

const box =
  "flex h-[24px] w-[12px] flex-none items-center justify-center text-[12px]";

/**
 * How `of` is doing, as one mark: its `state`'s glyph, or ▲ when it
 * needs someone. ▲ says why while it's pointed at or focused, and opens
 * what helps when it's pressed. `who` names the service in each reason,
 * for a mark that speaks for several.
 */
export function Mark({
  of,
  state,
  needs,
  who,
}: {
  of: string;
  state: State;
  needs: readonly Need[];
  who?: boolean;
}) {
  if (needs.length === 0)
    return (
      <span className={`${box} ${toneText[state.tone]}`}>
        <Glyph char={state.glyph ?? "○"} />
        <span className="sr-only">{state.label}</span>
      </span>
    );
  const reasons = [
    ...new Set(
      needs.map((n) =>
        who && n.service ? `${n.service}: ${n.reason}` : n.reason,
      ),
    ),
  ];
  const label = `${of} needs you: ${reasons.join(". ")}`;
  return (
    <span
      data-needs
      className="relative z-10 flex-none focus-within:z-20 hover:z-20 has-aria-expanded:z-40"
    >
      <Menu
        label={label}
        dialog
        className="peer -mx-[6px] block w-[24px] [&>button]:scroll-mb-[60px] [&>button]:justify-center"
        popupClassName="w-[34rem] max-w-[calc(100vw-1rem)] px-3 py-1"
        button={
          <span className={`${box} text-warn`}>
            <Glyph char="▲" />
          </span>
        }
      >
        {() => (
          <ProblemList problems={needs.map((n) => n.problem)} label={label} />
        )}
      </Menu>
      <span
        aria-hidden
        className="pointer-events-none absolute top-[24px] left-[-6px] hidden w-max max-w-[min(420px,calc(100vw-4rem))] rounded-ctl border border-edge bg-page px-[11px] py-[7px] text-ctl whitespace-normal wrap-anywhere peer-has-[>[aria-expanded=false]:focus-visible]:block peer-has-[>[aria-expanded=false]:hover]:block"
      >
        {reasons.map((text) => (
          <span key={text} className="block">
            {text}
          </span>
        ))}
      </span>
    </span>
  );
}
