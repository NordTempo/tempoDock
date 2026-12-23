import type { UseMutationResult } from "@tanstack/react-query";
import type { FitAddon } from "@xterm/addon-fit";
import type { Terminal } from "@xterm/xterm";
import { type ReactNode, useId, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { clock } from "../../ui/format";
import { useMountEffect } from "../../ui/hooks";
import { Act, Button, ErrorText } from "../../ui/kit";
import { Frame, FrameReader, frame, resizeFrame } from "./frames";

type End = { exit_code?: number; error?: string };

type Session =
  | { at: "idle" }
  | { at: "connecting" }
  | { at: "open"; since: string }
  | { at: "ended"; end: End | null; byYou: boolean };

/**
 * A terminal connected to a shell over the console's WebSocket: the shell
 * on a service's Run and a server's root shell. Nothing connects until
 * Connect, or at once with `connectNow`: it asks for a single-use ticket
 * (`ticket`, a CSRF-guarded call that checks who may), then opens `socket`
 * with `protocol` and the ticket as subprotocols; the socket carries
 * runframe frames. xterm.js loads with it. Unmounting closes the session.
 */
export function TerminalSession<T extends { ticket: string }>({
  ticket: getTicket,
  socket: path,
  protocol,
  cli,
  reason,
  facts,
  idle,
  ends,
  height,
  connectNow,
}: {
  ticket: UseMutationResult<T, Error, unknown>;
  /** The WebSocket's path, from the console's origin. */
  socket: string;
  protocol: string;
  cli: string;
  /** Why Connect is disabled, if it is. */
  reason?: string | null;
  /** The line above the terminal, given the last ticket. */
  facts: (ticket: T | null) => ReactNode;
  /** Said with Connect, in the empty terminal. */
  idle: ReactNode;
  /** When an open session ends, said below it while connected. */
  ends: string;
  /** The terminal's height class. */
  height: string;
  /** Connect without the press, when one just asked for the shell. */
  connectNow?: boolean;
}) {
  const box = useRef<HTMLDivElement>(null);
  const term = useRef<{ t: Terminal; fit: FitAddon } | null>(null);
  const socket = useRef<WebSocket | null>(null);
  const [session, setSession] = useState<Session>({ at: "idle" });
  const [ticket, setTicket] = useState<T | null>(null);
  const [ready, setReady] = useState(false);
  const [loadFailed, setLoadFailed] = useState(false);
  const attempt = useRef(0);
  const connectId = useId();
  const leaving = useRef(false);

  useMountEffect(() => {
    let gone = false;
    let cleanup = () => {};
    void Promise.all([
      import("@xterm/xterm"),
      import("@xterm/addon-fit"),
      import("@xterm/xterm/css/xterm.css"),
    ])
      .catch(() => {
        if (!gone) setLoadFailed(true);
        return null;
      })
      .then((mods) => {
        if (!mods) return;
        const [{ Terminal }, { FitAddon }] = mods;
        if (gone || !box.current) return;
        const t = new Terminal({
          cursorBlink: false,
          fontFamily: '"JetBrains Mono", ui-monospace, monospace',
          fontSize: 13,
          lineHeight: 1.25,
          scrollback: 5000,
          theme: {
            background: "#000000",
            foreground: "#e4e4e7",
            cursor: "#e4e4e7",
            selectionBackground: "#2c2c30",
          },
        });
        const fit = new FitAddon();
        t.loadAddon(fit);
        t.open(box.current);
        fit.fit();
        term.current = { t, fit };
        flushSync(() => setReady(true));
        if (connectNow && !reason) void connect();
        else document.getElementById(connectId)?.focus();
        const seen = new ResizeObserver(() => fit.fit());
        seen.observe(box.current);
        const send = (data: ReturnType<typeof frame>) => {
          const ws = socket.current;
          if (ws?.readyState === WebSocket.OPEN) ws.send(data);
        };
        const input = t.onData((d) =>
          send(frame(Frame.stdin, new TextEncoder().encode(d))),
        );
        const resized = t.onResize(({ cols, rows }) =>
          send(resizeFrame(cols, rows)),
        );
        cleanup = () => {
          seen.disconnect();
          input.dispose();
          resized.dispose();
          t.dispose();
          term.current = null;
        };
      });
    return () => {
      gone = true;
      attempt.current++;
      socket.current?.close();
      cleanup();
    };
  });

  const connect = async () => {
    const tt = term.current;
    if (!tt) return;
    const mine = ++attempt.current;
    setSession({ at: "connecting" });
    let tk: T;
    try {
      tk = await getTicket.mutateAsync(undefined);
    } catch {
      if (attempt.current !== mine) return;
      flushSync(() => setSession({ at: "idle" }));
      document.getElementById(connectId)?.focus();
      return;
    }
    if (attempt.current !== mine) return;
    setTicket(tk);
    tt.t.reset();
    const url = new URL(path, window.location.href);
    url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
    url.searchParams.set("cols", String(tt.t.cols));
    url.searchParams.set("rows", String(tt.t.rows));
    const ws = new WebSocket(url, [protocol, tk.ticket]);
    ws.binaryType = "arraybuffer";
    socket.current = ws;
    const reader = new FrameReader();
    let end: End | null = null;
    leaving.current = false;
    ws.onopen = () => {
      ws.send(resizeFrame(tt.t.cols, tt.t.rows));
      setSession({ at: "open", since: new Date().toISOString() });
      tt.t.focus();
    };
    ws.onmessage = (e) => {
      if (!(e.data instanceof ArrayBuffer)) return;
      for (const f of reader.push(new Uint8Array(e.data))) {
        if (f.type === Frame.stdout || f.type === Frame.stderr) {
          tt.t.write(f.payload);
        } else if (f.type === Frame.exit) {
          end = JSON.parse(new TextDecoder().decode(f.payload)) as End;
        }
      }
    };
    ws.onclose = () => {
      if (socket.current === ws) socket.current = null;
      setSession({ at: "ended", end, byYou: leaving.current });
    };
  };

  const open = session.at === "open" || session.at === "connecting";
  const connectButton = (
    <Act
      primary
      id={connectId}
      cli={cli}
      disabled={!!reason || !ready}
      reason={reason ?? undefined}
      onClick={connect}
    >
      {session.at === "ended" ? "Reconnect" : "Connect"}
    </Act>
  );
  return (
    <div className="flex flex-col gap-2.5">
      <div className="flex min-h-[30px] flex-wrap items-center gap-x-4 gap-y-2 text-mut">
        {facts(ticket)}
        <span className="flex-1" />
        {open ? (
          <Button
            danger
            onClick={() => {
              leaving.current = true;
              attempt.current++;
              if (socket.current) socket.current.close();
              else setSession({ at: "ended", end: null, byYou: true });
            }}
          >
            Disconnect
          </Button>
        ) : (
          session.at === "ended" && connectButton
        )}
      </div>
      <div className="relative">
        <div
          ref={box}
          className={`${height} min-h-[320px] overflow-hidden rounded-lg border border-line bg-page p-2`}
        />
        {session.at === "idle" && (
          <div className="absolute inset-px flex flex-col items-center justify-center gap-3 rounded-lg bg-page p-5 text-center">
            <p className="max-w-[52ch]">{idle}</p>
            {connectButton}
          </div>
        )}
      </div>
      <div className="flex flex-wrap gap-x-4 text-mut">
        <SessionLine session={session} ends={ends} />
        <ErrorText error={getTicket.error} />
        {loadFailed && (
          <span role="alert" className="text-fail">
            The terminal didn't load.{" "}
            <Button small onClick={() => window.location.reload()}>
              Reload
            </Button>
          </span>
        )}
      </div>
    </div>
  );
}

function SessionLine({ session, ends }: { session: Session; ends: string }) {
  switch (session.at) {
    case "idle":
      return null;
    case "connecting":
      return <span>Connecting</span>;
    case "open":
      return (
        <span>
          Connected at {clock(session.since)}. {ends}
        </span>
      );
    case "ended": {
      const e = session.end;
      if (e?.exit_code !== undefined)
        return <span>Session ended, exit code {e.exit_code}.</span>;
      if (e?.error) return <span className="text-fail">{e.error}</span>;
      return (
        <span>{session.byYou ? "Disconnected." : "The connection ended."}</span>
      );
    }
  }
}
