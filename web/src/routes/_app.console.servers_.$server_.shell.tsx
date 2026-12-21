import { createFileRoute, Link, notFound } from "@tanstack/react-router";
import { ApiError, api, body } from "../api/client";
import { useAction } from "../data/mutations";
import { queries, useIsOperator, useServer } from "../data/queries";
import { TerminalSession } from "../features/shell/TerminalSession";
import { Page, PageBar, StateText } from "../ui/kit";
import { serverState } from "../ui/status";

// A root shell on one server (mock A): where you are in a line, then the
// terminal to the bottom of the window. xterm.js comes with this route's
// chunk only. /console/servers/homelab/shell
export const Route = createFileRoute("/_app/console/servers_/$server_/shell")({
  loader: async ({ context: { queryClient }, params }) => {
    try {
      await queryClient.ensureQueryData(queries.server(params.server));
    } catch (error) {
      if (error instanceof ApiError && error.status === 404) throw notFound();
      throw error;
    }
  },
  component: HostShellPage,
});

function HostShellPage() {
  const { server: name } = Route.useParams();
  const { server } = useServer(name);
  const operator = useIsOperator();
  const ticket = useAction(
    () =>
      body(
        api.POST("/api/v1/servers/{server}/shell-tickets", {
          params: { path: { server: name } },
        }),
      ),
    () => [],
  );
  const reason = !operator
    ? "Only operators open a root shell."
    : server.status !== "online"
      ? `${name} is ${server.status}.`
      : null;
  return (
    <>
      <PageBar
        parent={
          <span className="flex items-center gap-1.5">
            <Link to="/console/servers" className="hover:text-fg">
              Servers
            </Link>
            <span aria-hidden className="text-faint">
              /
            </span>
            <Link
              to="/console/servers/$server"
              params={{ server: name }}
              className="font-mono hover:text-fg"
            >
              {name}
            </Link>
          </span>
        }
        title="Shell"
        after={<StateText state={serverState(server.status)} />}
      />
      {server.shell ? (
        <Page gap="gap-3">
          <TerminalSession
            key={name}
            ticket={ticket}
            socket={`/api/v1/servers/${encodeURIComponent(name)}/shell/ws`}
            protocol="dock-shell"
            cli={`dock server shell ${name}`}
            reason={reason}
            height="h-[calc(100vh-var(--shell-top)-190px)]"
            facts={() => (
              <>
                <span>
                  root on <span className="font-mono text-sec">{name}</span>
                </span>
                {server.version && (
                  <span className="font-mono">dock {server.version}</span>
                )}
                <span>outside the dock service's sandbox</span>
              </>
            )}
            idle="Everything you type runs as root on the host. Opening it is recorded in Activity."
            ends="Ends when you leave this page, after 24 hours or when the shell is turned off."
          />
        </Page>
      ) : (
        <Page gap="gap-3">
          <p>The shell is off for {name}.</p>
          <Link
            to="/console/servers/$server"
            params={{ server: name }}
            hash="shell"
            className="btn self-start"
          >
            Shell settings
          </Link>
        </Page>
      )}
    </>
  );
}
