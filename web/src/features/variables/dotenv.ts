/**
 * A quoted value and the rest of its last line: what double quotes hold,
 * what single quotes hold, what follows.
 */
const quoted = /^[ \t]*(?:"((?:[^"\\]|\\[\s\S])*)"|'([^']*)')([^\n]*)/;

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
  const rows = text.split(/\r?\n/);
  for (let i = 0; i < rows.length; i++) {
    const line = (rows[i] ?? "").trim().replace(/^export\s+/, "");
    if (!line || line.startsWith("#")) continue;
    const eq = line.indexOf("=");
    const name = line.slice(0, Math.max(eq, 0)).trim();
    const value = line.slice(eq + 1).trim();
    if (!name) {
      unread.push(i + 1);
      continue;
    }
    if (!/^["']/.test(value)) {
      vars.push({ name, value: value.replace(/\s+#.*$/, "") });
      continue;
    }
    const rest = rows.slice(i).join("\n");
    const match = quoted.exec(rest.slice(rest.indexOf("=") + 1));
    if (!match || !/^\s*(#|$)/.test(match[3] ?? "")) {
      unread.push(i + 1);
      continue;
    }
    i += match[0].split("\n").length - 1;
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
