import { type ReactNode, useCallback, useState } from "react";
import { useEventListener, useTimeout } from "./hooks";

/** How long the pointer rests on an action before its CLI line shows. */
const hoverMs = 450;

/**
 * CLI hints exist only while hovered (after a short pause, so passing over
 * a row of buttons doesn't flash them) or focused from the keyboard, go
 * away on click, and stay inside the viewport.
 */
export function CliHint({
  cli,
  className,
  children,
}: {
  cli: string;
  className: string;
  children: ReactNode;
}) {
  const [anchor, setAnchor] = useState<DOMRect | null>(null);
  const wait = useTimeout();
  const hide = () => {
    wait.clear();
    setAnchor(null);
  };

  // Placed when it appears: a ref callback, which React calls again for a
  // new anchor, and a new text is a new element (its key).
  const place = useCallback(
    (hint: HTMLSpanElement | null) => {
      if (!anchor || !hint) return;
      const { clientWidth, clientHeight } = document.documentElement;
      // clientWidth excludes classic scrollbars, unlike CSS viewport units.
      hint.style.maxWidth = `${Math.max(0, Math.min(600, clientWidth - 16))}px`;
      const { width, height } = hint.getBoundingClientRect();
      hint.style.left = `${Math.max(8, Math.min(anchor.left, clientWidth - width - 8))}px`;
      hint.style.top = `${
        anchor.bottom + height + 12 <= clientHeight
          ? anchor.bottom + 4
          : Math.max(8, anchor.top - height - 4)
      }px`;
    },
    [anchor],
  );

  // Only an open hint listens; scrolling or resizing invalidates its anchor.
  const open = { enabled: !!anchor };
  const close = () => setAnchor(null);
  useEventListener(window, "scroll", close, { ...open, capture: true });
  useEventListener(window, "resize", close, open);
  useEventListener(
    window,
    "keydown",
    (event) => event.key === "Escape" && close(),
    open,
  );

  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: observes the child button, not a separate control
    <span
      className={className}
      onMouseEnter={(event) => {
        const rect = event.currentTarget.getBoundingClientRect();
        wait.start(() => setAnchor(rect), hoverMs);
      }}
      onMouseLeave={hide}
      onPointerDown={hide}
      onFocus={(event) => {
        if (event.target.matches(":focus-visible"))
          setAnchor(event.currentTarget.getBoundingClientRect());
      }}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget)) hide();
      }}
    >
      {children}
      {anchor && (
        <span
          key={cli}
          ref={place}
          className="cli pointer-events-none fixed z-50 w-max [overflow-wrap:anywhere]"
          style={{ left: 8, top: 8 }}
        >
          {cli}
        </span>
      )}
    </span>
  );
}
