import { after } from "node:test";
import { createServer } from "vite";

/**
 * Loads modules of the app in a unit test, as the app imports them: with
 * just enough of a page for the ones that need no DOM. Put what a module
 * reads while it loads (a fetch of your own) on globalThis first.
 *
 *     const load = await appModules();
 *     const { body } = await load<typeof import("./client.ts")>("/src/api/client.ts");
 */
export async function appModules() {
  const kept = new Map<string, string>();
  const localStorage = {
    getItem: (key: string) => kept.get(key) ?? null,
    setItem: (key: string, value: string) => void kept.set(key, value),
    removeItem: (key: string) => void kept.delete(key),
  };
  const location = new URL("http://dock.test/");
  Object.assign(globalThis, { location, localStorage, window: globalThis });
  const vite = await createServer({
    configFile: false,
    appType: "custom",
    logLevel: "error",
    optimizeDeps: { noDiscovery: true },
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
  });
  after(() => vite.close());
  return async <T>(path: string) => (await vite.ssrLoadModule(path)) as T;
}
