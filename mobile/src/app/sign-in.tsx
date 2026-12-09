import * as Clipboard from "expo-clipboard";
import { router } from "expo-router";
import * as WebBrowser from "expo-web-browser";
import { useRef, useState } from "react";
import {
  KeyboardAvoidingView,
  Platform,
  StyleSheet,
  Text,
  TextInput,
  View,
} from "react-native";
import { SafeAreaView } from "react-native-safe-area-context";
import { accountKey, useAccountActions, useAccounts } from "../api/accounts.ts";
import { anonymous, body } from "../api/client.ts";
import { Button, Failure, Muted, s, Title } from "../ui/kit.tsx";
import { color, mono } from "../ui/theme.ts";

const apiVersion = "v1";

type Step =
  | { name: "server" }
  | { name: "approve"; code: string; page: string };

/**
 * Signs in to a Dock server the way `dock login` does: the server shows a
 * code, the user approves it on the server's page in the browser (where
 * passkeys and two-factor work), and the app collects a 90 day token.
 */
export default function SignIn() {
  const accounts = useAccounts() ?? [];
  const { add } = useAccountActions();
  const [server, setServer] = useState("");
  const [step, setStep] = useState<Step>({ name: "server" });
  const [error, setError] = useState<string>();
  const cancel = useRef<AbortController>(null);

  const start = async () => {
    setError(undefined);
    cancel.current?.abort();
    const abort = new AbortController();
    cancel.current = abort;
    try {
      const origin = serverOrigin(server);
      const client = anonymous(origin);
      const version = await body(client.GET("/api/v1/version"));
      if (version.api_version !== apiVersion) {
        throw new Error(
          `The server speaks API ${version.api_version}, this app ${apiVersion}. Update the older one.`,
        );
      }
      const login = await body(
        client.POST("/api/v1/auth/cli", {
          body: {
            client_name:
              Platform.OS === "ios" ? "Dock for iPhone" : "Dock for Android",
            hostname: "phone",
            os: `${Platform.OS}/${Platform.Version}`,
          },
        }),
      );
      await Clipboard.setStringAsync(login.user_code);
      setStep({
        name: "approve",
        code: login.user_code,
        page: login.verification_url,
      });
      void WebBrowser.openBrowserAsync(login.verification_url);
      const { token, user } = await approved(
        origin,
        login.device_code,
        abort.signal,
      );
      WebBrowser.dismissBrowser();
      const me = await body(anonymous(origin, token).GET("/api/v1/me"));
      if (!me.org) throw new Error("This login acts in no organization.");
      await add({
        key: accountKey(origin, me.org),
        server: origin,
        org: me.org,
        user: user || me.email || me.org,
        operator: me.operator,
        token,
      });
      router.replace("/");
    } catch (e) {
      if (abort.signal.aborted) return;
      setError(e instanceof Error ? e.message : String(e));
      setStep({ name: "server" });
    }
  };

  const back = () => {
    cancel.current?.abort();
    setStep({ name: "server" });
  };

  return (
    <SafeAreaView style={s.page}>
      <KeyboardAvoidingView behavior="padding" style={[s.list, { flex: 1 }]}>
        <Title>Sign in</Title>
        {step.name === "server" ? (
          <>
            <Muted>
              Your Dock server's address, as you open it in a browser.
            </Muted>
            <TextInput
              value={server}
              onChangeText={setServer}
              placeholder="dock.example.com"
              placeholderTextColor={color.off}
              autoCapitalize="none"
              autoCorrect={false}
              keyboardType="url"
              returnKeyType="go"
              onSubmitEditing={start}
              style={styles.input}
            />
            {error ? <Failure>{error}</Failure> : null}
            <View style={styles.actions}>
              <Button
                primary
                label="Continue"
                onPress={start}
                disabled={!server.trim()}
              />
              {accounts.length ? (
                <Button label="Cancel" onPress={() => router.back()} />
              ) : null}
            </View>
          </>
        ) : (
          <>
            <Muted>
              Sign in on the page that opened, paste this code there and
              approve.
            </Muted>
            <Text style={styles.code}>{step.code}</Text>
            <Muted style={{ textAlign: "center" }}>
              Copied. Waiting for your approval.
            </Muted>
            <View style={styles.actions}>
              <Button
                primary
                label="Open the page again"
                onPress={() => void WebBrowser.openBrowserAsync(step.page)}
              />
              <Button label="Back" onPress={back} />
            </View>
          </>
        )}
      </KeyboardAvoidingView>
    </SafeAreaView>
  );
}

/** The origin of what the user typed, https unless they said otherwise. */
function serverOrigin(typed: string) {
  const text = typed.trim();
  const url = new URL(/^https?:\/\//i.test(text) ? text : `https://${text}`);
  return url.origin;
}

/** Waits (long polls) until the login is approved; its token and approver. */
async function approved(server: string, device: string, signal: AbortSignal) {
  const client = anonymous(server);
  while (!signal.aborted) {
    const res = await body(
      client.POST("/api/v1/auth/cli/wait", {
        body: { device_code: device },
        signal,
      }),
    );
    if (res.status === "approved" && res.token)
      return { token: res.token, user: res.user };
  }
  throw new Error("Canceled.");
}

const styles = StyleSheet.create({
  input: {
    height: 50,
    borderRadius: 12,
    borderWidth: 1,
    borderColor: "#5e5e66",
    color: color.fg,
    paddingHorizontal: 14,
    fontSize: 17,
    marginTop: 14,
  },
  actions: { gap: 10, marginTop: 20 },
  code: {
    color: color.fg,
    fontFamily: mono,
    fontSize: 40,
    letterSpacing: 4,
    textAlign: "center",
    marginTop: 36,
    marginBottom: 8,
  },
});
