import assert from "node:assert/strict";
import { globSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import ts from "typescript";

// Every `dock` command Dock shows people parses against the real command
// tree (web/cli.json, which `dock cli-spec` writes and make check keeps
// current): the docs and README, the guide pages the daemon serves, the
// help topics, the UI's hints and copied commands, and the commands' own
// examples. A command people copy exists, with flags it knows, the
// arguments and required flags it needs, and values its enums and typed
// flags accept. In examples, <x>, ${...}, $VAR, {x} and ALL_CAPS stand
// for a value that is there, "..." for any words, a|b offers
// alternatives and [x] an optional part.

const web = join(dirname(fileURLToPath(import.meta.url)), "../..");
const repo = join(web, "..");

type Flag = {
  short?: string;
  type: string;
  bare?: string;
  values?: string[];
  required?: boolean;
  persistent?: boolean;
};
type Command = {
  aliases?: string[];
  args: [number, number];
  group?: boolean;
  validArgs?: string[];
  validArgsAt?: number;
  flags?: Record<string, Flag>;
  exclusive?: string[][];
  examples?: string[];
};
const spec: Record<string, Command> = JSON.parse(
  readFileSync(join(web, "cli.json"), "utf8"),
).commands;

/** A `dock ...` command shown to people, and where. A code span in prose
 * or a UI string that is only a command and flags (`dock promote`,
 * `dock logs --grep`) mentions them rather than showing a line to run,
 * so only the names must exist. */
type Printed = { at: string; line: string; mention: boolean };

/** Printed commands that are right but don't parse as the test reads
 * them, keyed by the line as it reads it, with why. */
const allowed: Record<string, string> = {
  "dock __wal serve":
    "the daemon's WAL archive helper, run by the daemon itself before the command tree (helperMain)",
  "dock token grant <x>":
    "GrantForm's cli prefix: the form adds the role and grant flags",
  'dock group grant "<x>"':
    "GrantForm's cli prefix: the form adds the role and grant flags",
  "dock service update <x> <x>=<x> -e <x>":
    "the first <x>= is the setting's flag (flag.cli, e.g. --security-headers)",
};

test("every printed dock command parses", () => {
  const all = [...markdownCommands(), ...webCommands(), ...exampleCommands()];
  assert.ok(
    all.length > 500,
    `found only ${all.length} printed commands; did a source move?`,
  );
  const problems: string[] = [];
  for (const c of all) {
    if (c.line in allowed) continue;
    for (const words of alternatives(shellWords(c.line))) {
      const problem = check(words, c.mention);
      if (problem) {
        problems.push(
          `${c.at}: \`${c.line}\`: ${problem}; fix the example or the command`,
        );
        break;
      }
    }
  }
  if (problems.length) assert.fail(problems.join("\n"));
});

// --- the command tree

const children = new Map<string, Map<string, string>>();
for (const [path, c] of Object.entries(spec)) {
  if (!path) continue;
  const i = path.lastIndexOf(" ");
  const parent = i < 0 ? "" : path.slice(0, i);
  const names = children.get(parent) ?? new Map<string, string>();
  for (const n of [path.slice(i + 1), ...(c.aliases ?? [])]) names.set(n, path);
  children.set(parent, names);
}

type Named = Flag & { name: string };

/** The flags path takes: its own and its ancestors' persistent ones, by
 * --name and -s. */
function flagsOf(path: string): Map<string, Named> {
  const out = new Map<string, Named>();
  const add = (name: string, f: Flag) => {
    out.set(`--${name}`, { ...f, name });
    if (f.short) out.set(`-${f.short}`, { ...f, name });
  };
  add("help", { short: "h", type: "bool", bare: "true" });
  const words = path ? path.split(" ") : [];
  for (let i = 0; i <= words.length; i++) {
    const at = words.slice(0, i).join(" ");
    for (const [name, f] of Object.entries(spec[at]?.flags ?? {})) {
      if (i === words.length || f.persistent) add(name, f);
    }
  }
  return out;
}

const commandName = (path: string) => (path ? `dock ${path}` : "dock");

/** What is wrong with words ("dock", "env", "set", "K=v", "-s", "web"),
 * or "". */
function check(words: string[], mention: boolean): string {
  if (words[0] !== "dock") return "does not start with dock";
  let path = "";
  let i = 1;
  for (let w = words[i]; w !== undefined && isWord(w); w = words[++i]) {
    const next = children.get(path)?.get(w);
    if (!next) break;
    path = next;
  }
  const cmd = spec[path];
  if (!cmd) return `${commandName(path)} is missing from web/cli.json`;
  const flags = flagsOf(path);
  const first = words[i];
  if (first !== undefined && isWord(first) && children.has(path)) {
    if (isPlaceholder(first)) return "";
    if (cmd.group) return `unknown command ${first} under ${commandName(path)}`;
  }
  const { rest, open } = anyWords(flags, words.slice(i));
  if (
    (mention && !rest.some(isWord)) ||
    rest.includes("--help") ||
    rest.includes("-h")
  ) {
    const unknown = rest.find(
      (w) => w !== "--" && !isWord(w) && !lookup(flags, w),
    );
    return unknown ? `unknown flag ${unknown} for ${commandName(path)}` : "";
  }
  const parsed = parse(flags, rest);
  if (typeof parsed === "string") return parsed;
  const { args, set, dash } = parsed;
  const valid = validArg(
    path,
    cmd,
    args.slice(0, dash < 0 ? args.length : dash),
  );
  if (open || valid) return valid;
  const [min, max] = cmd.args;
  if (min >= 0 && (args.length < min || (max >= 0 && args.length > max))) {
    const takes =
      min === max ? `${min}` : max < 0 ? `at least ${min}` : `${min} to ${max}`;
    return `${commandName(path)} takes ${takes} argument(s), not ${args.length}`;
  }
  for (const f of new Set(flags.values())) {
    if (f.required && !set.has(f.name))
      return `required flag --${f.name} is missing`;
  }
  for (const group of cmd.exclusive ?? []) {
    if (group.filter((f) => set.has(f)).length > 1)
      return `--${group.join(", --")} can't go together`;
  }
  return "";
}

const isWord = (w: string) => !w.startsWith("-") || w === "-";

function lookup(flags: Map<string, Named>, word: string): Named | undefined {
  const name = word.replace(/=.*/s, "");
  return name.startsWith("--") ? flags.get(name) : flags.get(name.slice(0, 2));
}

const takesValue = (flags: Map<string, Named>, word: string) => {
  const f = lookup(flags, word);
  return (
    !!f &&
    f.bare === undefined &&
    !word.includes("=") &&
    (word.startsWith("--") || word.length === 2)
  );
};

/** Takes out what stands for any words or none: <*> (what a UI
 * expression adds), "..." and a flag whose name is a placeholder
 * (--${kind}), and says whether there were any: then the count of
 * arguments and the required flags aren't known. Right after a flag
 * that takes a value, <*> or ... is that value. */
function anyWords(flags: Map<string, Named>, words: string[]) {
  const rest: string[] = [];
  let open = false;
  for (const w of words) {
    if (w === "<*>" || w === "...") {
      const last = rest.at(-1);
      if (last !== undefined && takesValue(flags, last)) rest.push("<x>");
      else open = true;
    } else if (w.startsWith("-") && isPlaceholder(w.replace(/=.*/s, ""))) {
      open = true;
    } else {
      rest.push(w);
    }
  }
  return { rest, open };
}

/** Parses rest the way pflag does: a flag's value follows = or is the
 * next word; one with a bare value (bool flags, --data) takes it only
 * after =. */
function parse(flags: Map<string, Named>, rest: string[]) {
  const args: string[] = [];
  const set = new Set<string>();
  let dash = -1;
  for (let i = 0; i < rest.length; i++) {
    const w = rest[i] ?? "";
    if (w === "--") {
      dash = args.length;
      args.push(...rest.slice(i + 1));
      break;
    }
    if (isWord(w)) {
      args.push(w);
      continue;
    }
    const eq = w.indexOf("=");
    let name = eq < 0 ? w : w.slice(0, eq);
    let value = eq < 0 ? undefined : w.slice(eq + 1);
    if (!name.startsWith("--") && name.length > 2) {
      value = name.slice(2);
      name = name.slice(0, 2);
    }
    const f = flags.get(name);
    if (!f) return `unknown flag ${name}`;
    if (value === undefined) {
      if (f.bare !== undefined) value = f.bare;
      else if (i + 1 < rest.length) value = rest[++i] ?? "";
      else return `flag ${name} needs a value`;
    }
    const bad = badValue(f, value);
    if (bad) return `${name} ${JSON.stringify(value)}: ${bad}`;
    set.add(f.name);
  }
  return { args, set, dash };
}

const duration = /^[+-]?(0|((\d+(\.\d*)?|\.\d+)(ns|us|µs|ms|s|m|h))+)$/;

function badValue(f: Flag, v: string): string {
  if (isPlaceholder(v)) return "";
  if (f.values && !f.values.includes(v))
    return `takes one of ${f.values.join(", ")}`;
  if (/^u?int(8|16|32|64)?$/.test(f.type) && !/^[+-]?\d+$/.test(v))
    return "takes a whole number";
  if (f.type === "duration" && !duration.test(v))
    return "takes a duration such as 30s or 5m";
  if (
    f.type === "bool" &&
    !/^(1|0|t|f|true|false|TRUE|FALSE|True|False)$/.test(v)
  )
    return "takes true or false";
  return "";
}

function validArg(path: string, cmd: Command, args: string[]): string {
  if (!cmd.validArgs?.length) return "";
  const at = cmd.validArgsAt ?? 0;
  for (const a of at < 0 ? args : args.slice(at, at + 1)) {
    if (!isPlaceholder(a) && !cmd.validArgs.includes(a)) {
      return `${commandName(path)} takes one of ${cmd.validArgs.join(", ")}, not ${JSON.stringify(a)}`;
    }
  }
  return "";
}

// --- command lines

const placeholder = /<[^>]*>|\$\{|\$\(|\$[A-Za-z_]|\{[a-z][a-z-]*\}|\.\.\./;
const allCaps = /^[A-Z][A-Z0-9_]*(\/[A-Z][A-Z0-9_]*)?$/;

/** Whether word stands for a value an example leaves to the reader:
 * <service>, ${name}, $TOKEN, {env}, NAME or "...". */
const isPlaceholder = (word: string) =>
  placeholder.test(word) || allCaps.test(word);

/** Every command line the words offer: each choice of a|b, and each
 * [optional] part present. */
function alternatives(words: string[]): string[][] {
  let lines: string[][] = [[]];
  for (let w of words) {
    if (!isPlaceholder(w)) w = w.replace(/^\[/, "").replace(/\]$/, "");
    const choices =
      !placeholder.test(w) && w.includes("|") ? w.split("|") : [w];
    lines = lines.flatMap((l) => choices.map((c) => [...l, c]));
  }
  return lines;
}

/** Splits a command line like a shell would for examples: on spaces,
 * keeping quoted text, <a placeholder> and $(...) together, and stopping
 * at a pipe, redirect, ; or # comment, or at a colon or comma that ends
 * the command in prose ("dock logs -r N: an earlier release"). A |
 * inside a word (on|off) is kept for alternatives. */
function shellWords(line: string): string[] {
  const words: string[] = [];
  let word = "";
  let quote = "";
  let angle = 0;
  let paren = 0;
  let inWord = false;
  const space = (i: number) =>
    i < 0 || i >= line.length || line[i] === " " || line[i] === "\t";
  const flush = () => {
    if (inWord) words.push(word);
    word = "";
    inWord = false;
  };
  for (let i = 0; i < line.length; i++) {
    const r = line[i] ?? "";
    if (quote) {
      if (r === quote) quote = "";
      else word += r;
    } else if (r === "'" || r === '"') {
      quote = r;
      inWord = true;
    } else if (r === "<" && !space(i + 1)) {
      angle++;
      word += r;
      inWord = true;
    } else if (r === ">" && angle > 0) {
      angle--;
      word += r;
    } else if (r === "(" && (paren > 0 || line[i - 1] === "$")) {
      paren++;
      word += r;
    } else if (r === ")" && paren > 0) {
      paren--;
      word += r;
    } else if (angle > 0 || paren > 0) {
      word += r;
    } else if (r === "|" && !space(i - 1) && !space(i + 1)) {
      word += r;
    } else if (
      "|;><&".includes(r) ||
      (r === "#" && !inWord) ||
      ((r === ":" || r === ",") && space(i + 1))
    ) {
      break;
    } else if (r === " " || r === "\t") {
      flush();
    } else {
      word += r;
      inWord = true;
    }
  }
  flush();
  return words;
}

// --- where commands are printed

/** The human docs: docs/ (not the decisions, which record what was
 * decided at the time, or the roadmap, which names commands to come) and
 * the root's Markdown. */
const markdownFiles = () => [
  "README.md",
  "SECURITY.md",
  "CONTRIBUTING.md",
  "contrib/github-action/README.md",
  ...globSync("docs/**/*.md", { cwd: repo }).filter(
    (f) => !f.startsWith("docs/decisions/") && f !== "docs/roadmap.md",
  ),
];

/** The commands in shell code blocks (a line that starts with dock or
 * $ dock, with \ continuations) and in code spans. */
function markdownCommands(): Printed[] {
  const out: Printed[] = [];
  for (const file of markdownFiles()) {
    let inCode = false;
    let shell = false;
    let start = 0;
    let cont = "";
    readFileSync(join(repo, file), "utf8")
      .split("\n")
      .forEach((text, i) => {
        const line = text.trim();
        if (line.startsWith("```")) {
          inCode = !inCode;
          shell = /^```(sh|bash|shell|console|zsh)?$/.test(line);
          return;
        }
        if (!inCode) {
          for (const m of text
            .replaceAll("\\|", "|")
            .matchAll(/`(dock [^`]+)`/g)) {
            out.push({
              at: `${file}:${i + 1}`,
              line: m[1] ?? "",
              mention: true,
            });
          }
          return;
        }
        if (!shell) return;
        const s = line.replace(/^\$ /, "");
        if (!cont) {
          if (!s.startsWith("dock ") && s !== "dock") return;
          start = i + 1;
        }
        if (s.endsWith("\\")) {
          cont += `${s.slice(0, -1)} `;
          return;
        }
        out.push({ at: `${file}:${start}`, line: cont + s, mention: false });
        cont = "";
      });
  }
  return out;
}

/** The commands' Example lines, at the line of internal/cli that holds
 * each. */
function exampleCommands(): Printed[] {
  const sources = globSync("internal/cli/*.go", { cwd: repo })
    .filter((f) => !f.endsWith("_test.go"))
    .sort()
    .map((f) => ({
      f,
      lines: readFileSync(join(repo, f), "utf8").split("\n"),
    }));
  const where = (example: string) => {
    for (const { f, lines } of sources) {
      const i = lines.findIndex((l) => l.includes(example));
      if (i >= 0) return `${f}:${i + 1}`;
    }
    return "internal/cli";
  };
  return Object.values(spec).flatMap((c) =>
    (c.examples ?? [])
      .filter((e) => e.startsWith("dock ") || e === "dock")
      .map((e) => ({ at: where(e), line: e, mention: false })),
  );
}

/** The UI's string and template literals that start with "dock " (a
 * CliHint's cli, the help topics' Do rows, copied commands). */
function webCommands(): Printed[] {
  const out: Printed[] = [];
  const seen = new Set<string>();
  const files = globSync(["src/**/*.ts", "src/**/*.tsx"], { cwd: web }).filter(
    (f) =>
      !f.includes(".test.") && !f.endsWith(".d.ts") && !f.endsWith(".gen.ts"),
  );
  for (const file of files) {
    const sf = ts.createSourceFile(
      file,
      readFileSync(join(web, file), "utf8"),
      ts.ScriptTarget.Latest,
      true,
      file.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS,
    );
    const visit = (node: ts.Node) => {
      if (isLiteral(node)) {
        const line =
          sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;
        const more = continued(node) ? " <*>" : "";
        for (const text of literalTexts(node, 0)) {
          const s = (text + more).trim().replace(/\s+/g, " ");
          const at = `web/${file}:${line}`;
          if (s.startsWith("dock ") && !seen.has(at + s)) {
            seen.add(at + s);
            out.push({ at, line: s, mention: true });
          }
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }
  return out;
}

type Literal =
  | ts.StringLiteral
  | ts.NoSubstitutionTemplateLiteral
  | ts.TemplateExpression;

const isLiteral = (n: ts.Node): n is Literal =>
  ts.isStringLiteral(n) ||
  ts.isNoSubstitutionTemplateLiteral(n) ||
  ts.isTemplateExpression(n);

/** Whether more is added to the literal: it is the left of a +, or not
 * the last part of a list (a command joined from parts). */
function continued(node: ts.Node): boolean {
  while (
    ts.isConditionalExpression(node.parent) ||
    ts.isParenthesizedExpression(node.parent)
  ) {
    node = node.parent;
  }
  const p = node.parent;
  if (ts.isBinaryExpression(p))
    return p.operatorToken.kind === ts.SyntaxKind.PlusToken && p.left === node;
  if (ts.isArrayLiteralExpression(p))
    return p.elements.indexOf(node as ts.Expression) < p.elements.length - 1;
  return false;
}

/** The most texts one literal expands to. */
const maxTexts = 64;

/** Every text a literal can have (see expressionTexts). */
function literalTexts(node: Literal, depth: number): string[] {
  if (!ts.isTemplateExpression(node)) return [node.text];
  let texts = [node.head.text];
  for (const span of node.templateSpans) {
    const before = texts[0]?.at(-1) ?? " ";
    const after = span.literal.text[0] ?? " ";
    const choices = expressionTexts(span.expression, before, after, depth);
    texts = texts
      .flatMap((t) => choices.map((c) => t + c + span.literal.text))
      .slice(0, maxTexts);
  }
  return texts;
}

const value = ["<x>"];
const anyText = [" <*> "];

/** The texts an interpolated expression can put in a literal:
 * - a literal, or the branches of a ? : , are their texts, and a choice
 *   of only spaces or nothing is a space;
 * - a fallback (a || "x", a ?? "x") is a value or its literals;
 * - a name ending in flag(s) is any words or none (<*>);
 * - another name is what its nearest const or let in the file holds, or
 *   else a value (<x>); a property is a value;
 * - any other expression is a value right after =, a quote, :, / or -,
 *   or right before a letter or digit, and any words elsewhere. */
function expressionTexts(
  e: ts.Expression,
  before: string,
  after: string,
  depth: number,
): string[] {
  while (
    ts.isParenthesizedExpression(e) ||
    ts.isAsExpression(e) ||
    ts.isNonNullExpression(e)
  ) {
    e = e.expression;
  }
  const blank = (texts: string[]) =>
    texts.every((t) => !t.trim()) ? [" "] : texts;
  if (isLiteral(e)) return literalTexts(e, depth);
  if (ts.isConditionalExpression(e)) {
    return blank([
      ...expressionTexts(e.whenTrue, before, after, depth),
      ...expressionTexts(e.whenFalse, before, after, depth),
    ]);
  }
  if (
    ts.isBinaryExpression(e) &&
    (e.operatorToken.kind === ts.SyntaxKind.BarBarToken ||
      e.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken)
  ) {
    const texts = [e.left, e.right]
      .flatMap((x) => expressionTexts(x, before, after, depth))
      .filter((t) => t !== "");
    return texts.length ? texts : value;
  }
  if (ts.isIdentifier(e)) {
    if (/flags?$/i.test(e.text)) return anyText;
    const init = depth < 3 ? declaration(e) : undefined;
    return init ? expressionTexts(init, before, after, depth + 1) : value;
  }
  if (ts.isPropertyAccessExpression(e) || ts.isElementAccessExpression(e)) {
    return /flags?$/i.test(e.getText()) ? anyText : value;
  }
  return "=\"':/-".includes(before) || /[A-Za-z0-9]/.test(after)
    ? value
    : anyText;
}

/** The value of the nearest const or let named like id declared before
 * it in its file. */
function declaration(id: ts.Identifier): ts.Expression | undefined {
  let found: ts.Expression | undefined;
  const visit = (n: ts.Node) => {
    if (n.pos >= id.pos) return;
    if (
      ts.isVariableDeclaration(n) &&
      ts.isIdentifier(n.name) &&
      n.name.text === id.text &&
      n.initializer
    ) {
      found = n.initializer;
    }
    ts.forEachChild(n, visit);
  };
  visit(id.getSourceFile());
  return found;
}
