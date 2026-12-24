import type { ReactNode } from "react";
import type { components } from "../../api/schema";
import { Check, ErrorText, Glyph, Menu } from "../../ui/kit";
import type { RunsOn } from "./data";

/** The environment that stands for every preview of a pull request. */
export const previews = "previews";

/** The command that says where an environment runs. */
export const setCli = (name: string, { any_server, servers }: RunsOn) =>
  `dock org environment set ${name || "NAME"} ${any_server ? "--any-server" : servers.map((s) => `--server ${s}`).join(" ")}`;

/** What ServerTicks takes: where an environment runs, and the servers to pick from. */
export type Ticks = {
  value: RunsOn;
  servers: readonly components["schemas"]["OrgServer"][];
  disabled?: boolean;
  onChange: (value: RunsOn) => void;
};

/**
 * "any server" or at least one server by name, as ticks. A picked server
 * that is no longer among them stays, so it can be unticked.
 */
export function ServerTicks({ value, servers, disabled, onChange }: Ticks) {
  const gone = value.servers.filter((n) => !servers.some((s) => s.name === n));
  return (
    <>
      <Check
        label="any server"
        checked={value.any_server}
        disabled={disabled || value.any_server}
        onChange={() => onChange({ any_server: true, servers: [] })}
      />
      {[
        ...servers.map((s) => ({ name: s.name, note: !s.online && "offline" })),
        ...gone.map((name) => ({ name, note: "no longer available" })),
      ].map(({ name, note }) => {
        const on = value.servers.includes(name);
        return (
          <Check
            key={name}
            label={
              <>
                <span className="font-mono">{name}</span>
                {note && <span className="text-mut"> {note}</span>}
              </>
            }
            checked={on}
            disabled={disabled || (on && value.servers.length === 1)}
            onChange={(tick) =>
              onChange({
                any_server: false,
                servers: tick
                  ? [...value.servers, name]
                  : value.servers.filter((s) => s !== name),
              })
            }
          />
        );
      })}
    </>
  );
}

/**
 * A button that says where an environment runs and opens the ticks that
 * change it. `children` draws the ServerTicks, once it is open.
 */
export function RunsOnPicker({
  what,
  value,
  none,
  disabled,
  error,
  onChange,
  children,
}: Omit<Ticks, "servers"> & {
  /** The environment, for the button's label. */
  what: string;
  /** No server is left that can take it. */
  none?: boolean;
  error?: Error | null;
  children: (ticks: Omit<Ticks, "servers">) => ReactNode;
}) {
  const names = value.servers.join(", ");
  return (
    <Menu
      dialog
      label={`${what}: runs on ${value.any_server ? "any server" : names || "no server"}`}
      popupClassName="min-w-52 max-w-[calc(100vw-1rem)] p-3"
      button={
        <span className="flex w-max max-w-[min(24rem,45vw)] items-center gap-2 rounded-ctl border border-edge px-2 py-1 text-left hover:bg-hover">
          {none ? (
            <span className="text-warn-text">
              <Glyph char="▲" /> no server
            </span>
          ) : value.any_server ? (
            "any server"
          ) : (
            <span className="font-mono wrap-anywhere">{names}</span>
          )}
          <span aria-hidden className="text-faint">
            ▾
          </span>
        </span>
      }
    >
      {() => (
        <div className="flex flex-col gap-2">
          {children({ value, disabled, onChange })}
          <ErrorText error={error} />
        </div>
      )}
    </Menu>
  );
}
