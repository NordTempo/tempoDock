import { type Tone, toneText } from "../ui/status";

// What a PageBar shows next to the title inside a project: the
// environment switch's pieces.

/**
 * One button of an environment switch, the row of buttons both the
 * project header and a service's header show. The one in view carries
 * aria-current ("true" on a button, "page" on a link).
 */
export const envSegment =
  "inline-flex min-h-[26px] items-center gap-1.5 whitespace-nowrap px-2.5 text-ctl text-mut no-underline hover:text-fg aria-[current=page]:bg-sel aria-[current=page]:text-fg aria-[current=true]:bg-sel aria-[current=true]:text-fg";

/**
 * The box around an environment switch's buttons. On a narrow screen
 * they wrap to more lines instead of running off it.
 */
export const envSwitchBox =
  "inline-flex max-w-full flex-wrap overflow-hidden rounded-ctl border border-edge";

/**
 * A small dot in a problem's colour on an environment's button, named
 * for screen readers.
 */
export function ToneDot({ tone }: { tone: Tone | undefined }) {
  if (!tone) return null;
  return (
    <span
      role="img"
      aria-label={tone === "fail" ? ", has a problem" : ", needs a look"}
      className={`dot ${toneText[tone]}`}
    />
  );
}
