import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api, body } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/mutations";
import { ErrorBlock } from "../../ui/ErrorBlock";
import { AgentMatrix } from "../access/AgentMatrix";
import { useOwnTokens } from "../tokens/data";
import { liveAgents } from "./agents";

// Your agents (ADR 0080, phase 6): what your `dock login` tokens may use

type Setting = components["schemas"]["AgentSetting"];

const settingsKey = (agent: number) => ["access", "agent-settings", agent];

function useAgentSettings(agent: number) {
  return useQuery({
    queryKey: settingsKey(agent),
    queryFn: () =>
      body(
        api.GET("/api/v1/me/agent-settings", {
          params: { query: { agent } },
        }),
      ),
  });
}

export function AgentSettings() {
  const agents = liveAgents(useOwnTokens());
  const [picked, setAgent] = useState(0);
  const agent = agents.some((t) => t.id === picked) ? picked : 0;
  return (
    <div className="flex flex-col gap-3">
      <label className="flex items-center gap-2">
        <span className="text-mut">For</span>
        <select
          className="field"
          value={agent}
          onChange={(e) => setAgent(Number(e.target.value))}
        >
          <option value={0}>all your agents</option>
          {agents.map((t) => (
            <option key={t.id} value={t.id}>
              {t.name} only (narrower)
            </option>
          ))}
        </select>
      </label>
      <Matrix key={agent} agent={agent} />
      <p className="text-mut">
        In the Data panel your agents get what your Data panel grants give you,
        up to the level set here; below full, sensitive columns stay masked for
        them.
      </p>
    </div>
  );
}

function Matrix({ agent }: { agent: number }) {
  const { data: saved, error, refetch } = useAgentSettings(agent);
  const save = useAction(
    (settings: Setting[]) =>
      body(
        api.PUT("/api/v1/me/agent-settings", {
          body: { agent, settings },
        }),
      ),
    () => [["access", "agent-settings"]],
    () => "Saved what your agents may do",
  );
  if (error) return <ErrorBlock error={error} onRetry={() => refetch()} />;
  if (!saved) return <p className="text-faint">Loading</p>;
  return (
    <AgentMatrix
      saved={saved.settings ?? []}
      pending={save.isPending}
      error={save.error}
      cli={(c) =>
        `dock agent set ${c.area}=${c.level} --kinds ${c.kind}${c.ask ? " --ask" : " --no-ask"}${agent ? ` --agent ${agent}` : ""}`
      }
      onSave={(changed) => save.mutate(changed)}
      onDiscard={save.reset}
    />
  );
}
