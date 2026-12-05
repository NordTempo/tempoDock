/**
 * Quotes a value for a POSIX shell, for the `dock` commands CLI hints
 * show: plain words stay as they are, anything else goes in single quotes,
 * where only a single quote needs care. JSON quotes aren't shell quotes:
 * `$` and backticks still expand inside them.
 */
export function shellQuote(value: string): string {
  if (/^[\w@%+=:,./-]+$/.test(value)) return value;
  return `'${value.replaceAll("'", `'\\''`)}'`;
}
