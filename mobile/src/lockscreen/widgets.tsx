import { Capsule, HStack, Spacer, Text, VStack } from "@expo/ui/swift-ui";
import {
  activityBackgroundTint,
  containerBackground,
  font,
  foregroundStyle,
  frame,
  lineLimit,
  monospacedDigit,
  opacity,
  padding,
} from "@expo/ui/swift-ui/modifiers";
import {
  after,
  createLiveActivity,
  createWidget,
  type LiveActivityEnvironment,
} from "expo-widgets";
import type { DeployCard } from "./deploy.ts";
import type { InboxSummary } from "./summary.ts";
import type { Surfaces } from "./surface.ts";

const Status = (p: InboxSummary) => {
  "widget";
  return (
    <VStack
      alignment="leading"
      spacing={2}
      modifiers={[
        containerBackground(p.ink.page, "widget"),
        frame({
          maxWidth: Infinity,
          maxHeight: Infinity,
          alignment: "topLeading",
        }),
      ]}
    >
      <Text modifiers={[font({ size: 12 }), foregroundStyle(p.ink.mut)]}>
        DOCK
      </Text>
      {p.count === undefined ? (
        <Text
          modifiers={[
            font({ size: 19, weight: "semibold" }),
            foregroundStyle(p.color),
            padding({ top: 6 }),
          ]}
        >
          {p.label}
        </Text>
      ) : (
        <>
          <Text
            modifiers={[
              font({ size: 30, weight: "semibold" }),
              foregroundStyle(p.color),
              monospacedDigit(),
              padding({ top: 4 }),
            ]}
          >
            {String(p.count)}
          </Text>
          <Text
            modifiers={[
              font({ size: 14, weight: "medium" }),
              foregroundStyle(p.ink.fg),
            ]}
          >
            {p.label}
          </Text>
        </>
      )}
      {p.line ? (
        <Text
          modifiers={[
            font({ size: 12 }),
            foregroundStyle(p.ink.mut),
            lineLimit(2),
            padding({ top: 2 }),
          ]}
        >
          {p.line}
        </Text>
      ) : null}
      <Spacer />
      <HStack>
        {p.aside ? (
          <Text
            modifiers={[
              font({ size: 11 }),
              foregroundStyle(p.aside.color),
              lineLimit(1),
            ]}
          >
            {p.aside.text}
          </Text>
        ) : (
          <Text modifiers={[font({ size: 11 }), foregroundStyle(p.ink.dim)]}>
            {p.at}
          </Text>
        )}
        <Spacer />
      </HStack>
    </VStack>
  );
};

const Inbox = (p: InboxSummary) => {
  "widget";
  const small = (text: string) => (
    <Text modifiers={[font({ size: 11 }), foregroundStyle(p.ink.dim)]}>
      {text}
    </Text>
  );
  return (
    <VStack
      alignment="leading"
      spacing={0}
      modifiers={[
        containerBackground(p.ink.page, "widget"),
        frame({
          maxWidth: Infinity,
          maxHeight: Infinity,
          alignment: "topLeading",
        }),
      ]}
    >
      <HStack>
        <Text modifiers={[font({ size: 12 }), foregroundStyle(p.ink.mut)]}>
          DOCK · INBOX
        </Text>
        <Spacer />
        {small(p.at)}
      </HStack>
      {p.rows.length ? (
        p.rows.map((row) => (
          <HStack
            key={row.key}
            spacing={8}
            modifiers={[padding({ vertical: 4 })]}
          >
            <Capsule
              modifiers={[
                foregroundStyle(row.color),
                frame({ width: 8, height: 8 }),
              ]}
            />
            <Text
              modifiers={[
                font({ size: 14 }),
                foregroundStyle(p.ink.fg),
                lineLimit(1),
              ]}
            >
              {row.title}
            </Text>
            <Text
              modifiers={[
                font({ size: 12 }),
                foregroundStyle(p.ink.mut),
                lineLimit(1),
              ]}
            >
              {row.where}
            </Text>
            <Spacer />
            <Text
              modifiers={[
                font({ size: 12 }),
                foregroundStyle(p.ink.mut),
                monospacedDigit(),
              ]}
            >
              {row.age}
            </Text>
          </HStack>
        ))
      ) : (
        <VStack
          alignment="leading"
          spacing={2}
          modifiers={[padding({ top: 10 })]}
        >
          <Text
            modifiers={[
              font({ size: 19, weight: "semibold" }),
              foregroundStyle(p.color),
            ]}
          >
            {p.label}
          </Text>
          {p.line ? (
            <Text modifiers={[font({ size: 13 }), foregroundStyle(p.ink.mut)]}>
              {p.line}
            </Text>
          ) : null}
        </VStack>
      )}
      <Spacer />
      <HStack>
        {small(p.more ? `+${p.more} more` : "")}
        <Spacer />
        {small(p.servers)}
      </HStack>
    </VStack>
  );
};

const Deploy = (p: DeployCard, env: LiveActivityEnvironment) => {
  "widget";
  const running = p.phase === "running";
  const elapsed = (size: number) =>
    running ? (
      <Text
        date={new Date(p.started)}
        dateStyle="timer"
        modifiers={[
          font({ size, design: "monospaced" }),
          foregroundStyle(p.ink.mut),
          monospacedDigit(),
        ]}
      />
    ) : (
      <Text
        modifiers={[
          font({ size, design: "monospaced" }),
          foregroundStyle(p.ink.mut),
        ]}
      >
        {p.elapsed}
      </Text>
    );
  const names = ["Build", "Deploy", "Health", "Live"];
  const banner = (
    <VStack
      alignment="leading"
      spacing={4}
      modifiers={[
        padding({ horizontal: 14, vertical: 12 }),
        activityBackgroundTint(p.ink.page),
        opacity(env.isStale && running ? 0.75 : 1),
      ]}
    >
      <HStack>
        <Text modifiers={[font({ size: 12 }), foregroundStyle(p.ink.mut)]}>
          {`DOCK · ${p.where}`}
        </Text>
        <Spacer />
        {elapsed(12)}
      </HStack>
      <Text
        modifiers={[
          font({ size: 15, weight: "medium" }),
          foregroundStyle(p.statusColor),
          lineLimit(1),
        ]}
      >
        {`${p.title} ${p.status}`}
      </Text>
      <HStack spacing={4} modifiers={[padding({ vertical: 4 })]}>
        {p.bars.map((bar, i) => (
          <Capsule
            key={names[i]}
            modifiers={[
              foregroundStyle(bar),
              frame({ height: 4 }),
              frame({ maxWidth: Infinity }),
            ]}
          />
        ))}
      </HStack>
      {running && env.isStale ? (
        <Text modifiers={[font({ size: 13 }), foregroundStyle(p.ink.mut)]}>
          Open Dock for the latest
        </Text>
      ) : running ? (
        <HStack>
          {names.map((name, i) => (
            <Text
              key={name}
              modifiers={[
                font({ size: 12 }),
                foregroundStyle(p.names[i] ?? p.ink.dim),
                frame({
                  maxWidth: Infinity,
                  alignment: i === 3 ? "trailing" : "leading",
                }),
              ]}
            >
              {name}
            </Text>
          ))}
        </HStack>
      ) : (
        p.lines.map((line, i) => (
          <Text
            key={line}
            modifiers={[
              font({ size: 13 }),
              foregroundStyle(
                i === 0 && p.phase === "failed" ? p.ink.sec : p.ink.mut,
              ),
              lineLimit(1),
            ]}
          >
            {line}
          </Text>
        ))
      )}
    </VStack>
  );
  const number = p.title.split(" ").at(-1) ?? "";
  return {
    banner,
    compactLeading: (
      <Text
        modifiers={[
          font({ size: 14, weight: "semibold" }),
          foregroundStyle(p.bars[p.step] ?? p.ink.fg),
        ]}
      >
        {`● ${number}`}
      </Text>
    ),
    compactTrailing: elapsed(14),
    minimal: (
      <Text modifiers={[foregroundStyle(p.bars[p.step] ?? p.ink.fg)]}>●</Text>
    ),
    expandedLeading: (
      <Text
        modifiers={[
          font({ size: 14, weight: "semibold" }),
          foregroundStyle(p.ink.fg),
        ]}
      >
        {p.title}
      </Text>
    ),
    expandedTrailing: elapsed(14),
    expandedBottom: (
      <VStack alignment="leading" spacing={4}>
        <Text modifiers={[font({ size: 13 }), foregroundStyle(p.statusColor)]}>
          {p.status}
        </Text>
        <Text modifiers={[font({ size: 12 }), foregroundStyle(p.ink.mut)]}>
          {p.lines[0] ?? p.where}
        </Text>
      </VStack>
    ),
  };
};

const status = createWidget("DockStatus", Status);
const inbox = createWidget("DockInbox", Inbox);
const deploy = createLiveActivity("DockDeploy", Deploy);

const stale = () => new Date(Date.now() + 2 * 60_000);

/** The iPhone's lock screen pieces. */
export const surfaces: Surfaces = {
  showSummary(summary) {
    status.updateSnapshot(summary);
    inbox.updateSnapshot(summary);
  },
  async startDeploy(card) {
    await Promise.all(deploy.getInstances().map((a) => a.end("immediate")));
    deploy.start(card, "dock://", stale());
  },
  async updateDeploy(card) {
    const showing = deploy.getInstances();
    await Promise.all(showing.map((a) => a.update(card, stale())));
    return showing.length > 0;
  },
  async endDeploy(card) {
    const policy =
      card.phase === "live"
        ? after(new Date(Date.now() + 10 * 60_000))
        : "default";
    await Promise.all(
      deploy.getInstances().map((a) => a.end(policy, card, new Date())),
    );
  },
  async clearDeploy() {
    await Promise.all(deploy.getInstances().map((a) => a.end("immediate")));
  },
};
