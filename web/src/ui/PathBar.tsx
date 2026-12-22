import { useRouterState } from "@tanstack/react-router";
import { type ReactNode, useCallback } from "react";
import { Icon } from "./icons";
import { Menu } from "./kit";

/**
 * The bar along the top of everything inside a project: where you are
 * (`path`, Crumbs with a Slash between them), the pages there (`tabs`,
 * links; `more`, a Menu of those used less) and the actions. `label`
 * names the pages. One row on a wide window, where actions that don't fit
 * go under it; else the pages get a row of their own, which scrolls
 * sideways to the page you're on.
 */
export function PathBar({
  path,
  label,
  tabs,
  more,
  actions,
}: {
  path: ReactNode;
  label: string;
  tabs: ReactNode;
  more?: ReactNode;
  actions?: ReactNode;
}) {
  const at = useRouterState({ select: (s) => s.location.pathname });
  const strip = useCallback(
    (el: HTMLElement | null) => {
      const tab = at && el?.querySelector<HTMLElement>("[aria-current=page]");
      if (!el || !tab) return;
      el.scrollLeft = tab.offsetLeft - (el.clientWidth - tab.offsetWidth) / 2;
    },
    [at],
  );
  return (
    <header className="page-bar z-10 border-b border-line bg-page md:sticky md:top-(--shell-top)">
      <div className="mx-auto flex w-full max-w-page flex-wrap items-center gap-x-3 px-4 sm:px-7">
        <div className="flex min-h-[50px] min-w-0 flex-wrap items-center gap-x-1">
          {path}
        </div>
        <nav
          aria-label={label}
          className="order-1 -mx-2.5 flex min-w-0 basis-full items-stretch min-[1320px]:order-none min-[1320px]:mx-0 min-[1320px]:basis-auto min-[1320px]:border-l min-[1320px]:border-line min-[1320px]:pl-1 min-[1320px]:[&_.tabs>a]:py-[15px]"
        >
          <div
            ref={strip}
            className="tabs relative flex min-w-0 overflow-x-auto whitespace-nowrap max-sm:pr-7"
          >
            {tabs}
          </div>
          {more}
        </nav>
        {actions}
      </div>
    </header>
  );
}

/** The line between two parts of a PathBar's path. */
export const Slash = () => (
  <span aria-hidden className="text-mut">
    /
  </span>
);

/**
 * A part of the path that switches: `text` opens a menu, `children`, of
 * what else it could be (rows of menuItem). `label` names it for screen
 * readers, `after` follows the text. Without `text` it is the arrow alone,
 * beside a link.
 */
export function Crumb({
  label,
  text,
  after,
  children,
}: {
  label: string;
  text?: ReactNode;
  after?: ReactNode;
  children: (close: () => void) => ReactNode;
}) {
  return (
    <Menu
      label={label}
      className="min-w-0"
      button={
        <span className="flex min-h-[28px] min-w-0 items-center gap-1.5 rounded-ctl px-1.5 hover:bg-hover">
          {text && <span className="max-w-[26ch] truncate">{text}</span>}
          {after}
          <Icon name="chevronDown" size={12} className="text-mut" />
        </span>
      }
    >
      {children}
    </Menu>
  );
}
