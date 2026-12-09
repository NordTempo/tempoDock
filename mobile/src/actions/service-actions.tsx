import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Platform, StyleSheet, Text, View } from "react-native";
import type { Account } from "../api/accounts.ts";
import { ApiError, api, body, list } from "../api/client.ts";
import type { Release } from "../api/schema.ts";
import { keyOf } from "../data/queries.ts";
import { since } from "../ui/format.ts";
import { Button, Failure, Muted, Section } from "../ui/kit.tsx";
import { color } from "../ui/theme.ts";
import { useAct } from "./act.ts";
import { releaseWhat, rollbackTarget } from "./releases.ts";

/** A service on an account's server, by name. */
export type ServiceRef = {
  project: string;
  environment: string;
  service: string;
};

const path = (ref: ServiceRef) => ({
  project: ref.project,
  environment: ref.environment,
  service: ref.service,
});

/** A service's latest releases, newest first. */
export const useReleases = (account: Account, ref: ServiceRef) =>
  useQuery({
    queryKey: keyOf(
      "releases",
      account,
      ref.project,
      ref.environment,
      ref.service,
    ),
    queryFn: () =>
      list(
        api(account).GET(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/releases",
          { params: { path: path(ref), query: { limit: 20 } } },
        ),
      ),
  });

type Choice = "rollback" | "restart";

/**
 * Roll back and Restart for a service. Tapping one shows what it changes,
 * and confirming asks for Face ID before it runs.
 */
export function ServiceActions({
  account,
  service,
}: {
  account: Account;
  service: ServiceRef;
}) {
  const releases = useReleases(account, service);
  const [pick, setPick] = useState<Choice>();
  const all = releases.data ?? [];
  const active = all.find((r) => r.status === "active");
  const target = rollbackTarget(all);
  const client = api(account);
  const rollback = useAct(account, () =>
    body(
      client.POST(
        "/api/v1/projects/{project}/environments/{environment}/services/{service}/releases/{number}/rollback",
        { params: { path: { ...path(service), number: target?.number ?? 0 } } },
      ),
    ),
  );
  const restart = useAct(account, () =>
    body(
      client.POST(
        "/api/v1/projects/{project}/environments/{environment}/services/{service}/restart",
        { params: { path: path(service) } },
      ),
    ),
  );
  const choice =
    (pick === "rollback" && target) || (pick === "restart" && active)
      ? pick
      : undefined;
  const act = choice === "rollback" ? rollback : restart;
  const started = rollback.done?.result ?? restart.done?.result;

  if (releases.error) return <Failure>{releases.error.message}</Failure>;
  if (!active && !target) return null;
  const choose = (next: Choice) => {
    rollback.reset();
    restart.reset();
    setPick(next);
  };

  if (started) {
    return (
      <View style={styles.box}>
        <Text style={styles.ok}>
          Release {started.number} is on its way: {verb(started)}{" "}
          {service.service}.
        </Text>
      </View>
    );
  }
  if (!choice) {
    return (
      <View style={styles.buttons}>
        {target ? (
          <View style={styles.grow}>
            <Button
              primary
              label={`Roll back to ${target.number}`}
              onPress={() => choose("rollback")}
            />
          </View>
        ) : null}
        {active ? (
          <View style={styles.grow}>
            <Button label="Restart" onPress={() => choose("restart")} />
          </View>
        ) : null}
      </View>
    );
  }
  const run = () =>
    void act.run(
      choice === "rollback"
        ? `Roll back ${service.service} to ${target?.number}`
        : `Restart ${service.service}`,
    );
  return (
    <View style={styles.box}>
      {choice === "rollback" && target ? (
        <>
          <Section>{`Roll back ${service.service}`}</Section>
          <Change label="Now" release={active} />
          <Change label="Back to" release={target} />
          <Muted style={styles.note}>
            A new release runs {target.number}'s image with its variables and
            settings, health checked before it serves.
          </Muted>
        </>
      ) : (
        <>
          <Section>{`Restart ${service.service}`}</Section>
          <Change label="Runs" release={active} />
          <Muted style={styles.note}>
            A new release runs the same image and settings again, health checked
            before it serves.
          </Muted>
        </>
      )}
      {act.error ? <Failure>{failure(act.error)}</Failure> : null}
      <View style={styles.buttons}>
        <View style={styles.grow}>
          <Button label="Cancel" onPress={() => setPick(undefined)} />
        </View>
        <View style={styles.grow}>
          <Button
            primary
            disabled={act.pending}
            label={
              choice === "rollback"
                ? `Roll back to ${target?.number}`
                : "Restart"
            }
            onPress={run}
          />
        </View>
      </View>
      <Muted style={styles.hint}>{askFirst}</Muted>
    </View>
  );
}

/** What went wrong, saying what a lock means for an action from the phone. */
const failure = (error: Error) =>
  error instanceof ApiError && error.code === "environment_locked"
    ? "This environment is locked, and the lock holds the phone like an agent: it now waits as an access request for another approver. Or do it in the browser."
    : error.message;

/** What the phone asks for before an action, for the line under its button. */
export const askFirst =
  Platform.OS === "android"
    ? "Asks for your fingerprint or screen lock first."
    : "Asks for Face ID first.";

const verb = (r: Release) =>
  r.source === "rollback" ? "rolling back" : "restarting";

function Change({ label, release }: { label: string; release?: Release }) {
  if (!release) return null;
  return (
    <View style={styles.change}>
      <Muted style={styles.label}>{label}</Muted>
      <View style={styles.grow}>
        <Text style={styles.value}>release {release.number}</Text>
        <Muted numberOfLines={1}>{releaseWhat(release)}</Muted>
        <Muted>
          {since(release.created_at)}
          {release.created_by ? `, by ${release.created_by}` : ""}
        </Muted>
      </View>
    </View>
  );
}

const styles = StyleSheet.create({
  buttons: { flexDirection: "row", gap: 10, marginTop: 14 },
  grow: { flex: 1 },
  box: {
    marginTop: 14,
    paddingTop: 2,
    borderTopWidth: StyleSheet.hairlineWidth,
    borderTopColor: color.edge,
  },
  change: { flexDirection: "row", gap: 14, marginTop: 10 },
  label: { width: 70 },
  value: { color: color.fg, fontSize: 15, fontWeight: "500" },
  note: { marginTop: 12 },
  hint: { marginTop: 8, textAlign: "center", fontSize: 13 },
  ok: { color: color.ok, fontSize: 15, marginTop: 12 },
});
