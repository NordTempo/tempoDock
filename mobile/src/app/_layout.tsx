import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { DarkTheme, Stack, ThemeProvider } from "expo-router";
import { StatusBar } from "expo-status-bar";
import { type Account, useAccounts } from "../api/accounts.ts";
import { useLive } from "../data/live.ts";
import { Lockscreen } from "../lockscreen";
import { color } from "../ui/theme.ts";

const client = new QueryClient({
  defaultOptions: { queries: { staleTime: 30_000, retry: 1 } },
});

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
    <QueryClientProvider client={client}>
      <ThemeProvider value={theme}>
        <StatusBar style="light" />
        <Live />
        <Lockscreen />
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
    </QueryClientProvider>
  );
}

const none: Account[] = [];

function Live() {
  useLive(useAccounts() ?? none);
  return null;
}
