import { useRouterState } from "@tanstack/react-router";
import { type ReactNode, useCallback } from "react";

/**
 * A page's tabs under its PageBar: links in one row on a line, in the page
 * column. `label` names the strip. Where they don't all fit it scrolls
 * sideways, and the tab you're on is scrolled into view.
 */
export function TabStrip({
  label,
  className = "",
  children,
}: {
  label: string;
  className?: string;
  children: ReactNode;
}) {
  const path = useRouterState({ select: (s) => s.location.pathname });
  const nav = useCallback(
    (el: HTMLElement | null) => {
      const tab = path && el?.querySelector<HTMLElement>("[aria-current=page]");
      if (!el || !tab) return;
      el.scrollLeft = tab.offsetLeft - (el.clientWidth - tab.offsetWidth) / 2;
    },
    [path],
  );
  return (
    <div className={`border-b border-line ${className}`}>
      <nav
        ref={nav}
        aria-label={label}
        className="tabs relative mx-auto flex w-full max-w-page gap-0.5 overflow-x-auto px-1 whitespace-nowrap max-sm:pr-9 sm:px-4"
      >
        {children}
      </nav>
    </div>
  );
}
