import { notify } from "./notice";

/**
 * Copies text to the clipboard, also on a plain http page, where browsers
 * offer no navigator.clipboard. Call it from a click or key handler. True
 * once it is copied; otherwise a notice says it wasn't.
 */
export async function copyText(text: string): Promise<boolean> {
  const copied = window.isSecureContext
    ? await navigator.clipboard.writeText(text).then(
        () => true,
        () => copySelected(text),
      )
    : copySelected(text);
  if (!copied) notify("The browser didn't copy it", "fail");
  return copied;
}

function copySelected(text: string) {
  const focused = document.activeElement;
  const box = document.createElement("textarea");
  box.value = text;
  box.readOnly = true;
  box.className = "fixed top-0 opacity-0";
  (focused?.closest("dialog") ?? document.body).append(box);
  box.select();
  const copied = document.execCommand("copy");
  box.remove();
  if (focused instanceof HTMLElement) focused.focus({ preventScroll: true });
  return copied;
}
