/** What needs a look, after the name of the tab or view it is on. */
export const Warning = ({ word, says }: { word: string; says: string }) => (
  <span
    className="ml-1.5 text-xs text-warn"
    role="img"
    aria-label={`, ${says}`}
    title={says}
  >
    ▲ {word}
  </span>
);

/** How many errors are open, after the name of a tab or view; nothing for none. */
export const ErrorCount = ({ count }: { count: number | undefined }) =>
  !!count && (
    <span className="ml-1.5 text-xs text-fail tabular-nums">
      <span className="sr-only">, </span>
      {count}
      <span className="sr-only"> open</span>
    </span>
  );
