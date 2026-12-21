import { useState } from "react";
import type { ServiceRef } from "../../data/types";
import { Act, Button, ErrorText } from "../../ui/kit";
import { OpenValue } from "../settings/OpenValue";
import {
  type Access,
  type AccessMode,
  accessCli,
  accessText,
  type SetAccess,
  useAccess,
  useSetAccess,
} from "./access";

const modes: { mode: AccessMode; label: string }[] = [
  { mode: "public", label: "Anyone" },
  { mode: "password", label: "Password" },
  { mode: "login", label: "Dock login" },
];

/**
 * Who can open the service's domains (ADR 0030), as a settings row (a
 * <dt> and <dd>) whose value opens its form. Changes apply at once.
 */
export function AccessRow({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const access = useAccess(ref);
  const [editing, setEditing] = useState(false);
  return (
    <>
      <dt>
        <span className="block text-sec">Who can open them</span>
      </dt>
      <dd>
        {!access.data ? (
          <ErrorText error={access.error} />
        ) : editing ? (
          <AccessEditor
            serviceRef={ref}
            current={access.data}
            onDone={() => setEditing(false)}
          />
        ) : (
          <OpenValue
            label="Edit who can open them"
            onOpen={() => setEditing(true)}
          >
            {accessText(access.data)}
            {access.data.mode !== "public" && (
              <span className="block text-mut">
                {note(access.data.mode, ref)}
              </span>
            )}
          </OpenValue>
        )}
      </dd>
    </>
  );
}

function note(mode: AccessMode, ref: ServiceRef) {
  switch (mode) {
    case "password":
      return "Visitors type the username and password; scripts can too.";
    case "login":
      return `Members who can read ${ref.environment} sign in to Dock; the app gets their email in X-Dock-User.`;
    default:
      return "No sign-in, on every domain.";
  }
}

function AccessEditor({
  serviceRef: ref,
  current,
  onDone,
}: {
  serviceRef: ServiceRef;
  current: Access;
  onDone: () => void;
}) {
  const set = useSetAccess(ref);
  const [mode, setMode] = useState(current.mode);
  const [username, setUsername] = useState(current.username ?? "");
  const [password, setPassword] = useState("");
  const keeps = current.mode === "password" && password === "";
  const req: SetAccess =
    mode === "password"
      ? { mode, username: username.trim(), ...(password && { password }) }
      : { mode };
  const changed =
    mode !== current.mode ||
    (mode === "password" &&
      (password !== "" || req.username !== current.username));
  const ready =
    mode !== "password" ||
    (req.username !== "" && (keeps || password.length >= 12));
  return (
    <form
      aria-label="Who can open the service's domains"
      className="flex flex-col gap-3"
      onKeyDown={(e) => e.key === "Escape" && onDone()}
      onSubmit={(e) => {
        e.preventDefault();
        set.mutate(req, { onSuccess: onDone });
      }}
    >
      <div className="flex flex-wrap gap-x-[18px] gap-y-1.5">
        {modes.map((m) => (
          <label key={m.mode} className="flex items-center gap-1.5">
            <input
              type="radio"
              name="access"
              checked={mode === m.mode}
              onChange={() => setMode(m.mode)}
            />
            {m.label}
          </label>
        ))}
      </div>
      <p className="text-mut">{note(mode, ref)}</p>
      <div className="flex flex-wrap items-center gap-2.5">
        {mode === "password" && (
          <>
            <input
              aria-label="Username"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              placeholder="username"
              maxLength={64}
              autoComplete="off"
              className="field w-[150px] font-mono"
            />
            <input
              aria-label="Password"
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder={
                current.mode === "password"
                  ? "empty keeps the current one"
                  : "password, 12+ characters"
              }
              maxLength={72}
              autoComplete="new-password"
              className="field w-[220px]"
            />
          </>
        )}
        <Act
          small
          primary
          type="submit"
          cli={accessCli(ref, req)}
          disabled={!ready || !changed || set.isPending}
        >
          {mode === "public" ? "Open to anyone" : "Protect"}
        </Act>
        <Button small onClick={onDone}>
          Cancel
        </Button>
        <span className="text-xs text-mut">Applies at once.</span>
        <ErrorText error={set.error} />
      </div>
    </form>
  );
}
