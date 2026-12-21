import { createFileRoute, Link } from "@tanstack/react-router";
import { useSignInMethods } from "../features/sso/data";

// who has no account and no open invite (ADR 0065). They aren't signed
type Search = { provider?: string; email?: string };

const emailShape = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

export const Route = createFileRoute("/invite-only")({
  validateSearch: (search: Record<string, unknown>): Search => ({
    provider: typeof search.provider === "string" ? search.provider : undefined,
    email: typeof search.email === "string" ? search.email : undefined,
  }),
  component: InviteOnly,
});

function InviteOnly() {
  const { provider, email } = Route.useSearch();
  const methods = useSignInMethods();
  const label = methods.data?.providers?.find(
    (p) => p.name === provider,
  )?.label;
  const who =
    email && email.length <= 254 && emailShape.test(email) ? email : undefined;
  return (
    <div className="flex min-h-screen flex-col items-center px-4 pt-[16vh] pb-10">
      <main className="flex w-full max-w-[420px] flex-col gap-[22px]">
        <div className="flex flex-col gap-1">
          <span className="font-mono text-lg font-bold">dock</span>
          <h1 className="text-xl font-semibold">This Dock is invite only</h1>
          <span className="font-mono text-xs text-mut">
            {window.location.host}
          </span>
        </div>
        <p>
          You're signed in with {label ?? "your identity provider"}
          {who && (
            <>
              {" "}
              as <span className="font-mono">{who}</span>
            </>
          )}
          , but you have no account here and no open invite.
        </p>
        <p className="text-sec">
          Ask an admin of the organization you're joining to invite{" "}
          {who ? <span className="font-mono">{who}</span> : "you"}, then open
          the link they send.
        </p>
        <div>
          <Link to="/login" className="btn">
            Back to sign in
          </Link>
        </div>
      </main>
    </div>
  );
}
