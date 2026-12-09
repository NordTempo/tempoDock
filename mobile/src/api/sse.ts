/** One Server-Sent Event: its name and its data lines joined. */
export type ServerEvent = { event: string; data: string };

/**
 * Splits a Server-Sent Events byte stream, decoded to text, into events.
 * Feed it chunks as they arrive; it keeps a partial event until its blank
 * line comes.
 *
 *   const parse = sseParser();
 *   for (const e of parse(chunk)) handle(e.event, e.data);
 */
export function sseParser() {
  let buffer = "";
  let event = "message";
  let data: string[] = [];
  return (chunk: string): ServerEvent[] => {
    buffer += chunk;
    const out: ServerEvent[] = [];
    const lines = buffer.split(/\r\n|\r|\n/);
    buffer = lines.pop() ?? "";
    for (const line of lines) {
      if (line === "") {
        if (data.length) out.push({ event, data: data.join("\n") });
        event = "message";
        data = [];
        continue;
      }
      if (line.startsWith(":")) continue;
      const colon = line.indexOf(":");
      const field = colon < 0 ? line : line.slice(0, colon);
      const value = colon < 0 ? "" : line.slice(colon + 1).replace(/^ /, "");
      if (field === "event") event = value;
      else if (field === "data") data.push(value);
    }
    return out;
  };
}
