import { router } from "expo-router";
import { useState } from "react";
import { Alert, Platform, ScrollView, View } from "react-native";
import { SafeAreaView } from "react-native-safe-area-context";
import {
  type Account,
  useAccountActions,
  useAccounts,
  usePlatformLogins,
} from "../../api/accounts.ts";
import { ApiError, api, done } from "../../api/client.ts";
import { host } from "../../ui/describe.ts";
import { Button, Failure, Row, Section, s, Title } from "../../ui/kit.tsx";

export default function You() {
  const orgs = useAccounts() ?? [];
  const platformLogins = usePlatformLogins() ?? [];
  const accounts = [...orgs, ...platformLogins];
  const { remove } = useAccountActions();
  const [error, setError] = useState<string>();

  const signOut = async (account: Account) => {
    setError(undefined);
    try {
      await done(api(account).DELETE("/api/v1/me/token"));
    } catch (e) {
      // A token the server no longer knows is as good as revoked.
      if (!(e instanceof ApiError && e.status === 401)) {
        const message = e instanceof Error ? e.message : String(e);
        keepOrForget(account, message);
        return;
      }
    }
    await remove(account.key);
    // A server's platform login goes with its last organization.
    const platform = platformLogins.find((p) => p.server === account.server);
    const last = !orgs.some(
      (a) => a.key !== account.key && a.server === account.server,
    );
    if (!account.platform && platform && last) await signOut(platform);
  };
  const keepOrForget = (account: Account, message: string) => {
    const what = `Couldn't revoke the token on ${host(account.server)}: ${message}`;
    if (Platform.OS === "web") {
      setError(what);
      return;
    }
    Alert.alert(
      "Still signed in",
      `${what} Try again later, or forget it here and revoke it on the server.`,
      [
        { text: "Keep", style: "cancel" },
        {
          text: "Forget",
          style: "destructive",
          onPress: () => void remove(account.key),
        },
      ],
    );
  };
  const confirm = (account: Account) => {
    const what = `Sign out of ${account.org || "the platform"} on ${host(account.server)}?`;
    if (Platform.OS === "web") {
      void signOut(account);
      return;
    }
    Alert.alert(what, "The app's token for it is revoked.", [
      { text: "Cancel", style: "cancel" },
      {
        text: "Sign out",
        style: "destructive",
        onPress: () => void signOut(account),
      },
    ]);
  };

  return (
    <SafeAreaView style={s.page} edges={["top"]}>
      <ScrollView contentContainerStyle={s.list}>
        <Title>You</Title>
        <Section>Signed in</Section>
        {accounts.map((a) => (
          <Row
            key={a.key}
            title={host(a.server)}
            sub={`${a.user} · ${a.platform ? `platform ${a.platform}` : a.org}`}
            right="Sign out"
            onPress={() => confirm(a)}
          />
        ))}
        {error ? <Failure>{error}</Failure> : null}
        <View style={{ marginTop: 20 }}>
          <Button
            label="Add a server"
            onPress={() => router.push("/sign-in")}
          />
        </View>
      </ScrollView>
    </SafeAreaView>
  );
}
