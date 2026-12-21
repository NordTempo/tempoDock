import type { ReactNode } from "react";

const showModal = (d: HTMLDialogElement | null) => {
  if (!d || d.open) return;
  d.showModal();
  (
    d.querySelector<HTMLElement>("[autofocus], [data-autofocus]") ??
    d.querySelector<HTMLElement>("input:not([type=hidden]), select, textarea")
  )?.focus();
};

/** What a dialog's close button shows: the Esc key, or Close on a touch screen. */
export function CloseHint() {
  return (
    <>
      <kbd>esc</kbd>
      <span className="hidden text-xs pointer-coarse:inline">Close</span>
    </>
  );
}

/**
 * A modal window on the native <dialog>: focus trap, Esc to close and the
 * top layer come from the browser; the element marked autofocus, else
 * the first field, gets focus. Render it only while open; closing
 * (Esc, the backdrop, or the caller's own buttons) calls onClose, and the
 * caller unmounts it. Forms inside use their own submit button.
 * `bare` drops the title bar and padding for windows that lay out their
 * own (the command palette); `className` then places and sizes it.
 */
export function Dialog({
  title,
  onClose,
  children,
  wide,
  bare,
  className,
}: {
  title: string;
  onClose: () => void;
  children: ReactNode;
  wide?: boolean;
  bare?: boolean;
  className?: string;
}) {
  return (
    <dialog
      ref={showModal}
      aria-label={title}
      onClose={(e) => e.target === e.currentTarget && onClose()}
      onCancel={(e) => {
        if (e.target !== e.currentTarget) return;
        e.preventDefault();
        onClose();
      }}
      onMouseDown={(e) => e.target === e.currentTarget && onClose()}
      className={`dlg w-full rounded-panel border border-edge bg-panel p-0 text-left whitespace-normal text-fg ${className ?? `m-auto ${wide ? "max-w-[640px]" : "max-w-[500px]"}`}`}
    >
      {bare ? (
        children
      ) : (
        <>
          <div className="flex items-center justify-between border-b border-line px-5 py-3">
            <h2 className="text-md font-semibold">{title}</h2>
            <button
              type="button"
              aria-label="esc, close"
              className="grid min-h-[24px] min-w-[32px] place-items-center rounded-ctl text-faint hover:text-fg"
              onClick={onClose}
            >
              <CloseHint />
            </button>
          </div>
          <div className="px-5 py-4">{children}</div>
        </>
      )}
    </dialog>
  );
}
