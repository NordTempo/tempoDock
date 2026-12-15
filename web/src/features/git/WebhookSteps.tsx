import type { ReactNode } from "react";
import { CopyButton } from "../../ui/kit";
import { type GitConnection, repoURL } from "./api";

/**
 * What to set on the repository's host for a new webhook connection:
 * where to add the webhook (a link to that page) and its fields, in the
 * host's own words. The secret shows only when given (it comes once).
 */
export function WebhookSteps({
  conn,
  secret,
}: {
  conn: GitConnection;
  secret?: string;
}) {
  const url = conn.webhook_url ? (
    <Copyable text={conn.webhook_url} />
  ) : (
    <span className="text-warn">none yet: set Dock's public address first</span>
  );
  const json = <span className="font-mono">application/json</span>;
  const steps: Record<
    GitConnection["provider"],
    { href: string; where: string; fields: Array<[string, ReactNode]> }
  > = {
    github: {
      href: `${repoURL(conn)}/settings/hooks/new`,
      where: "Settings › Webhooks › Add webhook",
      fields: [
        ["Payload URL", url],
        ["Content type", json],
        ["Secret", secret && <Copyable text={secret} />],
        ["Events", "Pushes and pull requests"],
      ],
    },
    gitlab: {
      href: `${repoURL(conn)}/-/hooks`,
      where: "Settings › Webhooks › Add new webhook",
      fields: [
        ["URL", url],
        ["Secret token", secret && <Copyable text={secret} />],
        ["Trigger", "Push events"],
        ["SSL verification", "On"],
      ],
    },
    gitea: {
      href: `${repoURL(conn)}/settings/hooks`,
      where: "Settings › Webhooks › Add webhook › Gitea (Forgejo on Forgejo)",
      fields: [
        ["Target URL", url],
        ["Content type", json],
        ["Secret", secret && <Copyable text={secret} />],
        ["Trigger on", "Push events"],
      ],
    },
  };
  const step = steps[conn.provider];
  return (
    <>
      <span>
        On{" "}
        {conn.provider === "github"
          ? "GitHub"
          : conn.host.replace(/^https?:\/\//, "")}
        , open{" "}
        <a href={step.href} target="_blank" rel="noreferrer">
          {conn.repo} › {step.where}
        </a>{" "}
        and set:
      </span>
      <dl className="props">
        {step.fields
          .filter(([, v]) => v)
          .map(([label, value]) => (
            <Field key={label} label={label}>
              {value}
            </Field>
          ))}
      </dl>
    </>
  );
}

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <>
      <dt>{label}</dt>
      <dd>{children}</dd>
    </>
  );
}

function Copyable({ text }: { text: string }) {
  return (
    <span className="inline-flex flex-wrap items-baseline gap-2">
      <span className="break-all font-mono">{text}</span>
      <CopyButton text={text} />
    </span>
  );
}
