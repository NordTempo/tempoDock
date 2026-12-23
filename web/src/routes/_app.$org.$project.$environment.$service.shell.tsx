import { createFileRoute, redirect } from "@tanstack/react-router";

// The shell's own address, for G X, the palette and links: Run with the
// shell open.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/shell",
)({
  beforeLoad: ({ params }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/run",
      params,
      search: { shell: true },
      replace: true,
    });
  },
});
