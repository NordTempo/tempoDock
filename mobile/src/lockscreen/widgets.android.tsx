import {
  Box,
  Column,
  LinearProgressIndicator,
  Row,
  Text,
} from "@expo/ui/jetpack-compose";
import {
  background,
  cornerRadius,
  fillMaxSize,
  fillMaxWidth,
  height,
  padding,
  paddingAll,
  size,
} from "@expo/ui/jetpack-compose/modifiers";
import { createCustomNotification, createWidget } from "expo-widgets";
import type { DeployCard } from "./deploy.ts";
import type { InboxSummary } from "./summary.ts";
import type { Surfaces } from "./surface.ts";

const Status = (p: InboxSummary) => {
  "widget";
  return (
    <Box
      modifiers={[
        fillMaxSize(),
        background(p.ink.page),
        cornerRadius(22),
        paddingAll(14),
      ]}
    >
      <Column>
        <Text color={p.ink.mut} style={{ fontSize: 12 }}>
          DOCK
        </Text>
        {p.count === undefined ? (
          <Text
            color={p.color}
            style={{ fontSize: 19, fontWeight: "600" }}
            modifiers={[padding(0, 6, 0, 0)]}
          >
            {p.label}
          </Text>
        ) : (
          <>
            <Text color={p.color} style={{ fontSize: 30, fontWeight: "600" }}>
              {String(p.count)}
            </Text>
            <Text color={p.ink.fg} style={{ fontSize: 14, fontWeight: "500" }}>
              {p.label}
            </Text>
          </>
        )}
        {p.line ? (
          <Text
            color={p.ink.mut}
            maxLines={2}
            overflow="ellipsis"
            style={{ fontSize: 12 }}
          >
            {p.line}
          </Text>
        ) : null}
      </Column>
      <Box modifiers={[fillMaxSize()]} contentAlignment="bottomStart">
        <Text
          color={p.aside ? p.aside.color : p.ink.dim}
          maxLines={1}
          style={{ fontSize: 11 }}
        >
          {p.aside ? p.aside.text : p.at}
        </Text>
      </Box>
    </Box>
  );
};

const Inbox = (p: InboxSummary) => {
  "widget";
  const small = (text: string) => (
    <Text color={p.ink.dim} style={{ fontSize: 11 }}>
      {text}
    </Text>
  );
  return (
    <Box
      modifiers={[
        fillMaxSize(),
        background(p.ink.page),
        cornerRadius(22),
        paddingAll(14),
      ]}
    >
      <Column modifiers={[fillMaxWidth()]}>
        <Box modifiers={[fillMaxWidth()]}>
          <Text color={p.ink.mut} style={{ fontSize: 12 }}>
            DOCK · INBOX
          </Text>
          <Box modifiers={[fillMaxWidth()]} contentAlignment="centerEnd">
            {small(p.at)}
          </Box>
        </Box>
        {p.rows.length ? (
          p.rows.map((row) => (
            <Row
              key={row.key}
              modifiers={[fillMaxWidth(), padding(0, 4, 0, 4)]}
              verticalAlignment="center"
            >
              <Box
                modifiers={[size(8, 8), background(row.color), cornerRadius(4)]}
              />
              <Text
                color={p.ink.fg}
                maxLines={1}
                overflow="ellipsis"
                style={{ fontSize: 14 }}
                modifiers={[padding(8, 0, 0, 0)]}
              >
                {`${row.title} · ${row.where}`}
              </Text>
            </Row>
          ))
        ) : (
          <Column modifiers={[padding(0, 10, 0, 0)]}>
            <Text color={p.color} style={{ fontSize: 19, fontWeight: "600" }}>
              {p.label}
            </Text>
            {p.line ? (
              <Text color={p.ink.mut} style={{ fontSize: 13 }}>
                {p.line}
              </Text>
            ) : null}
          </Column>
        )}
      </Column>
      <Box modifiers={[fillMaxSize()]} contentAlignment="bottomStart">
        {small(p.more ? `+${p.more} more` : "")}
      </Box>
      <Box modifiers={[fillMaxSize()]} contentAlignment="bottomEnd">
        {small(p.servers)}
      </Box>
    </Box>
  );
};

const Deploy = (p: DeployCard) => {
  "widget";
  const head = (
    <Box modifiers={[fillMaxWidth()]}>
      <Text
        color={p.ink.dim}
        maxLines={1}
        overflow="ellipsis"
        style={{ fontSize: 12 }}
        modifiers={[padding(0, 0, 56, 0)]}
      >
        {`Dock · ${p.where}`}
      </Text>
      <Box modifiers={[fillMaxWidth()]} contentAlignment="centerEnd">
        <Text
          color={p.ink.dim}
          style={{ fontSize: 12, fontFamily: "monospace" }}
        >
          {p.elapsed}
        </Text>
      </Box>
    </Box>
  );
  const title = (
    <Text
      color={p.statusColor}
      maxLines={1}
      overflow="ellipsis"
      style={{ fontSize: 15, fontWeight: "500" }}
    >
      {`${p.title} ${p.status}`}
    </Text>
  );
  const bar = (
    <Box modifiers={[fillMaxWidth(), padding(0, 6, 0, 4)]}>
      <LinearProgressIndicator
        progress={p.phase === "live" ? 1 : (p.step + 0.5) / 4}
        color={p.bars[p.step] ?? p.ink.fg}
        trackColor={p.ink.track}
        modifiers={[fillMaxWidth(), height(4)]}
      />
    </Box>
  );
  return {
    collapsed: (
      <Column modifiers={[fillMaxWidth()]}>
        {head}
        {title}
        {bar}
      </Column>
    ),
    expanded: (
      <Column modifiers={[fillMaxWidth()]}>
        {head}
        {title}
        {bar}
        {p.lines.map((line, i) => (
          <Text
            key={line}
            color={i === 0 && p.phase === "failed" ? p.ink.sec : p.ink.mut}
            maxLines={1}
            style={{ fontSize: 13 }}
          >
            {line}
          </Text>
        ))}
      </Column>
    ),
  };
};

const status = createWidget("DockStatus", Status);
const inbox = createWidget("DockInbox", Inbox);
const deploy = createCustomNotification("DockDeploy", Deploy);

const id = "deploy";
const fallback = (card: DeployCard) => ({
  title: `${card.title} ${card.status}`,
  text: card.where,
});

/** Android's lock screen pieces: home screen widgets and a pinned notification. */
export const surfaces: Surfaces = {
  showSummary(summary) {
    status.updateSnapshot(summary);
    inbox.updateSnapshot(summary);
  },
  async startDeploy(card) {
    await deploy.post(card, {
      id,
      ongoing: true,
      url: "dock://",
      ...fallback(card),
    });
  },
  async updateDeploy(card) {
    const showing = await deploy.get(id);
    if (!showing) return false;
    await showing.update(card, fallback(card));
    return true;
  },
  async endDeploy(card) {
    const showing = await deploy.get(id);
    await showing?.update(card, {
      ...fallback(card),
      ongoing: false,
      autoCancel: true,
      timeoutAfter: card.phase === "live" ? 10 * 60_000 : undefined,
    });
  },
  async clearDeploy() {
    await deploy.cancelAll();
  },
};
