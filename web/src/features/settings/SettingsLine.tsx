import { type ReactNode, useState } from "react";

/**
 * One line of a service's Settings: a section's name and `summary`, what
 * it is set to. Clicking it shows the section's rows under it. What was
 * opened stays mounted when closed, so a half-typed edit is still there.
 * `id` is its anchor (settings#domains). `waiting` marks changes in it
 * that wait for Apply.
 */
export function SettingsLine({
  id,
  title,
  summary,
  waiting,
  danger,
  open,
  onToggle,
  children,
}: {
  id: string;
  title: string;
  summary?: ReactNode;
  waiting?: boolean;
  danger?: boolean;
  open: boolean;
  onToggle: () => void;
  children: ReactNode;
}) {
  const [seen, setSeen] = useState(open);
  if (open && !seen) setSeen(true);
  return (
    <section
      id={id}
      aria-labelledby={`${id}-h`}
      className="scroll-mt-[12px] border-line border-b"
    >
      <div className="group relative grid grid-cols-[118px_minmax(0,1fr)_auto] items-baseline gap-x-3 py-3 sm:grid-cols-[168px_minmax(0,1fr)_auto]">
        <h2
          id={`${id}-h`}
          className={`font-semibold ${danger ? "text-fail" : ""}`}
        >
          <button
            type="button"
            aria-expanded={open}
            onClick={onToggle}
            className="cursor-pointer text-left after:absolute after:inset-0"
          >
            {title}
          </button>
        </h2>
        <span className="min-w-0 truncate">{!open && summary}</span>
        <span className="flex items-baseline gap-3">
          {waiting && (
            <span className="text-warn" title="Changes here wait for Apply">
              <span aria-hidden className="dot" />
              <span className="sr-only">waits for Apply</span>
            </span>
          )}
          <span
            aria-hidden
            className={`text-faint group-hover:text-fg ${open ? "rotate-90" : ""}`}
          >
            ›
          </span>
        </span>
      </div>
      {seen && (
        <div hidden={!open} className="pb-6 sm:pl-[180px]">
          {children}
        </div>
      )}
    </section>
  );
}

/** What an open SettingsLine shows: its buttons, right-aligned, then its rows. */
export function LineBody({
  actions,
  children,
}: {
  actions?: ReactNode;
  children: ReactNode;
}) {
  return (
    <>
      {actions && (
        <div className="mb-2 flex flex-wrap items-center justify-end gap-2">
          {actions}
        </div>
      )}
      {children}
    </>
  );
}
