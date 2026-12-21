import { useSession } from "../../data/queries";
import { day } from "../../ui/format";
import { Act, ErrorText, Panel } from "../../ui/kit";
import type { VulnIgnore } from "./data";
import { mayIgnore, useRemoveIgnore, where } from "./ignores";
import { VulnId } from "./parts";

function until(ig: VulnIgnore) {
  if (!ig.expires) return "always";
  return ig.expired ? `expired ${day(ig.expires)}` : day(ig.expires);
}

export function IgnoresTable({
  ignores,
  versions,
}: {
  ignores: VulnIgnore[];
  /** The installed version of each package, on an image's page. */
  versions?: Map<string, string>;
}) {
  const session = useSession();
  const remove = useRemoveIgnore();
  return (
    <>
      <ErrorText error={remove.error} />
      <Panel>
        <table>
          <thead className="max-sm:hidden">
            <tr>
              <th>Vulnerability</th>
              <th>Package</th>
              <th>Where</th>
              <th>Why</th>
              <th>Until</th>
              <th>By</th>
              <th>
                <span className="sr-only">Remove</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {ignores.map((ig) => (
              <tr key={ig.id} className={ig.expired ? "text-faint" : ""}>
                <td className="font-mono max-sm:whitespace-normal">
                  <VulnId id={ig.vulnerability} />
                  <span className="flex flex-col font-sans text-xs text-mut sm:hidden">
                    <span>
                      {ig.package ? `in ${ig.package}` : "in any package"} ·{" "}
                      {where(ig)}
                    </span>
                    <span className="text-sec">{ig.reason}</span>
                    <span>
                      {ig.expires && !ig.expired && "until "}
                      {until(ig)} · {ig.by}
                    </span>
                  </span>
                </td>
                <td className="font-mono max-sm:hidden">
                  {ig.package ? (
                    <>
                      {ig.package}
                      {versions?.get(ig.package) && (
                        <span className="text-mut">
                          {" "}
                          {versions.get(ig.package)}
                        </span>
                      )}
                    </>
                  ) : (
                    <span className="font-sans text-mut">any</span>
                  )}
                </td>
                <td className="max-sm:hidden">{where(ig)}</td>
                <td className="w-full min-w-[220px] whitespace-normal max-sm:hidden">
                  {ig.reason}
                </td>
                <td className="whitespace-nowrap text-mut max-sm:hidden">
                  {until(ig)}
                </td>
                <td className="whitespace-nowrap text-mut max-sm:hidden">
                  {ig.by}
                </td>
                <td className="py-1.5 text-right">
                  {mayIgnore(session, ig) && (
                    <Act
                      small
                      cli={`dock vulns unignore ${ig.id}`}
                      disabled={remove.isPending}
                      title="Its findings count again"
                      onClick={() => remove.mutate(ig)}
                    >
                      Remove
                    </Act>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </Panel>
    </>
  );
}
