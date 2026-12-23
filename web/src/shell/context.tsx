import { type Tone, toneText } from "../ui/status";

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
