import * as LocalAuthentication from "expo-local-authentication";
import { Platform } from "react-native";

const cancelled = new Set(["user_cancel", "system_cancel", "app_cancel"]);

/** Whether the app can ask for Face ID or the passcode: not on the web build. */
export const canAsk = Platform.OS !== "web";

/**
 * Asks whoever holds the phone to show it is its owner (Face ID, a
 * fingerprint or the passcode) before an action. Resolves false when they
 * cancel and throws when the phone can't tell. The web build has no Face
 * ID and asks nothing.
 */
export async function owner(prompt: string): Promise<boolean> {
  if (!canAsk) return true;
  const level = await LocalAuthentication.getEnrolledLevelAsync();
  if (level === LocalAuthentication.SecurityLevel.NONE) {
    throw new Error("Set a passcode on this phone to act from it.");
  }
  const result = await LocalAuthentication.authenticateAsync({
    promptMessage: prompt,
  });
  if (result.success) return true;
  if (cancelled.has(result.error)) return false;
  throw new Error(
    result.error === "lockout"
      ? "Face ID is locked after too many tries. Unlock the phone with its passcode, then try again."
      : "The phone couldn't confirm it's you.",
  );
}
