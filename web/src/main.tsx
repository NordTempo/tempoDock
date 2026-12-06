import {
  MutationCache,
  QueryCache,
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { createRouter, RouterProvider } from "@tanstack/react-router";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { isUnauthorized } from "./api/client";
import { signedOut } from "./data/mutations";
import { routeTree } from "./routeTree.gen";
import { rememberProject } from "./shell/location";
import { ReauthHost } from "./ui/ReauthHost";
import { NotFound, RouteError } from "./ui/RouteStates";
import "./index.css";

function onError(error: unknown) {
  const { pathname, href } = router.state.location;
  if (isUnauthorized(error) && pathname !== "/login") {
    signedOut(queryClient, router, href);
  }
}

const queryClient = new QueryClient({
  queryCache: new QueryCache({ onError }),
  mutationCache: new MutationCache({ onError }),
  defaultOptions: {
    queries: { staleTime: 30_000, refetchOnWindowFocus: false },
  },
});

const router = createRouter({
  routeTree,
  context: { queryClient },
  defaultPreloadStaleTime: 0,
  defaultPreload: "intent",
  defaultErrorComponent: RouteError,
  defaultNotFoundComponent: NotFound,
});

router.subscribe("onResolved", () => {
  for (const match of router.state.matches) {
    if (
      match.routeId.startsWith("/_app/$org/$project/") &&
      "project" in match.params
    ) {
      rememberProject(match.params.project);
      return;
    }
  }
});

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}

const root = document.getElementById("root");
if (!root) throw new Error("#root is missing from index.html");

createRoot(root).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
      <ReauthHost />
    </QueryClientProvider>
  </StrictMode>,
);
