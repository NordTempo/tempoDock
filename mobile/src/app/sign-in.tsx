import * as Clipboard from "expo-clipboard";
import { router, useLocalSearchParams } from "expo-router";
import * as WebBrowser from "expo-web-browser";
import { useEffect, useRef, useState } from "react";
import {
  KeyboardAvoidingView,
  Platform,
  StyleSheet,
  Text,
  TextInput,
  View,
} from "react-native";
import { SafeAreaView } from "react-native-safe-area-context";
import {
  accountKey,
  useAccountActions,
  useAccounts,
  usePlatformLogins,
} from "../api/accounts.ts";
import { anonymous, body, done, list } from "../api/client.ts";
import type { Org } from "../api/schema.ts";
import { Button, Failure, Muted, Row, s, Title } from "../ui/kit.tsx";
import { color, mono } from "../ui/theme.ts";

const apiVersion = "v1";

type Login = { origin: string; token: string; user?: string };

type Step =
  | { name: "server" }
  | { name: "approve"; code: string; page: string; platform?: boolean }
  | { name: "org"; login: Login; orgs: Org[] }
  | { name: "platform"; origin: string };

/**
 * Signs in to a Dock server the way `dock login` does: the server shows a
 * code, the user approves it on the server's page in the browser (where
 * passkeys and two-factor work), and the app collects a 90 day token.
 * Someone with a platform role is then offered the platform's alerts,
 * which take a platform login: a second approval, as with
 * `dock login --platform`. A link can fill the server in:
 * dock://sign-in?server=dock.example.com.
 */
export default function SignIn() {
  const accounts = useAccounts() ?? [];
  const platformLogins = usePlatformLogins() ?? [];
  const { add } = useAccountActions();
  const linked = useLocalSearchParams<{ server?: string }>().server;
  const [server, setServer] = useState(linked ?? "");
  const [step, setStep] = useState<Step>({ name: "server" });
  const [error, setError] = useState<string>();
  const cancel = useRef<AbortController>(null);

  // A link (dock://sign-in?server=…) fills the server in; Continue is
  // still the user's, so a link alone never contacts a server.
  useEffect(() => {
    if (linked) setServer(linked);
  }, [linked]);
  useEffect(() => () => cancel.current?.abort(), []);

  /**
   * Runs one attempt; a newer attempt or Back makes it drop out quietly.
   * A failure shows on the `failed` step.
   */
  const attempt = async (
    run: (signal: AbortSignal) => Promise<void>,
    failed: Step = { name: "server" },
  ) => {
    setError(undefined);
    cancel.current?.abort();
    const abort = new AbortController();
    cancel.current = abort;
    try {
      await run(abort.signal);
    } catch (e) {
      if (abort.signal.aborted) return;
      setError(e instanceof Error ? e.message : String(e));
      setStep(failed);
    }
  };

  /** Starts a browser approval, shows its code, and waits for it. */
  const approval = async (
    origin: string,
    platform: boolean,
    signal: AbortSignal,
  ) => {
    const started = await body(
      anonymous(origin).POST("/api/v1/auth/cli", {
        body: {
          client_name:
            Platform.OS === "ios" ? "Dock for iPhone" : "Dock for Android",
          hostname: "phone",
          os: `${Platform.OS}/${Platform.Version}`,
          platform,
          approver: !platform,
        },
        signal,
      }),
    );
    alive(signal);
    await Clipboard.setStringAsync(started.user_code);
    alive(signal);
    setStep({
      name: "approve",
      code: started.user_code,
      page: started.verification_url,
      platform,
    });
    void WebBrowser.openBrowserAsync(started.verification_url);
    const login = await approved(origin, started.device_code, signal);
    WebBrowser.dismissBrowser();
    return login;
  };

  const finish = async (login: Login, org: string, signal: AbortSignal) => {
    const me = await body(
      anonymous(login.origin, login.token).GET("/api/v1/me", {
        params: { query: { org } },
        signal,
      }),
    );
    alive(signal);
    if (!me.org) throw new Error("This login acts in no organization.");
    await add({
      key: accountKey(login.origin, me.org),
      server: login.origin,
      org: me.org,
      user: login.user || me.email || me.org,
      operator: me.operator,
      token: login.token,
    });
    alive(signal);
    const offer =
      me.user_platform &&
      !platformLogins.some((p) => p.server === login.origin);
    if (offer) setStep({ name: "platform", origin: login.origin });
    else router.replace("/");
  };

  const addPlatform = (origin: string) =>
    attempt(
      async (signal) => {
        const login = await approval(origin, true, signal);
        const me = await body(
          anonymous(origin, login.token).GET("/api/v1/me", { signal }),
        );
        alive(signal);
        if (!me.platform_login || !me.platform) {
          throw new Error("This login doesn't run the platform.");
        }
        await add({
          key: accountKey(origin, ""),
          server: origin,
          org: "",
          user: login.user || me.email || me.name,
          operator: me.platform === "operator",
          platform: me.platform,
          token: login.token,
        });
        alive(signal);
        router.replace("/");
      },
      { name: "platform", origin },
    );

  const start = () =>
    attempt(async (signal) => {
      const origin = serverOrigin(server);
      const client = anonymous(origin);
      const version = await body(client.GET("/api/v1/version", { signal }));
      alive(signal);
      if (version.api_version !== apiVersion) {
        throw new Error(
          `The server speaks API ${version.api_version}, this app ${apiVersion}. Update the older one.`,
        );
      }
      const { token, user } = await approval(origin, false, signal);
      const login = { origin, token, user };
      const orgs = await list(
        anonymous(origin, token).GET("/api/v1/orgs", { signal }),
      );
      alive(signal);
      const [only] = orgs;
      if (!only) throw new Error("You're in no organization on this server.");
      if (orgs.length === 1) return finish(login, only.slug, signal);
      setStep({ name: "org", login, orgs });
    });

  const pick = (login: Login, org: string) =>
    attempt((signal) => finish(login, org, signal));

  const back = () => {
    cancel.current?.abort();
    if (step.name === "org") {
      const { origin, token } = step.login;
      void done(anonymous(origin, token).DELETE("/api/v1/me/token")).catch(
        () => undefined,
      );
    }
    if (step.name === "approve" && step.platform) {
      router.replace("/");
      return;
    }
    setStep({ name: "server" });
  };

  return (
    <SafeAreaView style={s.page}>
      <KeyboardAvoidingView behavior="padding" style={[s.list, { flex: 1 }]}>
        <Title>
          {step.name === "approve" && step.platform ? "Platform" : "Sign in"}
        </Title>
        {step.name === "server" ? (
          <>
            <Muted>
              Your Dock server's address, as you open it in a browser.
            </Muted>
            <TextInput
              accessibilityLabel="Server address"
              testID="server"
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
        ) : step.name === "platform" ? (
          <>
            <Muted>
              You run this server's platform. Its alerts (servers, Dock itself)
              need one more approval.
            </Muted>
            {error ? <Failure>{error}</Failure> : null}
            <View style={styles.actions}>
              <Button
                primary
                label="Add platform alerts"
                onPress={() => void addPlatform(step.origin)}
              />
              <Button
                label="Not now"
                onPress={() => {
                  cancel.current?.abort();
                  router.replace("/");
                }}
              />
            </View>
          </>
        ) : step.name === "org" ? (
          <>
            <Muted>Which organization is this phone for?</Muted>
            <View style={{ marginTop: 14 }}>
              {step.orgs.map((o) => (
                <Row
                  key={o.slug}
                  title={o.name}
                  sub={`${o.slug} · ${o.role}`}
                  onPress={() => void pick(step.login, o.slug)}
                />
              ))}
            </View>
            <View style={styles.actions}>
              <Button label="Back" onPress={back} />
            </View>
          </>
        ) : (
          <>
            <Muted>
              {step.platform
                ? "Approve the platform login on the page that opened, with this code."
                : "Sign in on the page that opened, paste this code there and approve."}
            </Muted>
            <Text
              style={styles.code}
              testID="login-code"
              accessibilityLabel={step.code.split("").join(" ")}
            >
              {step.code}
            </Text>
            <Muted style={{ textAlign: "center" }}>
              Copied. Waiting for your approval.
            </Muted>
            <View style={styles.actions}>
              <Button
                primary
                label="Open the page again"
                onPress={() => void WebBrowser.openBrowserAsync(step.page)}
              />
              <Button label={step.platform ? "Skip" : "Back"} onPress={back} />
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

/** Throws once the attempt was dropped, so it changes nothing after. */
function alive(signal: AbortSignal) {
  if (signal.aborted) throw new Error("Canceled.");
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
    minHeight: 50,
    paddingVertical: 12,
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
