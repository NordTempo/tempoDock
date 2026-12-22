import { useMatchRoute } from "@tanstack/react-router";
import { monitorViews } from "../monitor/views";
import { type ServicePlace, serviceTabs } from "./tabs";

const views = monitorViews.slice(1);

/** The service tab, or Monitor's view, the address is on; Overview anywhere else. */
export function useServicePlace(): ServicePlace {
  const matchRoute = useMatchRoute();
  return (
    [...views, ...serviceTabs.slice(1)].find((t) =>
      matchRoute({ to: t.to, fuzzy: true }),
    ) ?? serviceTabs[0]
  );
}
