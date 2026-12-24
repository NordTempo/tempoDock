import { useSuspenseQuery } from "@tanstack/react-query";
import type { components } from "../../api/schema";
import { Check } from "../../ui/kit";
import { orgQueries } from "../org/data";
import { Group } from "./form";

/** One of the environments an organization defines. */
export type OrgEnvironment = components["schemas"]["OrgEnvironment"];

/** The environments a project of the organization can have, without PR previews. */
export const useOrgEnvironments = () =>
  useSuspenseQuery(orgQueries.environments()).data.filter(
    (e) => e.name !== "previews",
  );

/**
 * The servers an environment was given by name; "" when it can run on
 * any, or for people who don't see servers.
 */
export const chosenServers = (
  { any_server, servers }: OrgEnvironment,
  between = ", ",
) => (any_server ? "" : (servers ?? []).map((s) => s.name).join(between));

/**
 * Ticks for the environments a new project starts with, as a row of
 * Fields. Nothing when the organization has only one to pick.
 */
export function EnvironmentTicks({
  value,
  disabled,
  onChange,
}: {
  value: readonly string[];
  disabled?: boolean;
  onChange: (names: string[]) => void;
}) {
  const environments = useOrgEnvironments();
  if (environments.length < 2) return null;
  return (
    <Group label="Environments">
      {environments.map((e) => {
        const on = value.includes(e.name);
        const where = chosenServers(e);
        const none = !e.any_server && e.servers?.length === 0;
        return (
          <Check
            key={e.name}
            label={
              <>
                <span className="font-mono">{e.name}</span>
                {where && <span className="text-mut"> on {where}</span>}
                {none && <span className="text-warn-text"> no server</span>}
              </>
            }
            checked={on}
            disabled={disabled || (on && value.length === 1)}
            onChange={(tick) =>
              onChange(
                environments
                  .map((o) => o.name)
                  .filter((n) => (n === e.name ? tick : value.includes(n))),
              )
            }
          />
        );
      })}
    </Group>
  );
}
