import { useState } from "react";
import { Act, Button, CopyButton, ErrorText } from "../../ui/kit";
import { useValidation } from "../create/form";
import {
  type AlertScope,
  type NewAlertChannel,
  type Severity,
  scopeFlag,
  useCreateAlertChannel,
} from "./data";

type Kind = NewAlertChannel["kind"];

const kinds: Array<{ kind: Kind; note: string }> = [
  { kind: "webhook", note: "JSON, signed with HMAC-SHA256" },
  { kind: "slack", note: "a Slack-compatible incoming webhook" },
  { kind: "discord", note: "a Discord webhook, mentions off" },
  { kind: "pushover", note: "push to phones, critical at high priority" },
  { kind: "email", note: "through Dock's email server" },
];

// Where each URL-based kind's webhook usually lives.
const urlPlaceholders: Partial<Record<Kind, string>> = {
  webhook: "https://hooks.example.com/dock",
  slack: "https://hooks.slack.com/services/…",
  discord: "https://discord.com/api/webhooks/…",
};

/**
 * Adds an alert channel to a scope: inline under Settings, Alerts (and
 * the console's Alerts), and in a dialog from the setup hint
 * (SetupHint.tsx). A webhook's generated signing secret, or why the new
 * channel can't send yet, replaces the form until closed.
 */
export function AddChannel({
  scope,
  onClose,
  dialog,
}: {
  scope: AlertScope;
  onClose: () => void;
  /** In a Dialog, which draws its own frame: no rule above. */
  dialog?: boolean;
}) {
  const rule = dialog ? "" : "border-t border-line pt-3.5";
  const create = useCreateAlertChannel(scope);
  const [name, setName] = useState("");
  const v = useValidation();
  const nameError = v.required(!name.trim(), "Name the channel, like ops.");
  const [kind, setKind] = useState<Kind>("slack");
  const [url, setUrl] = useState("");
  // A webhook's own signing secret; one is generated when left empty.
  const [signing, setSigning] = useState("");
  const [severity, setSeverity] = useState<Severity>("warning");
  const [hours, setHours] = useState("4");
  // An email channel's recipients, comma separated.
  const [to, setTo] = useState("");
  // A Pushover channel's user (or group) key and application token.
  const [user, setUser] = useState("");
  const [token, setToken] = useState("");
  const [secret, setSecret] = useState<string>();
  // Why the new channel can't send yet: email while it isn't set up.
  const [warning, setWarning] = useState<string>();

  if (warning) {
    return (
      <div className={`flex max-w-[760px] flex-col gap-2.5 ${rule}`}>
        <p role="status" className="text-warn">
          {warning}
        </p>
        <div>
          <Button small onClick={onClose}>
            OK
          </Button>
        </div>
      </div>
    );
  }
  if (secret) {
    return (
      <div className="flex max-w-[760px] flex-col gap-2.5 rounded-panel border border-ok-edge bg-ok-bg/30 p-4">
        <p>
          <b className="font-semibold">Copy the signing secret now.</b>{" "}
          <span className="text-mut">
            It is shown only once. Check each delivery's Dock-Signature header
            with it.
          </span>
        </p>
        <div className="flex flex-wrap items-center gap-2.5 rounded-ctl border border-line bg-side px-3 py-2.5">
          <code className="min-w-0 flex-1 overflow-x-auto font-mono whitespace-nowrap">
            {secret}
          </code>
          <CopyButton text={secret} primary />
        </div>
        <div>
          <Button small onClick={onClose}>
            I've saved it
          </Button>
        </div>
      </div>
    );
  }

  const cli = [
    `dock alerts channel add ${name.trim() || "<name>"}${scopeFlag(scope)}`,
    kind === "email"
      ? `--email ${to.replace(/\s/g, "") || "<to>"}`
      : kind === "pushover"
        ? "--pushover <user key> --pushover-token -"
        : `--${kind} -`,
    kind === "webhook" && signing && "--secret …",
    severity === "critical" && "--min-severity critical",
    hours !== "4" && `--renotify ${Number(hours) || 0}h`,
  ]
    .filter(Boolean)
    .join(" ");
  return (
    <form
      ref={v.form}
      aria-label="Add channel"
      className={`flex max-w-[760px] flex-col gap-3.5 ${rule}`}
      // In a Dialog, Esc is the dialog's.
      onKeyDown={(e) => !dialog && e.key === "Escape" && onClose()}
      onSubmit={(e) => {
        e.preventDefault();
        if (!v.check(!!name.trim())) return;
        const input: NewAlertChannel = {
          name: name.trim(),
          kind,
          min_severity: severity,
          renotify_minutes: Math.round(Number(hours || 0) * 60),
        };
        if (kind === "email") {
          input.to = to
            .split(",")
            .map((s) => s.trim())
            .filter(Boolean);
        } else if (kind === "pushover") {
          input.user = user.trim();
          input.token = token.trim();
        } else {
          input.url = url.trim();
          if (kind === "webhook" && signing) input.secret = signing;
        }
        create.mutate(input, {
          onSuccess: (created) =>
            created.secret
              ? setSecret(created.secret)
              : created.warning
                ? setWarning(created.warning)
                : onClose(),
        });
      }}
    >
      <div className="flex flex-wrap gap-3">
        <label className="flex flex-[1_1_180px] flex-col gap-1.5">
          <span>Name</span>
          <input
            // biome-ignore lint/a11y/noAutofocus: the form opens on request
            autoFocus
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="ops"
            aria-invalid={!!nameError}
            className={`field font-mono ${nameError ? "border-fail" : ""}`}
          />
          {nameError && (
            <span role="alert" className="text-xs text-fail">
              {nameError}
            </span>
          )}
        </label>
        <label className="flex flex-[1_1_180px] flex-col gap-1.5">
          <span>Sends</span>
          <select
            value={severity}
            onChange={(e) => setSeverity(e.target.value as Severity)}
            className="py-[7px] text-sm"
          >
            <option value="warning">warning and critical</option>
            <option value="critical">critical only</option>
          </select>
        </label>
        <label className="flex flex-[1_1_180px] flex-col gap-1.5">
          <span>
            Remind every <span className="text-mut">hours, 0 never</span>
          </span>
          <input
            type="number"
            min={0}
            step="any"
            value={hours}
            onChange={(e) => setHours(e.target.value)}
            className="field font-mono"
          />
        </label>
      </div>
      <fieldset>
        <legend className="mb-1.5">Kind</legend>
        <div className="flex flex-col gap-1.5">
          {kinds.map((k) => (
            <label key={k.kind} className="flex items-baseline gap-2">
              <input
                type="radio"
                name="kind"
                checked={kind === k.kind}
                onChange={() => setKind(k.kind)}
              />
              <span>
                <b className="font-medium">{k.kind}</b>{" "}
                <span className="text-mut">{k.note}</span>
              </span>
            </label>
          ))}
        </div>
      </fieldset>
      {kind === "email" ? (
        <label className="flex flex-col gap-1.5">
          <span>
            To{" "}
            <span className="text-mut">
              comma separated; Dock's email server sends, set up by an operator
            </span>
          </span>
          <input
            value={to}
            onChange={(e) => setTo(e.target.value)}
            placeholder="ops@example.com, oncall@example.com"
            className="field font-mono"
          />
        </label>
      ) : kind === "pushover" ? (
        <div className="flex flex-wrap gap-3">
          <label className="flex flex-[1_1_280px] flex-col gap-1.5">
            <span>
              User key{" "}
              <span className="text-mut">
                yours or a group's, from pushover.net
              </span>
            </span>
            <input
              type="password"
              autoComplete="new-password"
              value={user}
              onChange={(e) => setUser(e.target.value)}
              className="field font-mono"
            />
          </label>
          <label className="flex flex-[1_1_280px] flex-col gap-1.5">
            <span>
              API token{" "}
              <span className="text-mut">
                of an application at pushover.net/apps
              </span>
            </span>
            <input
              type="password"
              autoComplete="new-password"
              value={token}
              onChange={(e) => setToken(e.target.value)}
              className="field font-mono"
            />
          </label>
        </div>
      ) : (
        <label className="flex flex-col gap-1.5">
          <span>
            URL <span className="text-mut">stored encrypted, never shown</span>
          </span>
          <input
            autoComplete="off"
            value={url}
            onChange={(e) => setUrl(e.target.value)}
            placeholder={urlPlaceholders[kind]}
            className="field font-mono"
          />
        </label>
      )}
      {kind === "webhook" && (
        <label className="flex flex-col gap-1.5">
          <span>
            Signing secret{" "}
            <span className="text-mut">
              optional, generated and shown once when empty
            </span>
          </span>
          <input
            type="password"
            autoComplete="new-password"
            value={signing}
            onChange={(e) => setSigning(e.target.value)}
            className="field font-mono"
          />
        </label>
      )}
      <div className="flex flex-wrap items-center gap-2.5">
        <Act primary type="submit" cli={cli} disabled={create.isPending}>
          Add channel
        </Act>
        <Button onClick={onClose}>Cancel</Button>
        <span className="text-xs text-fail">
          {v.problem([!name.trim() && "a name"])}
        </span>
        <ErrorText error={create.error} />
      </div>
    </form>
  );
}
