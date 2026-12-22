import type { Environment } from "../data/types";
import { Icon } from "../ui/icons";
import { Menu, menuItem } from "../ui/kit";

const segment =
  "inline-flex min-h-[26px] items-center gap-1.5 whitespace-nowrap px-2.5 text-ctl text-mut no-underline hover:text-fg aria-[current=true]:bg-sel aria-[current=true]:text-fg";

/**
 * A project's environments as a row of buttons in a form, the picked one
 * marked (aria-current). Previews, which can be many, sit in one menu at
 * the end. The New service dialog picks where the service goes with it.
 */
export function EnvButtons({
  environments,
  picked,
  onPick,
}: {
  environments: readonly Environment[];
  /** The marked environment; none when undefined. */
  picked: string | undefined;
  onPick: (name: string) => void;
}) {
  const regular = environments.filter((e) => !e.preview);
  const previews = environments.filter((e) => e.preview);
  const current = previews.find((e) => e.name === picked);
  return (
    <fieldset
      aria-label="Environment"
      className="inline-flex max-w-full flex-wrap overflow-hidden rounded-ctl border border-edge min-w-0"
    >
      {regular.map((e) => (
        <button
          key={e.id}
          type="button"
          aria-current={e.name === picked}
          onClick={() => onPick(e.name)}
          className={`${segment} not-first:border-l not-first:border-edge`}
        >
          {e.name}
        </button>
      ))}
      {previews.length > 0 && (
        <Menu
          label={current ? `Previews: ${current.name}` : "Previews"}
          className={regular.length > 0 ? "border-l border-edge" : ""}
          button={
            <span aria-current={!!current} className={segment}>
              {current ? current.name : "previews"}
              <span className="text-faint">{previews.length}</span>
              <Icon name="chevronDown" size={12} />
            </span>
          }
        >
          {(close) =>
            previews.map((e) => (
              <button
                key={e.id}
                type="button"
                role="menuitem"
                className={menuItem}
                onClick={() => {
                  close();
                  onPick(e.name);
                }}
              >
                {e.name}
              </button>
            ))
          }
        </Menu>
      )}
    </fieldset>
  );
}
