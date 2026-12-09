import { router } from "expo-router";
import { Alert, Platform, ScrollView, View } from "react-native";
import { SafeAreaView } from "react-native-safe-area-context";
import {
  type Account,
  useAccountActions,
  useAccounts,
} from "../../api/accounts.ts";
import { api, done } from "../../api/client.ts";
import { host } from "../../ui/describe.ts";
import { Button, Row, Section, s, Title } from "../../ui/kit.tsx";

export default function You() {
  const accounts = useAccounts() ?? [];
  const { remove } = useAccountActions();

  const signOut = async (account: Account) => {
    await done(api(account).DELETE("/api/v1/me/token")).catch(() => undefined);
    await remove(account.key);
  };
  const confirm = (account: Account) => {
    const what = `Sign out of ${account.org} on ${host(account.server)}?`;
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
            sub={`${a.user} · ${a.org}`}
            right="Sign out"
            onPress={() => confirm(a)}
          />
        ))}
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
