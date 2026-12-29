/**
 * A quoted value and the rest of its last line: what double quotes hold,
 * what single quotes hold, what follows.
 */
const quoted = /^(?:"((?:[^"\\]|\\[\s\S])*)"|'([^']*)')([^\n]*)/;

const escapes: Partial<Record<string, string>> = { n: "\n", r: "\r", t: "\t" };

/**
 * Parses .env text as `dock env import` does: KEY=value lines, `export`
 * prefixes, # comments, and single- or double-quoted values that may span
 * lines (double quotes understand \n, \r, \t, \", \$ and \\). `unread` has
 * the numbers of the lines that aren't variables.
 */
export function parseDotenv(text: string) {
  const vars: Array<{ name: string; value: string }> = [];
  const unread: number[] = [];
  let rest = text.replaceAll("\r\n", "\n");
  for (let at = 1; rest; at++) {
    const here = rest;
    const newline = here.indexOf("\n");
    const end = newline < 0 ? here.length : newline;
    rest = here.slice(end + 1);
    const line = here
      .slice(0, end)
      .trim()
      .replace(/^export\s+/, "");
    if (!line || line.startsWith("#")) continue;
    const eq = line.indexOf("=");
    const name = line.slice(0, Math.max(eq, 0)).trim();
    const value = line.slice(eq + 1).trim();
    if (!name) {
      unread.push(at);
      continue;
    }
    if (!/^["']/.test(value)) {
      vars.push({ name, value: value.replace(/\s+#.*$/, "") });
      continue;
    }
    const from = here.slice(here.indexOf("=") + 1).trimStart();
    const match = quoted.exec(from);
    if (!match || !/^\s*(#|$)/.test(match[3] ?? "")) {
      unread.push(at);
      continue;
    }
    at += match[0].split("\n").length - 1;
    rest = from.slice(match[0].length + 1);
    vars.push({
      name,
      value:
        match[1]?.replace(
          /\\([nrt"$\\])/g,
          (_, c: string) => escapes[c] ?? c,
        ) ??
        match[2] ??
        "",
    });
  }
  return { vars, unread };
}
