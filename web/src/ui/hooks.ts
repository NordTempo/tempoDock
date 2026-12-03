import {
  type EffectCallback,
  type RefObject,
  useCallback,
  useEffect,
  useEffectEvent,
  useState,
} from "react";

// The UI's named effects. Biome refuses useEffect and useLayoutEffect
// anywhere else (biome.json): most effects are derived state, a fetch, or
// work that belongs in the event handler that changed something, and the
// rest repeat these few. Before adding one here, check that none of
// those fit.

/**
 * Runs `effect` once after the component mounts, and its cleanup when it
 * unmounts: starting what the component owns (an editor, a terminal, a
 * registration, an upload it was opened for). Never to react to props or
 * state: derive those while rendering, key the component, or act in the
 * handler that changed them.
 */
export function useMountEffect(effect: EffectCallback) {
  const run = useEffectEvent(effect);
  useEffect(() => run(), []);
}

type ListenerOptions = {
  /** Listens only while true (a popup only while open). */
  enabled?: boolean;
  capture?: boolean;
  passive?: boolean;
};

/**
 * Listens to a window or document event while mounted (and `enabled`).
 * The handler always sees the latest props; it doesn't resubscribe.
 */
export function useEventListener<K extends keyof WindowEventMap>(
  target: Window,
  type: K,
  handler: (event: WindowEventMap[K]) => void,
  options?: ListenerOptions,
): void;
export function useEventListener<K extends keyof DocumentEventMap>(
  target: Document,
  type: K,
  handler: (event: DocumentEventMap[K]) => void,
  options?: ListenerOptions,
): void;
export function useEventListener(
  target: Window | Document,
  type: string,
  handler: (event: Event) => void,
  { enabled = true, capture = false, passive = false }: ListenerOptions = {},
) {
  const onEvent = useEffectEvent(handler);
  useEffect(() => {
    if (!enabled) return;
    const listener = (event: Event) => onEvent(event);
    target.addEventListener(type, listener, { capture, passive });
    return () => target.removeEventListener(type, listener, { capture });
  }, [target, type, enabled, capture, passive]);
}

/**
 * Calls `onResize` with the element when it appears and whenever its size
 * changes: no listener runs while the size holds still. Returns the ref
 * callback to put on the element, which also fills `ref` when given.
 *
 *   const header = useResizeObserver<HTMLDivElement>((el) => ...);
 *   <div ref={header}>
 */
export function useResizeObserver<T extends Element>(
  onResize: (element: T) => void,
  ref?: RefObject<T | null>,
) {
  const resized = useEffectEvent(onResize);
  return useCallback(
    (el: T | null) => {
      if (ref) ref.current = el;
      if (!el) return;
      resized(el);
      const observer = new ResizeObserver(() => resized(el));
      observer.observe(el);
      return () => {
        observer.disconnect();
        if (ref) ref.current = null;
      };
    },
    [ref],
  );
}

/**
 * Hands focus back, on unmount, to whatever had it when the component
 * first rendered (a panel or palette going back to the button that
 * opened it).
 */
export function useRestoreFocus() {
  // Taken while rendering: a dialog focuses its own field before effects run.
  const [previous] = useState(() => document.activeElement);
  useEffect(
    () => () => {
      if (previous instanceof HTMLElement && previous.isConnected)
        previous.focus();
    },
    [previous],
  );
}

/**
 * A ref callback that focuses the element when it appears: a field opened
 * by a click (`<input ref={focusOnMount} />`). Stable, so React calls it
 * only when the element attaches. Biome's noAutofocus refuses autoFocus,
 * which also doesn't work inside a dialog opened by showModal.
 */
export const focusOnMount = (el: HTMLElement | null) => el?.focus();

/**
 * Brings what a link points into the page at into view: `show(target)`
 * runs when the page first renders with a target (a #hash, ?edit=port)
 * and each time it changes. Pass undefined while what it points at is
 * still loading.
 */
export function useLinkedTarget(
  target: string | undefined,
  show: (target: string) => void,
) {
  const onTarget = useEffectEvent(show);
  useEffect(() => {
    if (target) onTarget(target);
  }, [target]);
}

/**
 * A one-shot timer the component owns: `start(fn, ms)` replaces one still
 * pending, `clear()` stops it, and unmounting clears it. For short UI
 * delays ("Copied" for a moment, a hint after a hover), never for polling.
 */
export function useTimeout() {
  const [timer] = useState(() => {
    let id: ReturnType<typeof setTimeout> | undefined;
    return {
      start(fn: () => void, ms: number) {
        clearTimeout(id);
        id = setTimeout(fn, ms);
      },
      clear: () => clearTimeout(id),
    };
  });
  useMountEffect(() => timer.clear);
  return timer;
}

/**
 * True once `on` has stayed true for `ms`, false as soon as it turns
 * false: a state shown only when it lasts (the live stream down for a
 * while, not a blip). One timer per change of `on`.
 */
export function useDelayed(on: boolean, ms: number) {
  const [late, setLate] = useState(false);
  useEffect(() => {
    if (!on) return;
    const timer = setTimeout(() => setLate(true), ms);
    return () => {
      clearTimeout(timer);
      setLate(false);
    };
  }, [on, ms]);
  return on && late;
}

/**
 * Whether `value` differs from the previous render's, for resetting state
 * when a prop changes without an effect:
 *
 *   if (useChanged(chart) && !chart) setPick(null);
 *
 * React reruns the component at once with the new state, before painting.
 * `value` must be the same between renders until it really changes (a
 * primitive, a prop, a memoized value): one made fresh on every render
 * (`[]`, `{...}`) changes every time and loops until React gives up.
 */
export function useChanged<T>(value: T) {
  // Wrapped: React would call a function value as an initializer or updater.
  const [seen, setSeen] = useState(() => value);
  if (Object.is(seen, value)) return false;
  setSeen(() => value);
  return true;
}

/**
 * Calls `fn` every `ms` while `ms` isn't null: only for a clock the user
 * started and that stops by itself (a replay playing, Follow on the
 * Health view). Nothing polls the API: live data comes from
 * src/data/live.ts.
 */
export function useInterval(fn: () => void, ms: number | null) {
  const tick = useEffectEvent(fn);
  useEffect(() => {
    if (ms === null) return;
    const timer = setInterval(() => tick(), ms);
    return () => clearInterval(timer);
  }, [ms]);
}
