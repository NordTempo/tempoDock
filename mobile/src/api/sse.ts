/** One Server-Sent Event: its name and its data lines joined. */
export type ServerEvent = { event: string; data: string };

/**
 * Splits a Server-Sent Events byte stream, decoded to text, into events.
 * Feed it chunks as they arrive; it keeps a partial event until its blank
 * line comes, and throws once a pending event passes 1 MiB.
 *
 *   const parse = sseParser();
 *   for (const e of parse(chunk)) handle(e.event, e.data);
 */
export function sseParser(max = 1 << 20) {
  let partial: string[] = [];
  let partialSize = 0;
  let afterCR = false;
  let event = "message";
  let data: string[] = [];
  let size = 0;

  const handle = (line: string, out: ServerEvent[]) => {
    if (size + line.length + 1 > max) throw tooLarge();
    if (line === "") {
      if (data.length) out.push({ event, data: data.join("\n") });
      event = "message";
      data = [];
      size = 0;
      return;
    }
    if (line.startsWith(":")) return;
    const colon = line.indexOf(":");
    const field = colon < 0 ? line : line.slice(0, colon);
    const value = colon < 0 ? "" : line.slice(colon + 1).replace(/^ /, "");
    if (field === "event") event = value;
    else if (field === "data") {
      data.push(value);
      size += value.length + 1;
    }
  };

  return (chunk: string): ServerEvent[] => {
    if (!chunk) return [];
    const out: ServerEvent[] = [];
    // Only the new chunk is scanned; a partial line waits in pieces.
    const skip = afterCR && chunk.startsWith("\n") ? 1 : 0;
    let start = skip;
    afterCR = false;
    for (const end of chunk.slice(skip).matchAll(/\r\n|\r|\n/g)) {
      const at = skip + end.index;
      partial.push(chunk.slice(start, at));
      handle(partial.join(""), out);
      partial = [];
      partialSize = 0;
      start = at + end[0].length;
      afterCR = end[0] === "\r" && start === chunk.length;
    }
    const rest = chunk.slice(start);
    partial.push(rest);
    partialSize += rest.length;
    if (size + partialSize > max) throw tooLarge();
    return out;
  };
}

const tooLarge = () => new Error("event stream: event too large");
