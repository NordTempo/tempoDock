import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useRef, useState } from "react";
import { currentOrg } from "../../api/client";
import type { Sent } from "../../api/upload";
import { keys } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { Dialog } from "../../ui/Dialog";
import { size } from "../../ui/format";
import { useMountEffect } from "../../ui/hooks";
import { Button, DialogFoot, ErrorText } from "../../ui/kit";
import {
  type DumpImport,
  type Engine,
  formatTitle,
  type Sniffed,
  sniffDump,
  takes,
  uploadDump,
} from "./importDump";

type Phase =
  | { step: "choose" }
  | { step: "importing"; sent: Sent }
  | { step: "done"; result: DumpImport }
  | { step: "failed"; error: Error };

const loads: Record<Engine, (db: string) => string> = {
  postgres: () =>
    "Postgres loads it in one transaction: if anything fails, nothing changes. Apps wait for it to finish. The dump's owners and grants are left out.",
  mysql: (db) =>
    `It loads into the running server. If it fails partway, restore the snapshot to put back what ${db} held.`,
  mongodb: (db) =>
    `It loads into the running server. If it fails partway, restore the snapshot to put back what ${db} held.`,
  redis: (db) =>
    `${db} stops while the file is written into its volume, then starts again.`,
  libsql: () =>
    "It loads in one transaction: if anything fails, nothing changes.",
};

/**
 * Import a dump into a template database (ADR 2026-12-16-import-a-dump):
 * pick or drop a file, see what it is and what happens (everything the
 * database holds is replaced, after a snapshot), type the database's name,
 * then follow the upload, which is the import's progress since the server
 * reads it as fast as the database loads it. Closing cancels it. Opened
 * from the Backups section, or with a file from the Data tab's drop zone.
 * Loaded when it opens.
 */
export default function ImportDialog({
  serviceRef: ref,
  engine,
  org,
  file: dropped,
  onClose,
}: {
  serviceRef: ServiceRef;
  /** The organization of the page it opens on: the import goes there or nowhere. */
  org: string;
  engine: Engine;
  file?: File;
  onClose: () => void;
}) {
  const db = ref.service;
  const qc = useQueryClient();
  const [file, setFile] = useState<File | undefined>(dropped);
  const [sniffed, setSniffed] = useState<Sniffed>();
  const [typed, setTyped] = useState("");
  const [phase, setPhase] = useState<Phase>({ step: "choose" });
  const [over, setOver] = useState(false);
  const abort = useRef<AbortController>(null);
  const picker = useRef<HTMLInputElement>(null);
  const picked = useRef<File>(undefined);

  const pick = (f: File | undefined) => {
    picked.current = f;
    setFile(f);
    setSniffed(undefined);
    setPhase({ step: "choose" });
    if (!f) return;
    const settle = (s: Sniffed) => {
      if (picked.current === f) setSniffed(s);
    };
    sniffDump(f, engine).then(settle, () => settle({}));
  };
  useMountEffect(() => {
    if (dropped) pick(dropped);
    return () => abort.current?.abort();
  });

  const importing = phase.step === "importing";
  const close = () => {
    abort.current?.abort();
    onClose();
  };
  const confirmed = typed.trim() === db;
  const ready = !!file && !!sniffed && !sniffed.problem && confirmed;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!file || !ready || importing) return;
    if (currentOrg() !== org) return close();
    const ctl = new AbortController();
    abort.current = ctl;
    const refresh = () => {
      for (const queryKey of [keys.service(ref), keys.data(ref), ["audit"]])
        qc.invalidateQueries({ queryKey });
    };
    setPhase({ step: "importing", sent: { loaded: 0, total: file.size } });
    uploadDump(
      ref,
      org,
      file,
      (sent) => setPhase({ step: "importing", sent }),
      ctl.signal,
    ).then(
      (result) => {
        setPhase({ step: "done", result });
        refresh();
      },
      (error: Error) => {
        if (error.name === "AbortError") return;
        setPhase({ step: "failed", error });
        refresh();
      },
    );
  };

  const cli = `dock db import ${file?.name ?? "<file>"} -s ${db} -e ${ref.environment}`;

  if (phase.step === "done") {
    const r = phase.result;
    return (
      <Dialog title={`Imported into ${db}`} onClose={onClose}>
        <div className="flex flex-col gap-3">
          <p>
            <span className="text-ok">Imported</span> {r.file} into {db}:{" "}
            {size(r.dump_bytes)} in {seconds(r.took_ms)}.
          </p>
          <p className="text-sec">
            Snapshot {r.safety_snapshot} holds what {db} held before; restore it
            in place to undo the import.
          </p>
          <DialogFoot className="mt-1">
            <Button primary onClick={onClose}>
              Done
            </Button>
          </DialogFoot>
        </div>
      </Dialog>
    );
  }

  return (
    <Dialog title={`Import a dump into ${db}`} onClose={close}>
      <form className="flex flex-col gap-3" onSubmit={submit}>
        <input
          ref={picker}
          type="file"
          className="hidden"
          aria-label="Choose a dump file"
          onChange={(e) => pick(e.target.files?.[0])}
        />
        {importing ? (
          <Progress db={db} sent={phase.sent} />
        ) : (
          <fieldset
            aria-label="Dump file"
            className={`m-0 flex min-w-0 flex-wrap items-center justify-center gap-x-3 gap-y-1 rounded-tag border border-dashed px-3 py-3 ${over ? "border-info" : "border-field"}`}
            onDragOver={(e) => {
              e.preventDefault();
              setOver(true);
            }}
            onDragLeave={() => setOver(false)}
            onDrop={(e) => {
              e.preventDefault();
              setOver(false);
              pick(e.dataTransfer.files[0]);
            }}
          >
            {file ? (
              <span>
                {file.name} <span className="text-mut">{size(file.size)}</span>
              </span>
            ) : (
              <span className="text-sec">Drop a dump here</span>
            )}
            <Button small onClick={() => picker.current?.click()}>
              {file ? "Change" : "Choose a file"}
            </Button>
          </fieldset>
        )}

        {file && !importing && (
          <dl className="props">
            <dt>Format</dt>
            <dd>
              {!sniffed ? (
                "reading"
              ) : sniffed.problem ? (
                <span className="text-fail">{sniffed.problem}</span>
              ) : sniffed.format ? (
                formatTitle[sniffed.format]
              ) : (
                "read when it uploads"
              )}
              {sniffed?.compression && !sniffed.problem && (
                <span className="text-mut">, {sniffed.compression}</span>
              )}
            </dd>
            <dt>Replaces</dt>
            <dd>everything {db} holds</dd>
            <dt>First</dt>
            <dd>a snapshot of {db}'s volume; restore it in place to undo</dd>
          </dl>
        )}
        {!file && (
          <p className="text-xs text-mut">
            {db} takes {takes[engine]}, gzipped or not.
          </p>
        )}
        {file && !importing && (
          <p className="text-xs text-sec">{loads[engine](db)}</p>
        )}

        {file && !importing && (
          <label className="flex flex-col gap-1.5 text-xs text-mut">
            <span>
              Type <b className="font-mono font-medium text-fg">{db}</b> to
              import
            </span>
            <input
              className="field font-mono"
              value={typed}
              autoComplete="off"
              spellCheck={false}
              onChange={(e) => setTyped(e.target.value)}
            />
          </label>
        )}

        <DialogFoot
          className="mt-1"
          cli={importing ? undefined : cli}
          note={
            phase.step === "failed" ? <ErrorText error={phase.error} /> : null
          }
        >
          {importing ? (
            <Button danger onClick={close}>
              Cancel import
            </Button>
          ) : (
            <>
              <Button onClick={close}>Cancel</Button>
              <Button type="submit" danger className="solid" disabled={!ready}>
                {phase.step === "failed" ? "Try again" : "Import"}
              </Button>
            </>
          )}
        </DialogFoot>
      </form>
    </Dialog>
  );
}

function Progress({ db, sent }: { db: string; sent: Sent }) {
  const { loaded, total } = sent;
  const pct = total ? Math.floor((loaded / total) * 100) : 0;
  const line =
    loaded < total
      ? `Importing ${size(loaded)} of ${size(total)} (${pct}%)`
      : "Finishing the import";
  return (
    <div className="flex flex-col gap-1.5" aria-live="polite">
      <p className="font-mono text-xs">{line}</p>
      <div
        role="progressbar"
        aria-label="Import"
        aria-valuenow={pct}
        className="h-1 overflow-hidden rounded-full bg-line"
      >
        <div className="h-full bg-prog" style={{ width: `${pct}%` }} />
      </div>
      <p className="text-xs text-mut">
        A snapshot of {db} comes first. Closing this window cancels the import.
      </p>
    </div>
  );
}

const seconds = (ms: number) =>
  ms < 1000 ? "under a second" : `${Math.round(ms / 1000)} s`;
