import { useRef, useState } from "react";
import { useEventListener, useMountEffect } from "../../ui/hooks";

/**
 * A section the rail lists: its anchor id, its name, and
 * whether changes in it wait for Apply.
 */
export type RailSection = {
  id: string;
  label: string;
  waiting: boolean;
  danger?: boolean;
};

/**
 * The list of a settings page's sections: a sticky column beside them
 * from md up, a wrapped line above them on a phone. Each links to its
 * section's anchor (settings#domains); the one in view is marked.
 */
export function SettingsRail({ sections }: { sections: RailSection[] }) {
  const { current, clicked } = useSectionInView(sections.map((s) => s.id));
  return (
    <nav aria-label="Sections">
      <div className="flex flex-wrap gap-x-4 gap-y-1 md:sticky md:top-[calc(var(--shell-top)+var(--service-top)+24px)] md:flex-col md:gap-px">
        {sections.map((s) => (
          <a
            key={s.id}
            href={`#${s.id}`}
            aria-current={current === s.id ? "location" : undefined}
            onClick={() => clicked(s.id)}
            className={`flex min-h-[28px] items-center justify-between gap-2 rounded-ctl py-1 hover:text-fg aria-[current]:text-fg md:px-2 md:aria-[current]:bg-sel ${s.danger ? "text-fail md:mt-3" : "text-mut"}`}
          >
            {s.label}
            {s.waiting && (
              <span className="text-warn" title="Changes here wait for Apply">
                <span aria-hidden className="dot" />
                <span className="sr-only">, waits for Apply</span>
              </span>
            )}
          </a>
        ))}
      </div>
    </nav>
  );
}

/**
 * The id of the section in view as the window scrolls: the last whose
 * top passed a third of the way down. At the page's end, where the short
 * last sections can't scroll that far, it is the one last clicked
 * (`clicked`), or else the last section.
 */
function useSectionInView(ids: string[]) {
  const [current, setCurrent] = useState<string>();
  const picked = useRef<string>(undefined);
  const update = () => {
    const atEnd =
      scrollY > 0 &&
      innerHeight + scrollY >= document.documentElement.scrollHeight - 2;
    if (!atEnd) picked.current = undefined;
    const line = innerHeight / 3;
    const passed = ids.filter(
      (id) =>
        (document.getElementById(id)?.getBoundingClientRect().top ??
          Infinity) <= line,
    );
    setCurrent(
      atEnd ? (picked.current ?? ids.at(-1)) : (passed.at(-1) ?? ids[0]),
    );
  };
  useMountEffect(update);
  useEventListener(window, "scroll", update, { passive: true });
  const clicked = (id: string) => {
    picked.current = id;
    setCurrent(id);
  };
  return { current, clicked };
}
