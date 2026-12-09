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
  let buffer = "";
  let event = "message";
  let data: string[] = [];
  let size = 0;
  return (chunk: string): ServerEvent[] => {
    buffer += chunk;
    const out: ServerEvent[] = [];
    // A CR at the end may be the first half of a CRLF.
    const held = buffer.endsWith("\r") ? "\r" : "";
    const lines = buffer
      .slice(0, buffer.length - held.length)
      .split(/\r\n|\r|\n/);
    buffer = (lines.pop() ?? "") + held;
    for (const line of lines) {
      if (size + line.length + 1 > max) throw tooLarge();
      if (line === "") {
        if (data.length) out.push({ event, data: data.join("\n") });
        event = "message";
        data = [];
        size = 0;
        continue;
      }
      if (line.startsWith(":")) continue;
      const colon = line.indexOf(":");
      const field = colon < 0 ? line : line.slice(0, colon);
      const value = colon < 0 ? "" : line.slice(colon + 1).replace(/^ /, "");
      if (field === "event") event = value;
      else if (field === "data") {
        data.push(value);
        size += value.length + 1;
      }
    }
    if (size + buffer.length > max) throw tooLarge();
    return out;
  };
}

const tooLarge = () => new Error("event stream: event too large");
