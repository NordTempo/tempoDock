import { useMatchRoute } from "@tanstack/react-router";
import { serviceTabs } from "./tabs";

/** The service tab the address is on; Overview anywhere else. */
export function useServiceTab() {
  const matchRoute = useMatchRoute();
  return (
    serviceTabs.find(
      (t) => t.label !== "Overview" && matchRoute({ to: t.to, fuzzy: true }),
    ) ?? serviceTabs[0]
  );
}
