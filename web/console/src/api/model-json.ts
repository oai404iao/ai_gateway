// Keep the raw token opaque to query-cache structural sharing, including on refetch.
class RuleNumber {
  readonly #raw: unknown;

  constructor(source: string | undefined) {
    if (!source || !("rawJSON" in JSON) || typeof JSON.rawJSON !== "function") {
      throw new Error("This browser cannot preserve numbers in request multipliers.");
    }
    this.#raw = JSON.rawJSON(source);
  }

  toJSON() {
    return this.#raw;
  }
}

export function parseModelJson(text: string) {
  const numbers = new WeakMap<object, Map<string, string | undefined>>();

  function preserveNumbers(value: unknown) {
    if (!value || typeof value !== "object") return;
    for (const child of Object.values(value)) preserveNumbers(child);
    for (const [key, source] of numbers.get(value) ?? []) {
      Reflect.set(value, key, new RuleNumber(source));
    }
  }

  return JSON.parse(text, function (key, value, context?: { source?: string }) {
    if (typeof value === "number" && context?.source !== JSON.stringify(value)) {
      const tokens = numbers.get(this) ?? new Map();
      tokens.set(key, context?.source);
      numbers.set(this, tokens);
    }
    if (key === "request_multipliers" && Array.isArray(value)) preserveNumbers(value);
    return value;
  });
}
