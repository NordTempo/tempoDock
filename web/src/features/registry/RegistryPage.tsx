import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useOrg } from "../../shell/location";
import { Dialog } from "../../ui/Dialog";
import { plural, since, size } from "../../ui/format";
import {
  Act,
  Button,
  CopyButton,
  ErrorText,
  Fact,
  Facts,
  Page,
  PageBar,
  Panel,
  SectionHead,
} from "../../ui/kit";
import { Field, Fields, Footer } from "../create/form";
import { storageQuery } from "../storage/data";
import { BucketSection } from "./BucketSection";
import {
  type Registry,
  useMigrateRegistry,
  usePruneRegistry,
  useRegistry,
} from "./data";

// where (ADR 0034), how pruning and moves went since the daemon started,
// and the services keeping images in it (ADR 0014 section 4).

const ENABLE = "sudo REGISTRY=1 ./deploy/install.sh";

export function RegistryPage() {
  const org = useOrg();
  const registry = useRegistry();
  const prune = usePruneRegistry();
  const [moving, setMoving] = useState(false);
  if (!registry.enabled) {
    return (
      <>
        <PageBar title="Registry" />
        <Page gap="gap-3">
          <p className="max-w-[70ch] text-mut">
            No registry: images stay on the server that built them, and a second
            server needs one. Run install.sh again on the control plane with{" "}
            <span className="font-mono">REGISTRY=1</span>, as the{" "}
            <a
              href="https://github.com/NordTempo/tempoDock/blob/main/docs/guide/registry.md"
              target="_blank"
              rel="noopener noreferrer"
              className="text-info underline decoration-info/50 underline-offset-[3px] hover:decoration-info"
            >
              install guide
            </a>{" "}
            shows:
          </p>
          <div className="flex max-w-full items-center gap-2.5 self-start rounded-ctl border border-line px-3 py-2">
            <code className="min-w-0 overflow-x-auto font-mono whitespace-nowrap">
              {ENABLE}
            </code>
            <CopyButton text={ENABLE} />
          </div>
        </Page>
      </>
    );
  }
  const services = registry.services ?? [];
  const kept = services.reduce((n, s) => n + s.kept, 0);
  const archived = services.filter((s) => s.archived).length;
  return (
    <>
      <PageBar
        title="Registry"
        actions={
          <>
            <Button
              disabled={registry.migration?.running}
              onClick={() => setMoving(true)}
            >
              Move images…
            </Button>
            <Act
              cli="dock registry prune"
              disabled={
                registry.pruning ||
                prune.isPending ||
                registry.migration?.running
              }
              onClick={() => prune.mutate()}
            >
              {registry.pruning ? "Pruning…" : "Prune now"}
            </Act>
          </>
        }
      />
      <Page>
        <ErrorText error={prune.error} />
        {moving && (
          <MoveImages registry={registry} onClose={() => setMoving(false)} />
        )}
        <Facts>
          <Fact label="Host">
            <span className="font-mono text-sm wrap-anywhere">
              {registry.host}
            </span>
          </Fact>
          <Fact label="Storage">
            {registry.storage === "local" ? (
              "this server's disk"
            ) : (
              <Link
                to="/console/storage"
                className="font-mono text-sm wrap-anywhere"
              >
                {registry.storage}
              </Link>
            )}
          </Fact>
          <Fact label="Stored">
            {registry.stored_bytes ? size(registry.stored_bytes) : "unknown"}
          </Fact>
          <Fact label="Images kept">
            {kept}
            <span className="text-xs font-normal text-mut">
              {" "}
              in {plural(services.length - archived, "service")}
            </span>
          </Fact>
          <Fact label="Rollback window">
            {plural(registry.keep_releases, "release")}
          </Fact>
          <Fact label="Last prune">
            <LastPrune registry={registry} />
          </Fact>
        </Facts>
        {registry.last_prune_error && (
          <p className="text-fail">
            Last prune failed: {registry.last_prune_error}
          </p>
        )}
        {registry.last_prune_skipped && (
          <p className="text-warn-text">
            The last prune passed over what it couldn't read or delete; the next
            one tries again: {registry.last_prune_skipped.join("; ")}
          </p>
        )}
        <Migration registry={registry} />
        {registry.collect_pending && (
          <p className="text-warn-text">
            Deleted images' layers are still on disk; the next prune collects
            them.
          </p>
        )}
        {registry.bucket && <BucketSection bucket={registry.bucket} />}
        <section aria-labelledby="services">
          <SectionHead
            id="services"
            aside="the active release and the rollback window keep their images; the next prune deletes the rest"
          >
            Services
          </SectionHead>
          {services.length === 0 ? (
            <p className="text-mut">No images pushed yet.</p>
          ) : (
            <Panel>
              <table>
                <thead>
                  <tr>
                    <th>Service</th>
                    <th className="max-sm:hidden">Repository</th>
                    <th className="text-right">Kept</th>
                    <th className="text-right">Newest</th>
                    <th className="text-right">Active</th>
                  </tr>
                </thead>
                <tbody>
                  {services.map((s) => (
                    <tr key={s.repository} className="hover:bg-hover">
                      <td className="py-2 max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
                        {s.archived ? (
                          <span className="text-mut">
                            {s.project} / {s.environment} / {s.service}
                          </span>
                        ) : (
                          <Link
                            to="/$org/$project/$environment/$service"
                            hash="releases"
                            params={{
                              org,
                              project: s.project,
                              environment: s.environment,
                              service: s.service,
                            }}
                          >
                            {s.project} / {s.environment} / {s.service}
                          </Link>
                        )}
                      </td>
                      <td className="py-2 font-mono text-mut max-sm:hidden sm:w-full">
                        {s.repository}
                      </td>
                      <td className="py-2 text-right font-mono tabular-nums">
                        {s.archived ? (
                          <span className="font-sans text-warn">archived</span>
                        ) : (
                          s.kept
                        )}
                      </td>
                      <td className="py-2 text-right font-mono tabular-nums">
                        #{s.newest}
                      </td>
                      <td className="py-2 text-right font-mono tabular-nums">
                        {s.active ? (
                          `#${s.active}`
                        ) : (
                          <span className="text-faint">·</span>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </Panel>
          )}
        </section>
      </Page>
    </>
  );
}

function LastPrune({ registry: r }: { registry: Registry }) {
  if (r.pruning) return <span className="text-warn">running</span>;
  if (!r.last_prune_at) {
    return (
      <span className="text-sm font-normal text-mut">not since start</span>
    );
  }
  return (
    <>
      {since(r.last_prune_at)} ago
      <span className="text-xs font-normal text-mut">
        {" "}
        · {plural(r.last_pruned, "image")} deleted
      </span>
    </>
  );
}

function Migration({ registry: r }: { registry: Registry }) {
  const m = r.migration;
  if (!m) return null;
  if (m.running) {
    return (
      <p className="text-warn-text">
        Moving the images from {m.from} to {m.to} since {since(m.started_at)}{" "}
        ago. The registry serves them read-only; builds and pulls wait.
      </p>
    );
  }
  if (m.error) {
    return (
      <p className="text-fail">
        Moving the images from {m.from} to {m.to} failed: {m.error}
      </p>
    );
  }
  return (
    <p className="text-mut">
      Moved the images from {m.from} to {m.to}{" "}
      {m.finished_at && `${since(m.finished_at)} ago`}:{" "}
      {plural(m.objects, "object")}, {size(m.bytes)}.
    </p>
  );
}

function MoveImages({
  registry,
  onClose,
}: {
  registry: Registry;
  onClose: () => void;
}) {
  const storage = useQuery(storageQuery()).data ?? [];
  const migrate = useMigrateRegistry();
  const buckets = storage.filter((s) => s.kind === "s3");
  const targets = ["local", ...buckets.map((s) => s.name)].filter(
    (n) => n !== registry.storage,
  );
  const [picked, setTo] = useState<string>();
  const to = picked ?? targets[0] ?? "";
  const cli =
    to === "local"
      ? "dock registry migrate --to local"
      : `dock registry migrate --to s3 --storage ${to}`;
  return (
    <Dialog title="Move images" onClose={onClose}>
      <form
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          migrate.mutate(
            to === "local" ? { to: "local" } : { to: "s3", storage: to },
            { onSuccess: onClose },
          );
        }}
      >
        {targets.length === 0 ? (
          <p>
            There is nowhere to move them yet. Add a bucket on the{" "}
            <Link to="/console/storage" className="underline">
              Storage
            </Link>{" "}
            page first.
          </p>
        ) : (
          <>
            <Fields>
              <Field label="Move to">
                <select
                  value={to}
                  onChange={(e) => setTo(e.target.value)}
                  className="field py-[5px]"
                >
                  {targets.map((t) => (
                    <option key={t} value={t}>
                      {t === "local" ? "this server's disk" : t}
                    </option>
                  ))}
                </select>
              </Field>
            </Fields>
            <p className="text-mut">
              The registry is read-only while the images are copied: builds and
              pulls wait. Once the copy is checked the registry switches over
              and the old copy is deleted.
            </p>
          </>
        )}
        <Footer
          submit="Move images"
          pending={migrate.isPending}
          disabled={!to}
          reason=""
          error={migrate.error}
          cli={to ? [cli] : []}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
