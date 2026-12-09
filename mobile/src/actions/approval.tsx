import { useQuery } from "@tanstack/react-query";
import { router } from "expo-router";
import { type ReactNode, useEffect, useEffectEvent, useRef } from "react";
import { StyleSheet, Text, View } from "react-native";
import type { Account } from "../api/accounts.ts";
import { api, body } from "../api/client.ts";
import type { AccessRequest } from "../api/schema.ts";
import { keyOf } from "../data/queries.ts";
import { plural } from "../ui/format.ts";
import { Button, Failure, Muted } from "../ui/kit.tsx";
import { color } from "../ui/theme.ts";
import { useAct } from "./act.ts";
import { Changes } from "./changes.tsx";
import type { Decision } from "./decide.ts";
import { canAsk } from "./owner.ts";
import { askFirst } from "./service-actions.tsx";

/** Minutes or hours until an ISO time: "24m", "3h". */
function left(iso: string, now = Date.now()) {
  const minutes = Math.max(0, Math.ceil((Date.parse(iso) - now) / 60_000));
  return minutes < 60 ? `${minutes}m` : `${Math.floor(minutes / 60)}h`;
}

/** Where an approved request stands, for the line that replaces the buttons. */
function outcome(r: AccessRequest): { text: string; tone: string } | undefined {
  switch (r.status) {
    case "pending":
      return undefined;
    case "done":
      return { text: `Approved by ${r.decided_by}. It ran.`, tone: color.ok };
    case "approved":
      return {
        text: `Approved by ${r.decided_by}. It's running.`,
        tone: color.ok,
      };
    case "failed":
      return { text: `Approved, but it failed: ${r.error}`, tone: color.fail };
    case "rejected":
      return { text: `Denied by ${r.decided_by}.`, tone: color.mut };
    case "expired":
      return { text: "It expired before anyone decided.", tone: color.mut };
  }
}

/**
 * An access request as the phone decides it: what the agent will do,
 * where, why and what changes, then Deny and Approve, each behind Face ID.
 * `decide` (a notification's Approve or Deny) runs that once, the same
 * way, as soon as the request is known to wait on this phone.
 */
export function Approval({
  account,
  id,
  decide,
}: {
  account: Account;
  id: number;
  decide?: Decision;
}) {
  const client = api(account);
  const path = { params: { path: { id } } };
  const request = useQuery({
    queryKey: keyOf("request", account, id),
    queryFn: () => body(client.GET("/api/v1/requests/{id}", path)),
  });
  const pending = request.data?.status === "pending" && request.data.decide;
  const check = useQuery({
    queryKey: keyOf("request-check", account, id),
    queryFn: () => body(client.POST("/api/v1/requests/{id}/check", path)),
    enabled: pending,
  });
  const approve = useAct(account, () =>
    body(client.POST("/api/v1/requests/{id}/approve", { ...path, body: {} })),
  );
  const deny = useAct(account, () =>
    body(client.POST("/api/v1/requests/{id}/reject", { ...path, body: {} })),
  );

  const run = (d: Decision, title: string) =>
    d === "approve"
      ? approve.run(`Approve ${title.toLowerCase()}`)
      : deny.run(`Deny ${title.toLowerCase()}`);
  const asked = useRef(false);
  const onLoaded = useEffectEvent((r: AccessRequest, d: Decision) => {
    asked.current = true;
    router.setParams({ decide: undefined });
    if (canAsk && r.status === "pending" && r.decide) void run(d, r.title);
  });
  useEffect(() => {
    if (decide && request.data && !asked.current)
      onLoaded(request.data, decide);
  }, [decide, request.data]);

  if (request.error) return <Failure>{request.error.message}</Failure>;
  const settled = request.data?.status === "pending" ? undefined : request.data;
  const r =
    settled ?? approve.done?.result ?? deny.done?.result ?? request.data;
  if (!r) return <Muted>Loading…</Muted>;
  const end = outcome(r);
  const changes = r.changes ?? [];
  const error = approve.error ?? deny.error;
  const busy = approve.pending || deny.pending;
  return (
    <View>
      <Text style={styles.title}>{r.title}</Text>
      <Muted>
        {r.project} · {r.environment}
      </Muted>
      <View style={styles.facts}>
        <Fact label="Asked by">
          {r.requested_by}, via {r.via === "mcp" ? "MCP" : "the API"}
        </Fact>
        {r.reason ? <Fact label="Why">“{r.reason}”</Fact> : null}
        {r.status === "pending" ? (
          <Fact label="Expires">in {left(r.expires_at)}</Fact>
        ) : null}
      </View>
      {changes.length ? <Changes changes={changes} /> : null}
      {r.status === "pending" && r.changes_since ? (
        <Muted style={styles.note}>
          {r.environment} changed {plural(r.changes_since, "time")} since it
          asked.
        </Muted>
      ) : null}
      {r.status === "pending" && check.data && !check.data.ok ? (
        <Failure>Approving would fail now: {check.data.reason}</Failure>
      ) : null}
      {end ? (
        <Text style={[styles.end, { color: end.tone }]}>{end.text}</Text>
      ) : r.decide ? (
        <>
          {error ? <Failure>{error.message}</Failure> : null}
          <View style={styles.buttons}>
            <View style={styles.grow}>
              <Button
                label="Deny"
                disabled={busy}
                onPress={() => void run("deny", r.title)}
              />
            </View>
            <View style={styles.grow}>
              <Button
                primary
                label="Approve"
                disabled={busy}
                onPress={() => void run("approve", r.title)}
              />
            </View>
          </View>
          <Muted style={styles.hint}>{askFirst}</Muted>
        </>
      ) : (
        <Muted style={styles.end}>
          This phone can't decide it. Decide it in the browser, or sign in on
          this phone again to approve from it.
        </Muted>
      )}
    </View>
  );
}

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <View style={styles.fact}>
      <Muted style={styles.label}>{label}</Muted>
      <Text style={styles.value}>{children}</Text>
    </View>
  );
}

const styles = StyleSheet.create({
  title: {
    color: color.fg,
    fontSize: 24,
    fontWeight: "600",
    marginTop: 8,
    marginBottom: 4,
  },
  facts: { marginTop: 14, gap: 6 },
  fact: { flexDirection: "row", gap: 14 },
  label: { width: 70 },
  value: { color: color.fg, fontSize: 14, flex: 1 },
  note: { marginTop: 12 },
  end: { fontSize: 15, marginTop: 18 },
  buttons: { flexDirection: "row", gap: 10, marginTop: 18 },
  grow: { flex: 1 },
  hint: { marginTop: 8, textAlign: "center", fontSize: 13 },
});
