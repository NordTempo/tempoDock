import AsyncStorage from "@react-native-async-storage/async-storage";
import { createAsyncStoragePersister } from "@tanstack/query-async-storage-persister";
import { QueryClient } from "@tanstack/react-query";
import { PersistQueryClientProvider } from "@tanstack/react-query-persist-client";
import Constants from "expo-constants";
import { DarkTheme, Stack, ThemeProvider } from "expo-router";
import { StatusBar } from "expo-status-bar";
import { type Account, loadAccounts, useAccounts } from "../api/accounts.ts";
import { useLive } from "../data/live.ts";
import { deserialize, persisted, serialize } from "../data/persist.ts";
import { Lockscreen } from "../lockscreen";
import { canPush, usePush } from "../push/push.ts";
import { color } from "../ui/theme.ts";

const day = 24 * 60 * 60 * 1000;

const client = new QueryClient({
  defaultOptions: { queries: { staleTime: 30_000, gcTime: day, retry: 1 } },
});

// The app opens on what it showed last time, then refreshes it.
const persistOptions = {
  persister: createAsyncStoragePersister({
    storage: AsyncStorage,
    key: "dock.cache",
    serialize,
    deserialize: async (text) => deserialize(text, await loadAccounts()),
  }),
  maxAge: day,
  buster: Constants.expoConfig?.version,
  dehydrateOptions: { shouldDehydrateQuery: persisted },
};

export const unstable_settings = { initialRouteName: "(tabs)" };

const theme = {
  ...DarkTheme,
  colors: {
    ...DarkTheme.colors,
    background: color.page,
    card: color.page,
    border: color.line,
    primary: color.info,
    text: color.fg,
  },
};

export default function Root() {
  return (
    <PersistQueryClientProvider client={client} persistOptions={persistOptions}>
      <ThemeProvider value={theme}>
        <StatusBar style="light" />
        <Live />
        <Lockscreen />
        {canPush ? <Push /> : null}
        <Stack
          screenOptions={{
            headerShown: false,
            contentStyle: { backgroundColor: color.page },
          }}
        >
          <Stack.Screen name="(tabs)" />
          <Stack.Screen name="sign-in" />
          <Stack.Screen
            name="alert/[account]/[id]"
            options={{ headerShown: true, title: "", headerBackTitle: "Back" }}
          />
        </Stack>
      </ThemeProvider>
    </PersistQueryClientProvider>
  );
}

const none: Account[] = [];

function Live() {
  useLive(useAccounts() ?? none);
  return null;
}

function Push() {
  usePush(useAccounts());
  return null;
}
