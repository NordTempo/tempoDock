import { createFileRoute, redirect } from "@tanstack/react-router";

// A release's old address, which the GitHub action still prints.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/history/$number",
)({
  beforeLoad: ({ params, location }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/releases/$number",
      params,
      hash: location.hash,
      replace: true,
    });
  },
});
