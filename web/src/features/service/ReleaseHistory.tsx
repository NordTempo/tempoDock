import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { queries, useReleases } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { Act, ErrorText, SectionHead } from "../../ui/kit";
import { useGitSource } from "../git/api";
import { ReleasesTable } from "./ReleasesTable";

const MAX = 100;

/**
 * The release history with rollback and diff: the newest 5, the 20 the
 * service's release query holds on request, then up to 100 (Releases).
 * `short`, on the Overview: the newest 3 and the way to all of them, and
 * nothing before the first release.
 */
export function ReleaseHistory({
  serviceRef: ref,
  deploying,
  short,
}: {
  serviceRef: ServiceRef;
  deploying: boolean;
  short?: boolean;
}) {
  const org = useOrg();
  const newest = useReleases(ref);
  const [shown, setShown] = useState(short ? 3 : 5);
  const all = useQuery({ ...queries.releases(ref, MAX), enabled: shown > 20 });
  const releases = (all.data ?? newest).slice(0, shown);
  const more = shown < newest.length || (!all.data && newest.length === 20);
  const skipped = useGitSource(ref, !short).data?.skipped ?? [];
  const oldest = more ? releases.at(-1) : undefined;
  const skips = oldest
    ? skipped.filter((s) => Date.parse(s.at) >= Date.parse(oldest.created_at))
    : skipped;
  if (short && newest.length === 0) return null;
  return (
    <section aria-labelledby="releases">
      <SectionHead
        id="releases"
        aside={newest[0] && `${newest[0].number} in all`}
        right={
          short && (
            <Link
              to="/$org/$project/$environment/$service/releases"
              params={{ org, ...ref }}
              className="inline-flex min-h-[24px] items-center gap-1.5 hover:text-fg"
            >
              Show all <kbd>G H</kbd>
            </Link>
          )
        }
      >
        Releases
      </SectionHead>
      <ReleasesTable
        serviceRef={ref}
        releases={releases}
        skipped={short ? [] : skips}
        deploying={deploying}
        quiet={short}
      />
      {!short && more && (
        <div className="mt-2 flex items-center gap-3">
          <Act
            small
            cli={`dock release list -n ${MAX} -s ${ref.service} -e ${ref.environment}`}
            disabled={all.isFetching}
            onClick={() => setShown(shown < 20 ? 20 : MAX)}
          >
            {shown < 20 ? "Show more" : `Show up to ${MAX}`}
          </Act>
          <ErrorText error={all.error} />
        </div>
      )}
    </section>
  );
}
