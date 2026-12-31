((host, options, stage) => {
  delete globalThis.__host;
  delete globalThis.__options;
  delete globalThis.__stage;
  delete globalThis.QJS_PROXY_VALUE;
  const { parse, stringify } = JSON;
  const { freeze } = Object;
  const send = (op, path = "", value = "") => {
    if (typeof path !== "string" || typeof value !== "string") throw new TypeError("expected string");
    return host(stringify({ op, path, value }));
  };
  globalThis.console = freeze({ log: (...args) => send("log", "", args.map(String).join(" ")) });
  const encode = value => stringify(value, (_, x) => {
    if (typeof x === "number" && (!Number.isFinite(x) || (Number.isInteger(x) && !Number.isSafeInteger(x))))
      throw new RangeError("unsafe number; use setRaw");
    if (["undefined", "function", "symbol"].includes(typeof x)) throw new TypeError("expected JSON");
    return x;
  });
  let hooks;
  globalThis.transform = declaration => {
    delete globalThis.transform;
    hooks = freeze(declaration);
    return encode({ configSchema: hooks.configSchema ?? {type:"object", properties:{}}, replace: hooks.replace ?? {} });
  };
  const ctx = parse(options);
  freeze(ctx.config);
  ctx.state = {};
  freeze(ctx);
  const view = {
    get(path) { const raw = send("get", path); return raw === "" ? undefined : parse(raw); },
    getRaw(path) { return send("getRaw", path) || undefined; },
    set(path, value) { send("set", path, encode(value)); },
    setRaw(path, raw) { send("setRaw", path, raw); },
    remove(path) { send("remove", path); },
  };
  const request = freeze({
    ...view,
    get nodes() {
      return parse(send("nodes")).map(node => {
        const index = node.ref; delete node.ref;
        if (node.type === "text") Object.defineProperty(node, "text", {
          get: () => parse(send("readText", String(index))),
          set: text => send("writeText", String(index), encode(text)),
        });
        return freeze(node);
      });
    },
    insert(index, node) { send("insert", String(index), encode(node)); },
  });
  freeze(view);
  return input => {
    const {chunk, node} = parse(input);
    const result = stage === "text" ? hooks.text(chunk, freeze(node), ctx) : hooks[stage](stage === "request" ? request : view, ctx);
    if (result != null && typeof result.then === "function") throw new TypeError("asynchronous hooks are not supported");
    if (stage !== "text" || result === undefined) return stringify(chunk);
    if (typeof result !== "string") throw new TypeError("text must return a string or undefined");
    return stringify(result);
  };
})(__host, __options, __stage)
