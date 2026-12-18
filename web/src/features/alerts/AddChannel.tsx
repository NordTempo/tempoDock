import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Act, Button, CopyButton, ErrorText } from "../../ui/kit";
import { useValidation } from "../create/form";
import {
  type AlertScope,
  alertQueries,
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
  { kind: "telegram", note: "a bot's message to a chat, group or channel" },
  { kind: "ntfy", note: "an ntfy topic, critical at high priority" },
  { kind: "email", note: "through Dock's email server" },
  { kind: "phone", note: "the members' phones, through Dock's app" },
];

const urlPlaceholders: Partial<Record<Kind, string>> = {
  webhook: "https://hooks.example.com/dock",
  slack: "https://hooks.slack.com/services/…",
  discord: "https://discord.com/api/webhooks/…",
  ntfy: "https://ntfy.sh/your-topic",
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
  const channels = useQuery(alertQueries.channels(scope)).data ?? [];
  const phones = channels.filter((c) => c.kind === "phone");
  const create = useCreateAlertChannel(scope);
  const [name, setName] = useState("");
  const v = useValidation();
  const nameError = v.required(!name.trim(), "Name the channel, like ops.");
  const [kind, setKind] = useState<Kind>("slack");
  const [url, setUrl] = useState("");
  const [signing, setSigning] = useState("");
  const [severity, setSeverity] = useState<Severity>("warning");
  const [errors, setErrors] = useState(false);
  const [hours, setHours] = useState("4");
  const [to, setTo] = useState("");
  const [user, setUser] = useState("");
  const [chat, setChat] = useState("");
  const [token, setToken] = useState("");
  const [secret, setSecret] = useState<string>();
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
        : kind === "telegram"
          ? `--telegram ${chat.trim() || "<chat>"} --telegram-token -`
          : kind === "phone"
            ? "--phones"
            : kind === "ntfy" && token
              ? "--ntfy <topic url> --ntfy-token -"
              : `--${kind} -`,
    kind === "webhook" && signing && "--secret …",
    severity === "critical" && "--min-severity critical",
    errors && "--errors",
    hours !== "4" && `--renotify ${Number(hours) || 0}h`,
  ]
    .filter(Boolean)
    .join(" ");
  return (
    <form
      ref={v.form}
      aria-label="Add channel"
      className={`flex max-w-[760px] flex-col gap-3.5 ${rule}`}
      onKeyDown={(e) => !dialog && e.key === "Escape" && onClose()}
      onSubmit={(e) => {
        e.preventDefault();
        if (!v.check(!!name.trim())) return;
        const input: NewAlertChannel = {
          name: name.trim(),
          kind,
          min_severity: severity,
          renotify_minutes: Math.round(Number(hours || 0) * 60),
          errors,
        };
        if (kind === "email") {
          input.to = to
            .split(",")
            .map((s) => s.trim())
            .filter(Boolean);
        } else if (kind === "pushover") {
          input.user = user.trim();
          input.token = token.trim();
        } else if (kind === "telegram") {
          input.chat = chat.trim();
          input.token = token.trim();
        } else if (kind !== "phone") {
          input.url = url.trim();
          if (kind === "webhook" && signing) input.secret = signing;
          if (kind === "ntfy" && token.trim()) input.token = token.trim();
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
      {scope === "org" && (
        <label className="flex items-center gap-2">
          <input
            type="checkbox"
            checked={errors}
            onChange={(e) => setErrors(e.target.checked)}
          />
          Error alerts too{" "}
          <span className="text-mut">new, back and spiking errors</span>
        </label>
      )}
      <fieldset>
        <legend className="mb-1.5">Kind</legend>
        <div className="flex flex-col gap-1.5">
          {kinds
            .filter((k) => scope === "org" || k.kind !== "phone")
            .map((k) => (
              <label key={k.kind} className="flex items-baseline gap-2">
                <input
                  type="radio"
                  name="kind"
                  checked={kind === k.kind}
                  onChange={() => {
                    setKind(k.kind);
                    setToken("");
                    if (k.kind === "phone" && phones.length) {
                      setSeverity("critical");
                      setHours("1");
                    }
                  }}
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
      ) : kind === "phone" ? (
        <p>
          {phones.length ? (
            <>
              <span className="font-mono">
                {phones.map((c) => c.name).join(", ")}
              </span>{" "}
              <span className="text-mut">
                already pushes{" "}
                {phones.every((c) => c.min_severity === "critical")
                  ? "critical alerts"
                  : "warning and up"}{" "}
                to these phones, so a second one is for another rule, like
                critical alerts with reminders.
              </span>
            </>
          ) : (
            <span className="text-mut">
              Every phone signed in to this organization with Dock's app. Each
              person gets only the alerts they can see.
            </span>
          )}
        </p>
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
      ) : kind === "telegram" ? (
        <div className="flex flex-wrap gap-3">
          <label className="flex flex-[1_1_280px] flex-col gap-1.5">
            <span>
              Chat{" "}
              <span className="text-mut">
                its ID, -100… for groups, or a channel's @name
              </span>
            </span>
            <input
              autoComplete="off"
              value={chat}
              onChange={(e) => setChat(e.target.value)}
              placeholder="-1001234567890"
              className="field font-mono"
            />
          </label>
          <label className="flex flex-[1_1_280px] flex-col gap-1.5">
            <span>
              Bot token{" "}
              <span className="text-mut">
                from @BotFather; add the bot to the chat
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
      {kind === "ntfy" && (
        <label className="flex flex-col gap-1.5">
          <span>
            Access token{" "}
            <span className="text-mut">optional, for a protected topic</span>
          </span>
          <input
            type="password"
            autoComplete="new-password"
            value={token}
            onChange={(e) => setToken(e.target.value)}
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
