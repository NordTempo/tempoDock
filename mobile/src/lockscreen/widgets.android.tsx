import {
  Box,
  Column,
  LinearProgressIndicator,
  Row,
  Spacer,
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

// Functions marked 'widget' run in the widget runtime: they see only their
// props and the @expo/ui components imported above (Android widgets take a
// subset: no weights, so the steps are one progress bar), so their few
// fixed colours are spelled out (theme.ts's mut #b9b9c1, off #8b8b94,
// sec #e4e4e7, fg #fafafa).

const Status = (p: InboxSummary) => {
  "widget";
  return (
    <Column
      modifiers={[
        fillMaxSize(),
        background("#000000"),
        cornerRadius(22),
        paddingAll(14),
      ]}
    >
      <Text color="#b9b9c1" style={{ fontSize: 12 }}>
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
          <Text color="#fafafa" style={{ fontSize: 14, fontWeight: "500" }}>
            {p.label}
          </Text>
        </>
      )}
      {p.line ? (
        <Text
          color="#b9b9c1"
          maxLines={2}
          overflow="ellipsis"
          style={{ fontSize: 12 }}
        >
          {p.line}
        </Text>
      ) : null}
      <Spacer modifiers={[fillMaxSize()]} />
      <Text
        color={p.aside ? p.aside.color : "#8b8b94"}
        maxLines={1}
        style={{ fontSize: 11 }}
      >
        {p.aside ? p.aside.text : p.at}
      </Text>
    </Column>
  );
};

const Inbox = (p: InboxSummary) => {
  "widget";
  return (
    <Column
      modifiers={[
        fillMaxSize(),
        background("#000000"),
        cornerRadius(22),
        paddingAll(14),
      ]}
    >
      <Row modifiers={[fillMaxWidth()]} horizontalArrangement="spaceBetween">
        <Text color="#b9b9c1" style={{ fontSize: 12 }}>
          DOCK · INBOX
        </Text>
        <Text color="#8b8b94" style={{ fontSize: 11 }}>
          {p.at}
        </Text>
      </Row>
      {p.rows.length ? (
        p.rows.map((row) => (
          <Row
            key={`${row.title}/${row.where}`}
            modifiers={[fillMaxWidth(), padding(0, 4, 0, 4)]}
            verticalAlignment="center"
            horizontalArrangement={{ spacedBy: 8 }}
          >
            <Box
              modifiers={[size(8, 8), background(row.color), cornerRadius(4)]}
            />
            <Text
              color="#fafafa"
              maxLines={1}
              overflow="ellipsis"
              style={{ fontSize: 14 }}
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
            <Text color="#b9b9c1" style={{ fontSize: 13 }}>
              {p.line}
            </Text>
          ) : null}
        </Column>
      )}
      <Spacer modifiers={[fillMaxSize()]} />
      <Row modifiers={[fillMaxWidth()]} horizontalArrangement="spaceBetween">
        <Text color="#8b8b94" style={{ fontSize: 11 }}>
          {p.more ? `+${p.more} more` : ""}
        </Text>
        <Text color="#8b8b94" style={{ fontSize: 11 }}>
          {p.servers}
        </Text>
      </Row>
    </Column>
  );
};

const Deploy = (p: DeployCard) => {
  "widget";
  const head = (
    <Row modifiers={[fillMaxWidth()]} horizontalArrangement="spaceBetween">
      <Text color="#8b8b94" maxLines={1} style={{ fontSize: 12 }}>
        {`Dock · ${p.where}`}
      </Text>
      <Text color="#8b8b94" style={{ fontSize: 12, fontFamily: "monospace" }}>
        {p.elapsed}
      </Text>
    </Row>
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
    <LinearProgressIndicator
      progress={p.phase === "live" ? 1 : (p.step + 0.5) / 4}
      color={p.bars[p.step] ?? "#fafafa"}
      trackColor="#2c2c30"
      modifiers={[fillMaxWidth(), height(4), padding(0, 6, 0, 4)]}
    />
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
            color={i === 0 && p.phase === "failed" ? "#e4e4e7" : "#b9b9c1"}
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
