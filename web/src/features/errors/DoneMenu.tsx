import { type ReactNode, useRef, useState } from "react";
import { Icon } from "../../ui/icons";
import { Button, ErrorText, Menu, MoreSeparator, menuItem } from "../../ui/kit";
import {
  type ErrorIssue,
  type IgnoreUntil,
  useIgnoreError,
  useResolveError,
} from "./data";
import { titleOf } from "./parts";

const day = 86_400_000;

const after = (ms: number): IgnoreUntil => ({
  until: new Date(Date.now() + ms).toISOString(),
});

/**
 * "Done ▾" for one open issue: it was fixed (it comes back if it happens
 * again), it is expected (hidden until it spikes), or hide it until
 * tomorrow, for a week, until a date picked inline, for 100 more errors
 * or for good. A notice says what was done, with Undo. `small` is the size
 * for a row.
 */
export function DoneMenu({
  issue,
  small,
}: {
  issue: ErrorIssue;
  small?: boolean;
}) {
  const resolve = useResolveError();
  const ignore = useIgnoreError();
  const [picking, setPicking] = useState(false);
  const [date, setDate] = useState("");
  const returning = useRef(false);
  const busy = resolve.isPending || ignore.isPending;
  const hide = (until: IgnoreUntil, how: string) =>
    ignore.mutate({ id: issue.id, until, how });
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
          hide(
            { until: new Date(`${date}T00:00`).toISOString() },
            `until ${date}`,
          );
          back();
        }}
      >
        <input
          type="date"
          required
          ref={(el) => el?.focus()}
          min={tomorrow}
          value={date}
          aria-label="Hide until"
          className="field py-[3px] text-xs"
          onChange={(e) => setDate(e.target.value)}
        />
        <Button small type="submit" disabled={!date}>
          Hide
        </Button>
        <Button small onClick={back}>
          Cancel
        </Button>
      </form>
    );
  }
  const item = (text: ReactNode, run: () => void, note?: string) => (
    <button
      type="button"
      role="menuitem"
      disabled={busy}
      className={`${menuItem} ${note ? "flex-col items-start gap-0" : ""}`}
      onClick={run}
    >
      {note ? <span className="font-medium text-fg">{text}</span> : text}
      {note && <span className="text-xs">{note}</span>}
    </button>
  );
  return (
    <>
      <ErrorText error={resolve.error ?? ignore.error} />
      <span
        className="inline-flex"
        ref={(el) => {
          if (el && returning.current) el.querySelector("button")?.focus();
          returning.current = false;
        }}
      >
        <Menu
          label={`Done: ${titleOf(issue)}`}
          right
          className="inline-flex"
          popupClassName="w-[264px] p-1"
          button={
            <span className={`btn ${small ? "sm" : ""}`}>
              Done <Icon name="chevronDown" size={12} />
            </span>
          }
        >
          {(close) => {
            const and = (run: () => void) => () => {
              close();
              run();
            };
            return (
              <>
                {item(
                  "Fixed",
                  and(() => resolve.mutate(issue.id)),
                  "Comes back if it happens again",
                )}
                {item(
                  "Expected",
                  and(() => hide({ spike: true }, "until it spikes")),
                  "Hidden until it spikes",
                )}
                <MoreSeparator />
                {item(
                  "Hide until tomorrow",
                  and(() => hide(after(day), "until tomorrow")),
                )}
                {item(
                  "Hide for a week",
                  and(() => hide(after(7 * day), "for a week")),
                )}
                {item(
                  "Hide until a date…",
                  and(() => setPicking(true)),
                )}
                {item(
                  "Hide for 100 more errors",
                  and(() => hide({ more: 100 }, "for 100 more errors")),
                )}
                {item(
                  "Hide for good",
                  and(() => hide({}, "for good")),
                )}
              </>
            );
          }}
        </Menu>
      </span>
    </>
  );
}
