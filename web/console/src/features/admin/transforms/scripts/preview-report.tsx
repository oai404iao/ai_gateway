import { useI18n } from "@/app/i18n";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { routeLabel } from "@/lib/permissions";
import { pretty } from "./samples";
import type { Schema } from "./api";

function Json({ value }: { value: unknown }) {
  return (
    <pre className="max-h-80 overflow-auto rounded-md bg-muted p-3 font-mono text-xs whitespace-pre-wrap break-all">
      {typeof value === "string" ? value : pretty(value)}
    </pre>
  );
}
export function PreviewReport({
  report,
  events,
  names,
}: {
  report: Schema["ScriptPreview"];
  events: Schema["ScriptSample"]["events"];
  names: Map<string, string>;
}) {
  const { t } = useI18n();
  const { changes, bindings, losses, pricing_matches, delivery, continuation } = report;
  const name = (item: Schema["PreviewBinding"]) =>
    `#${item.position + 1} ${item.draft ? t("Draft") : `${names.get(item.script_id ?? "") ?? item.script_id} v${item.version}`}`;
  const running = bindings.filter((b) => b.effective_enabled);
  const order = (hooks: string[]) =>
    running.flatMap((b) => hooks.filter((h) => b.hooks.includes(h)).map((h) => `${name(b)}.${h}`));
  return (
    <div className="flex min-w-0 flex-col gap-3 text-sm break-words">
      <p className="font-medium" role="status">
        {routeLabel(report.operation, report.target_operation)} · {report.provider} /{" "}
        {report.upstream_model}
      </p>
      <details>
        <summary className="cursor-pointer">{t("Execution order")}</summary>
        <p className="my-2 text-xs">
          {[
            ...order(["request"]),
            t("Encode"),
            "DSL",
            ...order(["wire"]),
            "Provider",
            ...order(["replace", "text"]),
          ].join(" → ")}
        </p>
        {bindings
          .filter((b) => !b.enabled || !b.effective_enabled)
          .map((b) => (
            <p key={b.position}>
              {name(b)} · {b.effective_enabled ? t("Enabled for preview only") : t("Disabled")}
            </p>
          ))}
      </details>
      <Tabs defaultValue="request">
        <TabsList className="max-w-full">
          <TabsTrigger value="request">{t("Request")}</TabsTrigger>
          <TabsTrigger value="events">{t("Response")}</TabsTrigger>
          <TabsTrigger value="continuation">{t("Continuation")}</TabsTrigger>
          <TabsTrigger value="logs">{t("Logs")}</TabsTrigger>
        </TabsList>
        <TabsContent value="request" className="flex flex-col gap-3">
          {losses.map((loss, i) => (
            <p key={i} className="text-destructive">
              {loss.path} · {loss.reason}
            </p>
          ))}
          {!changes.length && <p>{t("No changes")}</p>}
          {changes.map((c, i) => (
            <div className="border-l-2 pl-3" key={i}>
              <div className="text-xs font-medium">
                {c.stage} {c.position != null && c.position >= 0 ? `#${c.position + 1}` : ""} ·{" "}
                <code>{c.path}</code>
              </div>
              {"before" in c && (
                <pre className="max-h-36 overflow-auto text-xs whitespace-pre-wrap break-all text-muted-foreground">
                  − {JSON.stringify(c.before)}
                </pre>
              )}
              {"after" in c && (
                <pre className="max-h-36 overflow-auto text-xs whitespace-pre-wrap break-all">
                  + {JSON.stringify(c.after)}
                </pre>
              )}
            </div>
          ))}
          <details>
            <summary className="cursor-pointer">{t("Final upstream fields")}</summary>
            <Json value={report.effective} />
          </details>
          <p className="text-xs text-muted-foreground">
            {t("Multipliers before provider rewrites. No charge.")}
          </p>
          {pricing_matches.map((m, i) => (
            <div key={i}>
              <code>
                {m.path}: {m.present ? JSON.stringify(m.value) : t("Missing")} /{" "}
                {JSON.stringify(m.expected)}
              </code>{" "}
              · {m.matched ? `${t("Matched")} ×${m.multiplier}` : t("Not matched")}
            </div>
          ))}
        </TabsContent>
        <TabsContent value="events">
          {events?.length ? (
            <Tabs defaultValue="text">
              <TabsList variant="line">
                <TabsTrigger value="original">{t("Original")}</TabsTrigger>
                <TabsTrigger value="delivered">{t("Delivered")}</TabsTrigger>
                <TabsTrigger value="text">{t("Combined text")}</TabsTrigger>
              </TabsList>
              <TabsContent value="original">
                <Json value={events} />
              </TabsContent>
              <TabsContent value="delivered">
                <Json value={delivery.events} />
              </TabsContent>
              <TabsContent value="text">
                <Json value={delivery.text} />
              </TabsContent>
            </Tabs>
          ) : (
            t("No sample response")
          )}
        </TabsContent>
        <TabsContent value="continuation">
          <p>
            {continuation.matched ? t("Matched") : t("Not matched")} · {continuation.reason} ·{" "}
            {t("{count} items skipped", { count: continuation.skipped })}
          </p>
          {continuation.suffix && <Json value={continuation.suffix} />}
        </TabsContent>
        <TabsContent value="logs">
          <Json value={report.logs.join("\n") || "—"} />
        </TabsContent>
      </Tabs>
    </div>
  );
}
