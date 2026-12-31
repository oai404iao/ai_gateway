import { pretty } from "./samples";
import { useState } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { diffLines } from "diff";
import { apiGet, buildQuery } from "@/api/client";
import { useI18n } from "@/app/i18n";
import { Button } from "@/components/ui/button";
import { formatDateTime } from "@/lib/dates";
import { scripts, type Schema } from "./api";
import { ScriptFailure } from "./fields";

export function Difference({ before, after }: { before: string; after: string }) {
  const { t } = useI18n();
  if (before === after) return <p>{t("No changes")}</p>;
  const lines = diffLines(before, after, { timeout: 100 });
  return (
    <pre className="max-h-72 overflow-auto rounded-md border p-2 font-mono text-xs whitespace-pre-wrap break-all">
      {lines
        ? lines.map((line, i) => (
            <span
              key={i}
              className={
                line.removed
                  ? "text-destructive"
                  : line.added
                    ? "bg-accent font-semibold"
                    : "text-muted-foreground"
              }
            >
              {line.value.replace(/^(?!$)/gm, line.removed ? "− " : line.added ? "+ " : "  ")}
            </span>
          ))
        : `− ${before}\n+ ${after}`}
    </pre>
  );
}

export function Versions({
  script,
  active,
  onActivate,
}: {
  script: Schema["ScriptDetail"];
  active?: Schema["ScriptVersion"];
  onActivate: (version: Schema["ScriptVersion"]) => void;
}) {
  const { t } = useI18n();
  const [selected, setSelected] = useState<Schema["ScriptVersion"]>();
  const query = useInfiniteQuery({
    queryKey: ["console", "scripts", script.id, "versions"],
    initialPageParam: null as string | null,
    queryFn: ({ pageParam, signal }) =>
      apiGet<Schema["ScriptVersionPage"]>(
        `${scripts}/${script.id}/versions${buildQuery({ cursor: pageParam, limit: 10 })}`,
        signal,
      ),
    getNextPageParam: (p) => p.next_cursor,
  });
  const versions = query.data?.pages.flatMap((p) => p.items) ?? [];
  const compare = selected ?? active;
  return (
    <div className="flex flex-col gap-3">
      <ScriptFailure error={query.error} />
      {!query.isLoading && !versions.length && <p>{t("No published versions")}</p>}
      {versions.map((v) => (
        <details key={v.version} className="rounded-md border p-3">
          <summary className="cursor-pointer">
            v{v.version} · {formatDateTime(v.published_at)} · {v.hooks.join(" / ")}{" "}
            {script.active_version === v.version ? t("Active") : ""}
          </summary>
          <p className="my-2 break-all text-xs text-muted-foreground">
            {v.published_by} · {v.digest}
          </p>
          <div className="my-2 flex flex-wrap gap-2">
            <Button size="sm" variant="outline" onClick={() => setSelected(v)}>
              {t("Compare against v{version}", { version: v.version })}
            </Button>
            {v.version !== script.active_version && (
              <Button size="sm" variant="outline" onClick={() => onActivate(v)}>
                {t("Activate v{version}", { version: v.version })}
              </Button>
            )}
          </div>
          {compare && compare.version !== v.version && (
            <>
              <p>
                v{compare.version} → v{v.version}
              </p>
              <Difference before={compare.source} after={v.source} />
            </>
          )}
          <pre className="max-h-64 overflow-auto text-xs">
            {v.source}
            {"\n"}
            {pretty(v.config_schema)}
          </pre>
        </details>
      ))}
      {query.hasNextPage && (
        <Button variant="outline" disabled={query.isFetching} onClick={() => query.fetchNextPage()}>
          {t("Load more")}
        </Button>
      )}
    </div>
  );
}
