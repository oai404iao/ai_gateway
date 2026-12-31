import { useEffect, useEffectEvent, useImperativeHandle, useRef, useState, type Ref } from "react";
import { basicSetup, EditorView } from "codemirror";
import { javascript, javascriptLanguage } from "@codemirror/lang-javascript";
import type { CompletionContext } from "@codemirror/autocomplete";
import { useI18n } from "@/app/i18n";
import { Button } from "@/components/ui/button";
import { Choice, ScriptFailure } from "./fields";

export const defaultScript = `transform({
  configSchema: {
    type: "object",
    properties: {
      effort: { type: "string", enum: ["low", "medium", "high"], default: "high" }
    }
  },
  request(req, ctx) {
    if (ctx.provider !== "codex") return;
    if (req.get("reasoning.effort") == null) {
      req.set("reasoning.effort", ctx.config.effort ?? "high");
    }
  }
});`;
const examples: Record<string, string> = {
  request: defaultScript,
  wire: `transform({
  wire(body, ctx) {
    if (ctx.target !== "chat_completion") return;
    const n = body.get("/temperature");
    if (typeof n === "number" && n > 1) body.set("/temperature", 1);
  }
});`,
  text: `transform({
  replace: { "old.example.org": "docs.example.org" },
  text(chunk, node, ctx) {
    if (node.type === "text") return chunk.replace(/[“”]/g, '"');
  }
});`,
};
const context = [
  "client",
  "source",
  "target",
  "provider",
  "model",
  "upstreamModel",
  "stream",
  "config",
  "state",
];
const paths = [
  "reasoning.effort",
  "temperature",
  "top_p",
  "max_output_tokens",
  "parallel_tool_calls",
];
const methods = ["get", "set", "remove", "getRaw", "setRaw"];
function complete(c: CompletionContext) {
  const path = c.matchBefore(/req\.(?:get|set|remove|setRaw|getRaw)\(["'][\w.]*$/);
  if (path)
    return {
      from: path.from + path.text.search(/["']/) + 1,
      options: paths.map((label) => ({ label })),
    };
  const word = c.matchBefore(/[\w.]+/);
  if (!word && !c.explicit) return null;
  const stage = Array.from(c.state.sliceDoc(0, c.pos).matchAll(/\b(request|wire|text)\s*\(/g)).at(
    -1,
  )?.[1];
  const names = [
    "transform",
    "configSchema",
    "request",
    "wire",
    "replace",
    "text",
    ...context.map((x) => `ctx.${x}`),
  ];
  if (stage === "request") names.push("req.nodes", "req.insert", ...methods.map((x) => `req.${x}`));
  if (stage === "wire") names.push(...methods.map((x) => `body.${x}`));
  if (stage === "text") names.push("chunk", "node.type", "node.index", "node.role");
  return { from: word?.from ?? c.pos, options: names.map((label) => ({ label, boost: 5 })) };
}

export type EditorHandle = { jump: (line: number, column: number) => void };
export function CodeEditor({
  source,
  onChange,
  ref,
}: {
  source: string;
  onChange: (s: string) => void;
  ref: Ref<EditorHandle>;
}) {
  const { t } = useI18n();
  const parent = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const [example, setExample] = useState("request");
  const [error, setError] = useState<unknown>();
  const update = useEffectEvent(onChange);
  const initial = useRef(source);
  useEffect(() => {
    const editor = new EditorView({
      parent: parent.current!,
      doc: initial.current,
      extensions: [
        basicSetup,
        javascript(),
        javascriptLanguage.data.of({ autocomplete: complete }),
        EditorView.contentAttributes.of({ "aria-label": "QuickJS", spellcheck: "false" }),
        EditorView.theme({
          "&": { height: "clamp(18rem,45vh,42rem)" },
          ".cm-scroller": { overflow: "auto" },
          ".cm-content": { caretColor: "var(--foreground)" },
          ".cm-gutters, .cm-tooltip": {
            backgroundColor: "var(--muted)",
            color: "var(--muted-foreground)",
            borderColor: "var(--border)",
          },
          ".cm-activeLine, .cm-activeLineGutter": { backgroundColor: "var(--accent)" },
        }),
        EditorView.updateListener.of((e) => {
          if (e.docChanged) {
            setError(null);
            update(e.state.doc.toString());
          }
        }),
      ],
    });
    view.current = editor;
    return () => {
      editor.destroy();
      view.current = null;
    };
  }, []);
  useEffect(() => {
    const editor = view.current;
    if (editor && editor.state.doc.toString() !== source)
      editor.dispatch({ changes: { from: 0, to: editor.state.doc.length, insert: source } });
  }, [source]);
  useImperativeHandle(ref, () => ({
    jump(line, column) {
      const editor = view.current;
      if (!editor) return;
      const row = editor.state.doc.line(Math.min(editor.state.doc.lines, Math.max(1, line)));
      editor.dispatch({
        selection: { anchor: Math.min(row.to, row.from + Math.max(0, column - 1)) },
        scrollIntoView: true,
      });
      editor.focus();
    },
  }));
  async function format() {
    try {
      const [prettier, babel, estree] = await Promise.all([
        import("prettier/standalone"),
        import("prettier/plugins/babel"),
        import("prettier/plugins/estree"),
      ]);
      const result = await prettier.format(source, { parser: "babel", plugins: [babel, estree] });
      if (view.current?.state.doc.toString() === source) onChange(result);
    } catch (e) {
      setError(e);
    }
  }
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <div className="flex flex-wrap items-end gap-2">
        <div className="min-w-0 grow">
          <Choice
            label={t("Example")}
            value={example}
            choices={[
              ["request", t("Default reasoning effort")],
              ["wire", t("Limit temperature")],
              ["text", t("Replace across chunks")],
            ]}
            onChange={setExample}
          />
        </div>
        <Button variant="outline" onClick={() => onChange(examples[example])}>
          {t("Replace code")}
        </Button>
        <Button variant="outline" onClick={format}>
          {t("Format code")}
        </Button>
      </div>
      <div className="min-w-0 overflow-hidden rounded-md border text-sm" ref={parent} />
      <ScriptFailure error={error} />
      <details>
        <summary className="cursor-pointer text-sm">
          SDK v1 · Ctrl / ⌘ + S · Ctrl / ⌘ + Enter
        </summary>
        <pre className="mt-2 overflow-x-auto text-xs whitespace-pre-wrap">{`request(req, ctx)\nreq.get(path) · req.set(path, value) · req.remove(path)\n${paths.join(" · ")}\nreq.nodes · node.text · req.insert(0, {role: "system", text: "..."})\nwire(body, ctx) · JSON Pointer\nbody.get("/temperature") · body.set("/temperature", 1)\nreplace: {"before": "after"}\ntext(chunk, node, ctx) → string | undefined\nctx: ${context.join(", ")}`}</pre>
      </details>
    </div>
  );
}
