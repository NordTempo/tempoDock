import { useRef, useState } from "react";
import { useCanDeploy } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { Button } from "../../ui/kit";
import type { DataEngine } from "../data/engines";
import { takes } from "./importDump";

/**
 * An empty database's Data tab: says it has no tables and takes a dropped
 * or chosen dump, handed to `onFile` to open the import dialog with (the
 * caller owns the dialog, which outlives this once tables appear).
 * Without deploy access it is only the "no tables" line.
 */
export function ImportDrop({
  serviceRef: ref,
  engine,
  onFile,
}: {
  serviceRef: ServiceRef;
  engine: DataEngine;
  onFile: (file: File) => void;
}) {
  const canDeploy = useCanDeploy(ref);
  const picker = useRef<HTMLInputElement>(null);
  const [over, setOver] = useState(false);
  if (!canDeploy || engine === "redis")
    return (
      <p className="p-5 text-(--g-mut)">This database has no tables yet.</p>
    );
  return (
    <div className="flex flex-1 p-5">
      <fieldset
        aria-label="Import a dump"
        className={`m-0 flex min-w-0 flex-1 flex-col items-center justify-center gap-2 rounded-tag border border-dashed p-6 text-center ${over ? "border-info" : "border-field"}`}
        onDragOver={(e) => {
          e.preventDefault();
          setOver(true);
        }}
        onDragLeave={() => setOver(false)}
        onDrop={(e) => {
          e.preventDefault();
          setOver(false);
          const file = e.dataTransfer.files[0];
          if (file) onFile(file);
        }}
      >
        <span>No tables yet.</span>
        <span className="flex flex-wrap items-center justify-center gap-2 text-sec">
          Drop a dump here or
          <Button small onClick={() => picker.current?.click()}>
            choose a file
          </Button>
        </span>
        <span className="text-xs text-mut">
          {takes[engine]}, gzip or zstd fine
        </span>
        <input
          ref={picker}
          type="file"
          className="hidden"
          aria-label="Choose a dump file"
          onChange={(e) => {
            const file = e.target.files?.[0];
            if (file) onFile(file);
            e.target.value = "";
          }}
        />
      </fieldset>
    </div>
  );
}
