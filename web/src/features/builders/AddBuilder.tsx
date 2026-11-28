import { useState } from "react";
import { useServers } from "../../data/queries";
import { Dialog } from "../../ui/Dialog";
import { Button, Check, ErrorText } from "../../ui/kit";
import { useAddBuilder } from "./data";

/**
 * Add builder (mock A2): pick a server that doesn't build yet and the
 * kinds it builds. Dock turns building on there; its memory starts at a
 * quarter of the server's (2 to 8 GB), one build at a time, all changed
 * after on the builder's page.
 */
export default function AddBuilder({ onClose }: { onClose: () => void }) {
  const servers = useServers();
  const add = useAddBuilder();
  const candidates = servers.filter(
    (s) => !s.builder && s.status !== "revoked",
  );
  const [server, setServer] = useState(
    candidates.find((s) => s.status === "online")?.name ?? "",
  );
  const [kinds, setKinds] = useState({
    builds_production: true,
    builds_non_production: true,
    builds_previews: true,
  });
  const none = !Object.values(kinds).some(Boolean);
  const flags = Object.values(kinds).every(Boolean)
    ? ""
    : ` --builds ${[
        kinds.builds_production && "production",
        kinds.builds_non_production && "non-production",
        kinds.builds_previews && "previews",
      ]
        .filter(Boolean)
        .join(",")}`;

  return (
    <Dialog title="Add builder" onClose={onClose} wide>
      <form
        className="flex flex-col gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (!server || none) return;
          add.mutate({ server, ...kinds }, { onSuccess: onClose });
        }}
      >
        {candidates.length === 0 ? (
          <p className="text-mut">
            Every server builds already. Add a server first (Servers, Add
            server).
          </p>
        ) : (
          <table>
            <thead>
              <tr>
                <th aria-hidden />
                <th>Server</th>
                <th>Memory</th>
                <th>Link</th>
              </tr>
            </thead>
            <tbody>
              {candidates.map((s) => {
                const online = s.status === "online";
                return (
                  <tr key={s.name} className={online ? "" : "text-mut"}>
                    <td className="w-8">
                      <input
                        type="radio"
                        name="server"
                        aria-label={s.name}
                        checked={server === s.name}
                        disabled={!online}
                        onChange={() => setServer(s.name)}
                      />
                    </td>
                    <td className="font-mono">{s.name}</td>
                    <td>
                      {s.memory_bytes
                        ? `${Math.round(s.memory_bytes / 2 ** 30)} GB`
                        : "unknown"}
                    </td>
                    <td>{online ? "online" : `${s.status}: can't add now`}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
        <div className="flex flex-wrap items-center gap-x-5 gap-y-2">
          <span className="text-mut">Builds</span>
          <Check
            label="Production"
            checked={kinds.builds_production}
            onChange={(on) =>
              setKinds((k) => ({ ...k, builds_production: on }))
            }
          />
          <Check
            label="Non-production"
            checked={kinds.builds_non_production}
            onChange={(on) =>
              setKinds((k) => ({ ...k, builds_non_production: on }))
            }
          />
          <Check
            label="Previews"
            checked={kinds.builds_previews}
            onChange={(on) => setKinds((k) => ({ ...k, builds_previews: on }))}
          />
        </div>
        <p className="text-mut">
          A quarter of its memory (2 to 8 GB), one build at a time; change them
          after. Production builds get production's secrets.
        </p>
        <div className="flex flex-wrap items-center gap-2 border-t border-line pt-3">
          <span className="min-w-0 flex-1">
            <ErrorText error={add.error} />
            {none && <span className="text-mut">Pick at least one kind.</span>}
          </span>
          <Button type="button" onClick={onClose}>
            Cancel
          </Button>
          <Button
            primary
            type="submit"
            disabled={!server || none || add.isPending}
            title={`dock builder add ${server || "<server>"}${flags}`}
          >
            Add builder
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
