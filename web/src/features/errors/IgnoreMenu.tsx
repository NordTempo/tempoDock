import { type ReactNode, useRef, useState } from "react";
import { Icon } from "../../ui/icons";
import { Button, ErrorText, Menu, MoreSeparator, menuItem } from "../../ui/kit";
import { type ErrorIssue, type IgnoreUntil, useIgnoreError } from "./data";

const day = 86_400_000;

const after = (ms: number) => (): IgnoreUntil => ({
  until: new Date(Date.now() + ms).toISOString(),
});

/**
 * "Ignore ▾" for one issue: until it spikes (for an expected error,
 * first), until tomorrow, for a week, for 100 more errors, until a date
 * picked inline, or for good. `small` is the size for a row.
 */
export function IgnoreMenu({
  issue,
  small,
}: {
  issue: ErrorIssue;
  small?: boolean;
}) {
  const ignore = useIgnoreError();
  const [picking, setPicking] = useState(false);
  const [date, setDate] = useState("");
  const returning = useRef(false);
  const pick = (until: IgnoreUntil) => ignore.mutate({ id: issue.id, until });
  const back = () => {
    returning.current = true;
    setPicking(false);
  };
  if (picking) {
    const tomorrow = new Date(Date.now() + day).toLocaleDateString("en-CA");
    return (
      <form
        className="flex items-center gap-1.5"
        onSubmit={(e) => {
          e.preventDefault();
          pick({ until: new Date(`${date}T00:00`).toISOString() });
          back();
        }}
      >
        <input
          type="date"
          required
          ref={(el) => el?.focus()}
          min={tomorrow}
          value={date}
          aria-label={`Ignore ${issue.title} until`}
          className="field py-[3px] text-xs"
          onChange={(e) => setDate(e.target.value)}
        />
        <Button small type="submit" disabled={!date}>
          Ignore
        </Button>
        <Button small onClick={back}>
          Cancel
        </Button>
      </form>
    );
  }
  const choices: [ReactNode, () => IgnoreUntil][] = [
    [
      <>
        <span className="shrink-0">Until it spikes</span>
        <span className="text-right text-mut">expected, 10x usual</span>
      </>,
      () => ({ spike: true }),
    ],
    ["Until tomorrow", after(day)],
    ["For a week", after(7 * day)],
    ["For 100 more errors", () => ({ more: 100 })],
  ];
  return (
    <>
      <ErrorText error={ignore.error} />
      <span
        className="inline-flex"
        ref={(el) => {
          if (el && returning.current) el.querySelector("button")?.focus();
          returning.current = false;
        }}
      >
        <Menu
          label={`Ignore: ${issue.title}`}
          right
          className="inline-flex"
          button={
            <span className={`btn ${small ? "sm" : ""}`}>
              Ignore <Icon name="chevronDown" size={12} />
            </span>
          }
        >
          {(close) => (
            <>
              {choices.map(([text, until], x) => (
                <button
                  key={x}
                  type="button"
                  role="menuitem"
                  disabled={ignore.isPending}
                  className={`${menuItem} justify-between gap-4`}
                  onClick={() => {
                    close();
                    pick(until());
                  }}
                >
                  {text}
                </button>
              ))}
              <button
                type="button"
                role="menuitem"
                className={menuItem}
                onClick={() => {
                  close();
                  setPicking(true);
                }}
              >
                Until a date…
              </button>
              <MoreSeparator />
              <button
                type="button"
                role="menuitem"
                disabled={ignore.isPending}
                className={menuItem}
                title="Never show or alert on this error again"
                onClick={() => {
                  close();
                  pick({});
                }}
              >
                For good
              </button>
            </>
          )}
        </Menu>
      </span>
    </>
  );
}
