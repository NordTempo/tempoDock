import * as Notifications from "expo-notifications";
import { router } from "expo-router";
import * as WebBrowser from "expo-web-browser";
import { useEffect, useRef } from "react";
import { Platform } from "react-native";
import type { Account } from "../api/accounts.ts";
import { api, done } from "../api/client.ts";
import { pushTarget } from "./target.ts";

/** Whether this build can push at all: not the web build for screenshots. */
export const canPush = Platform.OS !== "web";

if (canPush) {
  Notifications.setNotificationHandler({
    handleNotification: async () => ({
      shouldShowBanner: true,
      shouldShowList: true,
      shouldPlaySound: true,
      shouldSetBadge: false,
    }),
  });
  // Both buttons open the app: Face ID can only ask in front, and a
  // button that leaves the app closed never reaches it once killed.
  const opens = { opensAppToForeground: true, isAuthenticationRequired: true };
  void Notifications.setNotificationCategoryAsync("approval", [
    {
      identifier: "deny",
      buttonTitle: "Deny",
      options: { ...opens, isDestructive: true },
    },
    { identifier: "approve", buttonTitle: "Approve", options: opens },
  ]);
}

/**
 * This phone's Expo push token, asking for permission first when `ask`
 * is set and the person can still be asked. Undefined without
 * permission, or in a build that can't push (no EAS project id, a
 * simulator).
 */
async function pushToken(ask: boolean): Promise<string | undefined> {
  let permission = await Notifications.getPermissionsAsync();
  if (!permission.granted && ask && permission.canAskAgain) {
    permission = await Notifications.requestPermissionsAsync();
  }
  if (!permission.granted) return undefined;
  if (Platform.OS === "android") {
    await Notifications.setNotificationChannelAsync("default", {
      name: "Alerts",
      importance: Notifications.AndroidImportance.HIGH,
    });
  }
  try {
    return (await Notifications.getExpoPushTokenAsync()).data;
  } catch {
    return undefined;
  }
}

/**
 * Registers this phone for pushes with every signed-in account: all of
 * them at launch, and each one as it signs in. Permission is asked for
 * after a sign-in, never at launch. A tapped push opens the screen it is
 * about, an error alert's issue page in the browser; Approve or Deny on one opens its alert to decide there, behind
 * Face ID. Call once, from the root layout, on a build that can push.
 */
export function usePush(accounts: readonly Account[] | undefined) {
  const atLaunch = useRef<ReadonlySet<string>>(undefined);
  const registered = useRef(new Map<string, string>());
  useEffect(() => {
    if (!accounts) return;
    atLaunch.current ??= new Set(accounts.map((a) => a.key));
    const launched = atLaunch.current;
    const fresh = accounts.filter(
      (a) => registered.current.get(a.key) !== a.token,
    );
    if (fresh.length === 0) return;
    for (const a of fresh) registered.current.set(a.key, a.token);
    void (async () => {
      const token = await pushToken(fresh.some((a) => !launched.has(a.key)));
      if (!token) return;
      for (const a of fresh) {
        done(
          api(a).PUT("/api/v1/me/phone", {
            body: { push_token: token, account: a.key },
          }),
        ).catch(() => registered.current.delete(a.key));
      }
    })();
  }, [accounts]);

  const response = Notifications.useLastNotificationResponse();
  useEffect(() => {
    if (!response || !accounts) return;
    Notifications.clearLastNotificationResponse();
    const target = pushTarget(
      response.notification.request.content.data,
      accounts,
      response.actionIdentifier,
    );
    if (!target) return;
    void (async () => {
      await Promise.resolve()
        .then(() => WebBrowser.dismissBrowser())
        .catch(() => undefined);
      if (typeof target === "object" && "web" in target)
        await WebBrowser.openBrowserAsync(target.web);
      else router.push(target);
    })();
  }, [response, accounts]);
}

/** Stops an account's pushes to this phone, before it signs out. */
export const unregisterPhone = (account: Account) =>
  done(api(account).DELETE("/api/v1/me/phone")).catch(() => undefined);
