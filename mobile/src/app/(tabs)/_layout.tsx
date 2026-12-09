import Feather from "@expo/vector-icons/Feather";
import { Redirect } from "expo-router";
import { Tabs } from "expo-router/tabs";
import type { ComponentProps } from "react";
import { Text, View } from "react-native";
import { SafeAreaView } from "react-native-safe-area-context";
import {
  useAccounts,
  useKeychain,
  usePlatformLogins,
} from "../../api/accounts.ts";
import { useOpenAlerts } from "../../data/queries.ts";
import { plural } from "../../ui/format.ts";
import { Button, Muted, s, Title } from "../../ui/kit.tsx";
import { color } from "../../ui/theme.ts";

type Glyph = ComponentProps<typeof Feather>["name"];

const icon =
  (name: Glyph) =>
  ({ focused }: { focused: boolean }) => (
    <Feather name={name} size={22} color={focused ? color.fg : color.mut} />
  );

export default function TabsLayout() {
  const accounts = useAccounts();
  const platformLogins = usePlatformLogins();
  const keychain = useKeychain();
  const open = useOpenAlerts();
  if (keychain.failed) {
    return <Unreadable error={keychain.failed} retry={keychain.retry} />;
  }
  if (accounts === undefined) return null;
  if (accounts.length === 0 && !platformLogins?.length) {
    return <Redirect href="/sign-in" />;
  }
  return (
    <Tabs
      screenOptions={{
        headerShown: false,
        tabBarAllowFontScaling: false,
        tabBarActiveTintColor: color.fg,
        tabBarInactiveTintColor: color.mut,
        tabBarStyle: {
          backgroundColor: color.page,
          borderTopColor: color.line,
        },
        sceneStyle: { backgroundColor: color.page },
      }}
    >
      <Tabs.Screen
        name="index"
        options={{
          title: "Inbox",
          tabBarIcon: icon("inbox"),
          tabBarBadge: open.data.length || undefined,
          tabBarAccessibilityLabel: open.data.length
            ? `Inbox, ${plural(open.data.length, "open alert")}`
            : "Inbox",
          tabBarBadgeStyle: { backgroundColor: color.fail, color: "#000" },
        }}
      />
      <Tabs.Screen
        name="services"
        options={{ title: "Services", tabBarIcon: icon("layers") }}
      />
      <Tabs.Screen
        name="activity"
        options={{ title: "Activity", tabBarIcon: icon("activity") }}
      />
      <Tabs.Screen
        name="you"
        options={{ title: "You", tabBarIcon: icon("user") }}
      />
    </Tabs>
  );
}

/** The keychain didn't answer: say so instead of asking to sign in again. */
function Unreadable({ error, retry }: { error: Error; retry: () => void }) {
  return (
    <SafeAreaView style={s.page}>
      <View style={s.list}>
        <Title>Dock</Title>
        <View
          style={{
            paddingVertical: 20,
            borderBottomWidth: 1,
            borderBottomColor: color.line,
          }}
        >
          <Text style={{ color: color.fg, fontSize: 22, fontWeight: "600" }}>
            <Text style={{ color: color.fail }}>!</Text> Can't read your
            sign-ins
          </Text>
          <Muted style={{ marginTop: 6 }}>
            The phone's keychain didn't answer: {error.message}
          </Muted>
        </View>
        <View style={{ marginTop: 20 }}>
          <Button primary label="Try again" onPress={retry} />
        </View>
      </View>
    </SafeAreaView>
  );
}
