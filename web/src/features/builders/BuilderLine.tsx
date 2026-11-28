import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { Server } from "../../data/types";
import { buildersQuery, kindsOf, mb } from "./data";

/**
 * The server page's line about its builder (mock A4): what it builds, how
 * many at once and its memory, linking to the builder's settings; or "not
 * a builder" with the way to add it.
 */
export function BuilderLine({ server }: { server: Server }) {
  const b = useQuery(buildersQuery()).data?.builders?.find(
    (x) => x.server === server.name,
  );
  if (server.builder && !b) {
    // Its settings are loading, or couldn't be read: it builds either way.
    return (
      <span>
        <span className="text-mut">Builder</span> yes ·{" "}
        <Link
          to="/console/builders/$server"
          params={{ server: server.name }}
          search={{ tab: "settings" }}
          className="text-info"
        >
          Builder settings ›
        </Link>
      </span>
    );
  }
  if (!b)
    return (
      <span>
        <span className="text-mut">Builder</span> not a builder ·{" "}
        <Link to="/console/builders" className="text-info">
          Add builder ›
        </Link>
      </span>
    );
  return (
    <span>
      <span className="text-mut">Builder</span> {kindsOf(b)} · {b.parallel} at
      once · {mb(b.memory_mb)} ·{" "}
      <Link
        to="/console/builders/$server"
        params={{ server: b.server }}
        search={{ tab: "settings" }}
        className="text-info"
      >
        Builder settings ›
      </Link>
    </span>
  );
}
