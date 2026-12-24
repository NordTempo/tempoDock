import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useUpdateServer } from "../../data/mutations";
import { useIsOperator, useServers } from "../../data/queries";
import type { Server } from "../../data/types";
import { Button, Check, Confirm, ErrorText } from "../../ui/kit";
import { consoleOrgsQuery } from "../orgs/data";
import { NoServerLeft } from "./RunsHere";
import { onlyHere } from "./runs";

/** The Organizations row in a few words: who may use the server. */
export const serverOrgsSummary = ({ all_orgs, orgs }: Server) =>
  all_orgs ? "every organization" : orgs?.join(", ") || "no organization";

const and = new Intl.ListFormat("en");

/**
 * Which organizations may use a server: every one, or the ticked ones.
 * Ticks are a draft until Save, which asks first when an organization
 * loses the server. Platform viewers see them, operators change them.
 */
export function ServerOrgs({ server }: { server: Server }) {
  const { name } = server;
  const operator = useIsOperator();
  const servers = useServers();
  const { data: orgs, error } = useQuery(consoleOrgsQuery());
  const update = useUpdateServer();
  const [draft, setDraft] = useState<string[] | "all">();
  const [asking, setAsking] = useState(false);
  if (!orgs) return <ErrorText error={error} />;

  const slugs = orgs.map((o) => o.slug);
  const now = server.all_orgs ? "all" : (server.orgs ?? []);
  const next = draft ?? now;
  const may = (set: typeof now, slug: string) =>
    set === "all" || set.includes(slug);
  const lost = orgs.filter((o) => may(now, o.slug) && !may(next, o.slug));
  const changed =
    (now === "all") !== (next === "all") ||
    slugs.some((s) => may(now, s) !== may(next, s));
  const save = () =>
    update.mutate(
      { name, patch: next === "all" ? { all_orgs: true } : { orgs: next } },
      {
        onSuccess: () => {
          setDraft(undefined);
          setAsking(false);
        },
      },
    );
  const names = and.format(lost.map((o) => o.name));

  return (
    <div className="flex flex-col items-start gap-3">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
        <Check
          label="every organization"
          checked={next === "all"}
          disabled={!operator || update.isPending}
          onChange={(on) => setDraft(on ? "all" : slugs)}
        />
        {next !== "all" &&
          orgs.map((o) => (
            <Check
              key={o.slug}
              label={o.name}
              checked={next.includes(o.slug)}
              disabled={!operator || update.isPending}
              onChange={(on) =>
                setDraft(
                  on ? [...next, o.slug] : next.filter((s) => s !== o.slug),
                )
              }
            />
          ))}
      </div>
      {changed && (
        <div className="flex gap-2">
          <Button
            primary
            small
            disabled={update.isPending}
            onClick={() => (lost.length > 0 ? setAsking(true) : save())}
          >
            Save
          </Button>
          <Button small onClick={() => setDraft(undefined)}>
            Cancel
          </Button>
        </div>
      )}
      {!asking && <ErrorText error={update.error} />}
      {asking && (
        <Confirm
          danger
          title={`Take ${name} from ${names}?`}
          action="Take it away"
          cli={`dock server update ${name} ${next === "all" ? "--allow-every-org" : next.map((s) => `--allow-org ${s}`).join(" ") || "--allow-org ''"}`}
          pending={update.isPending}
          error={update.error}
          onConfirm={save}
          onCancel={() => setAsking(false)}
        >
          What runs there stays. Nothing new of theirs goes there, and their
          environments no longer list it.
          <NoServerLeft
            lines={onlyHere(server, servers, (slug) =>
              lost.some((o) => o.slug === slug),
            )}
          />
        </Confirm>
      )}
    </div>
  );
}
