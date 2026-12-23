import {
  createFileRoute,
  Link,
  retainSearchParams,
} from "@tanstack/react-router";
import { useState } from "react";
import { AlertSetupHint } from "../features/alerts/SetupHint";
import {
  type ImageListItem,
  imageQueries,
  useImages,
} from "../features/images/data";
import {
  below,
  hasFindings,
  ImageName,
  Kev,
  notScanned,
  rescan,
  total,
  UsedBy,
  WorstCounts,
} from "../features/images/parts";
import {
  shortImage,
  UpdateMany,
  updateTargets,
} from "../features/images/UpdateMany";
import { useOrg } from "../shell/location";
import { ProjectPicker, projectSearch } from "../shell/scope";
import { ago, day, plural, since } from "../ui/format";
import { Icon } from "../ui/icons";
import { Button, Page, PageBar, Panel } from "../ui/kit";

// The org's images in use (ADR 0074, mock I1): one row per image however
type Show = "vulnerable" | "updates" | "unscanned";
type Search = { project?: string; everywhere?: true; show?: Show };

export const Route = createFileRoute("/_app/$org/images/")({
  validateSearch: (s: Record<string, unknown>): Search => ({
    ...projectSearch(s),
    everywhere: s.everywhere === true || s.everywhere === "1" || undefined,
    show:
      s.show === "vulnerable" || s.show === "updates" || s.show === "unscanned"
        ? s.show
        : undefined,
  }),
  search: { middlewares: [retainSearchParams(["project"])] },
  loaderDeps: ({ search }) => ({ everywhere: !!search.everywhere }),
  loader: ({ context: { queryClient }, deps }) =>
    queryClient.ensureQueryData(imageQueries.list(!deps.everywhere)),
  component: Images,
});

const CAP = 200;

const scanned = (i: ImageListItem) => hasFindings(i.scan);
const vulnerable = (i: ImageListItem) =>
  hasFindings(i.scan) && total(i.scan) > 0;
const behind = (i: ImageListItem) => !!i.scan?.base?.moved;

function Images() {
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  const { images: all, database_built } = useImages(!search.everywhere);
  const images = (all ?? []).flatMap((i) => {
    if (!search.project) return [i];
    const used_by = i.used_by?.filter((u) => u.project === search.project);
    return used_by?.length ? [{ ...i, used_by }] : [];
  });
  const [shown, setShown] = useState(CAP);
  const counts = {
    all: images.length,
    vulnerable: images.filter(vulnerable).length,
    updates: images.filter(behind).length,
    unscanned: images.filter((i) => !scanned(i)).length,
  };
  const rows = images.filter((i) =>
    search.show === "vulnerable"
      ? vulnerable(i)
      : search.show === "updates"
        ? behind(i)
        : search.show === "unscanned"
          ? !scanned(i)
          : true,
  );
  const updates = rows.flatMap(updateTargets);
  const checked = images
    .map((i) => i.scan?.base?.checked_at)
    .filter((t): t is string => !!t)
    .sort()
    .at(-1);
  const set = (next: Search) =>
    navigate({ search: { ...search, ...next }, replace: true });
  return (
    <>
      <PageBar
        title="Images"
        actions={
          <>
            {updates.length > 0 && (
              <UpdateMany
                targets={updates}
                label={
                  updates[1]
                    ? `Update all ${updates.length}`
                    : `Update ${updates[0]?.ref.service}`
                }
              />
            )}
            <Link
              to="/$org/images/ignores"
              params={{ org: useOrg() }}
              className="btn no-underline"
              title="dock vulns ignores"
            >
              Ignored
            </Link>
          </>
        }
      />
      <Page gap="gap-3">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
          <ProjectPicker to="/$org/images" project={search.project} />
          <span className="seg">
            <button
              type="button"
              aria-pressed={!search.everywhere}
              onClick={() => set({ everywhere: undefined })}
            >
              Production
            </button>
            <button
              type="button"
              aria-pressed={!!search.everywhere}
              onClick={() => set({ everywhere: true })}
            >
              Everywhere
            </button>
          </span>
          <span
            aria-hidden
            className="h-[18px] w-px flex-none bg-edge max-sm:hidden"
          />
          <span className="seg">
            <button
              type="button"
              aria-pressed={!search.show}
              onClick={() => set({ show: undefined })}
            >
              All {counts.all}
            </button>
            <button
              type="button"
              aria-pressed={search.show === "vulnerable"}
              onClick={() => set({ show: "vulnerable" })}
            >
              Vulnerable {counts.vulnerable}
            </button>
            <button
              type="button"
              aria-pressed={search.show === "updates"}
              onClick={() => set({ show: "updates" })}
            >
              Updates {counts.updates}
            </button>
            <button
              type="button"
              aria-pressed={search.show === "unscanned"}
              onClick={() => set({ show: "unscanned" })}
            >
              Not scanned {counts.unscanned}
            </button>
          </span>
        </div>
        <AlertSetupHint about="vulnerabilities" />
        {rows.length === 0 ? (
          <p className="border-t border-line pt-3 text-mut">
            {images.length === 0
              ? search.everywhere
                ? "No live releases yet."
                : "No live releases in production yet."
              : search.show === "vulnerable"
                ? `No vulnerabilities found.${counts.unscanned > 0 ? ` ${plural(counts.unscanned, "image")} not scanned yet.` : ""}`
                : search.show === "updates"
                  ? "No image has a newer version."
                  : "Every image is scanned."}
          </p>
        ) : (
          <Panel className="@container">
            <table className="tabular-nums">
              <thead className="@max-[720px]:hidden">
                <tr>
                  <th>Image</th>
                  <th className="@max-[960px]:hidden">Used by</th>
                  <th className="@max-[960px]:hidden">Base</th>
                  <th className="text-right">Critical</th>
                  <th className="text-right">High</th>
                  <th className="text-right">Other</th>
                  <th>Update</th>
                  <th>Scanned</th>
                  <th>
                    <span className="sr-only">Open</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {rows.slice(0, shown).map((item, i) => (
                  <Row
                    key={item.scan?.id ?? `${item.image}:${i}`}
                    item={item}
                  />
                ))}
              </tbody>
            </table>
          </Panel>
        )}
        {rows.length > shown && (
          <div>
            <Button small onClick={() => setShown(rows.length)}>
              Show all {rows.length}
            </Button>
          </div>
        )}
        {(database_built || checked) && (
          <p className="text-xs text-mut">
            {database_built &&
              `Vulnerability database from ${day(database_built)}.`}
            {checked && ` Tags checked ${ago(checked)}.`}
          </p>
        )}
      </Page>
    </>
  );
}

function Count({
  n,
  tone = "",
  kev,
}: {
  n: number;
  tone?: string;
  kev?: boolean;
}) {
  return (
    <td
      className={`text-right font-mono @max-[720px]:hidden ${n === 0 ? "text-faint" : tone}`}
    >
      {kev && (
        <span className="mr-1.5">
          <Kev />
        </span>
      )}
      {n}
    </td>
  );
}

function Row({ item }: { item: ImageListItem }) {
  const org = useOrg();
  const { scan } = item;
  const name = <ImageName image={item.image} />;
  const why =
    scan?.state === "failed" || scan?.state === "unsupported"
      ? `not scanned: ${notScanned(scan)}`
      : notScanned(scan);
  return (
    <tr className={scan ? "row-link" : ""}>
      <td className="w-full max-w-0 whitespace-normal @min-[960px]:w-3/5">
        {scan ? (
          <Link
            to="/$org/images/$id"
            params={{ org, id: String(scan.id) }}
            className="row-main block hover:underline"
          >
            {name}
          </Link>
        ) : (
          name
        )}
        <span className="mt-0.5 block text-xs text-mut @min-[960px]:hidden">
          <UsedBy uses={item.used_by ?? []} />
          {scan?.distro && (
            <span className="@max-[720px]:hidden"> · {scan.distro}</span>
          )}
        </span>
        <span className="mt-0.5 flex flex-col gap-0.5 text-xs text-mut @min-[720px]:hidden">
          {hasFindings(scan) ? (
            <>
              <span>
                <WorstCounts counts={scan} />
                {below(scan) > 0 && ` ${below(scan)} medium or low`}
                {total(scan) === 0 && "No vulnerabilities"}
                {scan.kev > 0 && <Kev />}
              </span>
              {scan.base?.moved && <UpdateCell item={item} />}
            </>
          ) : (
            <span className="wrap-anywhere">{why}</span>
          )}
        </span>
      </td>
      <td className="w-2/5 max-w-0 whitespace-normal @max-[960px]:hidden">
        <UsedBy uses={item.used_by ?? []} />
      </td>
      <td className="font-mono text-sec @max-[960px]:hidden">
        {scan?.distro || <span className="text-faint">·</span>}
      </td>
      {hasFindings(scan) ? (
        <>
          <Count n={scan.critical} tone="text-fail" kev={scan.kev > 0} />
          <Count n={scan.high} tone="text-warn" />
          <Count n={below(scan)} />
          <td className="@max-[720px]:hidden">
            <UpdateCell item={item} />
          </td>
          <td className="text-mut @max-[720px]:hidden" title={scan.scanned_at}>
            {since(scan.scanned_at)}
            {rescan(scan) && (
              <span className="text-faint"> · {rescan(scan)}</span>
            )}
          </td>
        </>
      ) : (
        <td
          colSpan={5}
          className="wrap-anywhere text-faint @max-[720px]:hidden"
        >
          {why}
        </td>
      )}
      <td className="row-go" aria-hidden>
        {scan && <Icon name="chevronRight" size={14} />}
      </td>
    </tr>
  );
}

function UpdateCell({ item }: { item: ImageListItem }) {
  const base = item.scan?.base;
  if (!base?.moved)
    return <span className="text-faint">{base ? "up to date" : "·"}</span>;
  if (!base.own)
    return (
      <span className="text-mut" title={`${base.image} has a newer image`}>
        newer base · redeploy
      </span>
    );
  const targets = updateTargets(item);
  const auto = (item.used_by ?? []).some((u) => u.live && u.auto_update);
  return (
    <span
      className="inline-flex items-center gap-2"
      title={base.latest && shortImage(`${base.image}@${base.latest}`)}
    >
      <UpdateMany small targets={targets} label="Update" />
      {auto && <span className="text-mut">auto</span>}
    </span>
  );
}
