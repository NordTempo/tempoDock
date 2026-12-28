import type { Filter } from "./loaders";

/**
 * The filters a page with its own device tabs asks for: the shared ones it
 * records, then the tab's device unless a filter names one already.
 */
export function deviceFilters(
  filters: readonly Filter[],
  dimensions: readonly string[],
  tab?: string,
): { filters: Filter[]; byFilter: boolean } {
  const usable = filters.filter((f) => dimensions.includes(f.dimension));
  const byFilter = usable.some((f) => f.dimension === "device");
  return {
    filters:
      tab && !byFilter
        ? [...usable, { dimension: "device", op: "is", value: tab }]
        : usable,
    byFilter,
  };
}
