import { useState } from "react";
import { useAddServer } from "../../data/mutations";
import { useServers } from "../../data/queries";
import type { AddedServer, NewServer, ServerStatus } from "../../data/types";
import { Dialog } from "../../ui/Dialog";
import { until } from "../../ui/format";
import { Button, Check, CopyButton, StateText } from "../../ui/kit";
import { serverState } from "../../ui/status";
import {
  autofocus,
  Field,
  Fields,
  Footer,
  Group,
  input,
  invalid,
  nameProblem,
  toName,
  useValidation,
} from "../create/form";

const blank: NewServer = {
  name: "",
  accepts_production: false,
  accepts_non_production: true,
  builder: false,
};

const cliOf = (f: NewServer) =>
  [
    "dock server add",
    f.name || "<name>",
    f.accepts_production && "--production",
    f.accepts_non_production && "--non-production",
    f.builder && "--builder",
  ]
    .filter(Boolean)
    .join(" ");

/**
 * Add a server: a dialog for its name, the kinds it accepts and whether it
 * builds images, then, on the page itself so a stray Escape can't lose
 * them, the install command and join token (shown once), following the
 * new server from joining to online.
 */
export function AddServer({ onClose }: { onClose: () => void }) {
  const add = useAddServer();
  const servers = useServers();
  const [form, setForm] = useState(blank);
  const set = (patch: Partial<NewServer>) =>
    setForm((f) => ({ ...f, ...patch }));
  const v = useValidation();
  const problem = nameProblem(
    "server",
    form.name,
    servers
      .filter((s) => s.status !== "revoked" && s.status !== "joining")
      .map((s) => s.name),
  );
  const nameError =
    problem ?? v.required(!form.name, "Name the server, like homelab.");

  if (add.data) return <Added added={add.data} onDone={onClose} />;
  return (
    <Dialog title="Add server" onClose={onClose}>
      <form
        ref={v.form}
        noValidate
        aria-label="Add server"
        onSubmit={(e) => {
          e.preventDefault();
          if (v.check(!!form.name && !problem)) add.mutate(form);
        }}
      >
        <Fields>
          <Field label="Name" error={nameError}>
            <input
              ref={autofocus}
              placeholder="homelab"
              spellCheck={false}
              autoComplete="off"
              value={form.name}
              onChange={(e) => set({ name: toName(e.target.value) })}
              aria-invalid={!!nameError}
              className={`${input} ${invalid(nameError)}`}
            />
          </Field>
          <Group label="Accepts">
            <Check
              label="production"
              checked={form.accepts_production}
              onChange={(on) => set({ accepts_production: on })}
            />
            <Check
              label="non-production"
              checked={form.accepts_non_production}
              onChange={(on) => set({ accepts_non_production: on })}
            />
          </Group>
          <Group label="Builder">
            <Check
              label="builds images"
              checked={form.builder}
              onChange={(on) => set({ builder: on })}
            />
          </Group>
        </Fields>
        <p className="mt-3 text-xs text-mut">
          Next you get a command to run on it. All of this can change later.
        </p>
        <Footer
          submit="Add server"
          pending={add.isPending}
          problem={v.problem([!form.name && "a name"], !!problem)}
          error={add.error}
          cli={[cliOf(form)]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}

function Secret({ label, text }: { label: string; text: string }) {
  return (
    <div className="flex flex-wrap items-center gap-2.5 rounded-ctl border border-line bg-side px-3 py-2">
      <span className="w-28 shrink-0 text-xs whitespace-nowrap text-mut">
        {label}
      </span>
      <code className="min-w-0 flex-1 overflow-x-auto font-mono whitespace-nowrap">
        {text}
      </code>
      <CopyButton text={text} />
    </div>
  );
}

const waiting: Record<ServerStatus, string> = {
  joining: "Waiting for it to connect. This updates by itself.",
  online: "Connected and ready for environments.",
  offline: "It connected once and is offline now.",
  incompatible:
    "It connected, but runs a dock version this control plane can't use. Upgrade it.",
  revoked: "Its key was revoked before it was used.",
};

function Added({ added, onDone }: { added: AddedServer; onDone: () => void }) {
  const { name } = added.server;
  const status =
    useServers().find((s) => s.name === name)?.status ?? added.server.status;
  return (
    <section
      aria-labelledby="added-server"
      className="flex flex-col gap-2.5 rounded-panel border border-ok-edge bg-ok-bg/30 p-4"
    >
      <h2 id="added-server" className="text-md font-semibold">
        <span className="text-ok">✓</span> Added{" "}
        <span className="font-mono font-medium">{name}</span>
      </h2>
      <p>
        <b className="font-semibold">Run this on the new server</b>{" "}
        <span className="text-mut">
          (Debian or Ubuntu). It downloads this release, installs Docker if
          missing and joins. The join token in it works once, expires in{" "}
          {until(added.expires_at)} and is not shown again.
        </span>
      </p>
      <Secret label="Install command" text={added.command} />
      <Secret label="Join token" text={added.token} />
      <p className="text-mut">
        The new server dials this control plane at{" "}
        {(added.addrs ?? []).map((a, i) => (
          <span key={a}>
            {i > 0 && " or "}
            <code className="font-mono">{a}</code>
          </span>
        ))}
        , in that order; nothing has to reach the new server.
      </p>
      <p>
        <StateText state={serverState(status)} />{" "}
        <span className="text-mut">{waiting[status]}</span>
      </p>
      <div>
        <Button small onClick={onDone}>
          Done
        </Button>
      </div>
    </section>
  );
}
