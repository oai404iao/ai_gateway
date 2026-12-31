import { z } from "zod";
import type { ApiOperation } from "@/api/types";
import { translate } from "@/app/i18n";

// getRaw observes the original numeric token, including trailing zeros and exponents.
export function parseSampleJson(raw: string) {
  return JSON.parse(raw, (_key, value, context?: { source?: string }) => {
    if (typeof value !== "number" || context?.source === JSON.stringify(value)) return value;
    if (context?.source && "rawJSON" in JSON && typeof JSON.rawJSON === "function") {
      return JSON.rawJSON(context.source);
    }
    throw new Error(translate("This browser cannot preserve numeric literals in samples."));
  });
}

export function sampleRequest(operation: ApiOperation, model: string) {
  const messages = [{ role: "user", content: "Return the version." }];
  switch (operation) {
    case "responses":
      return pretty({ model, stream: true, store: false, input: messages });
    case "anthropic_messages":
      return pretty({ model, stream: true, max_tokens: 1024, messages });
    case "gemini_generate_content":
      return pretty({ contents: [{ role: "user", parts: [{ text: messages[0].content }] }] });
    default:
      return pretty({ model, stream: true, messages });
  }
}

export function parseEvents(raw: string) {
  if (!raw.trim()) return undefined;
  if (!/^data:/m.test(raw)) {
    const json = parseSampleJson(raw);
    return jsonObject.array().parse(Array.isArray(json) ? json : [json]);
  }
  return raw
    .replace(/\r\n?/g, "\n")
    .split(/\n\n+/)
    .flatMap((block) => {
      const data = block
        .split("\n")
        .filter((line) => line.startsWith("data:"))
        .map((line) => line.slice(5).trimStart())
        .join("\n")
        .trim();
      return data && data !== "[DONE]" ? [parseObject(data)] : [];
    });
}
export const pretty = (value: unknown) => JSON.stringify(value, null, 2);
const jsonObject = z.record(z.string(), z.unknown());
export function parseObject(raw: string) {
  return jsonObject.parse(parseSampleJson(raw));
}
