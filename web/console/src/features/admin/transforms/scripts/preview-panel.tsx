import { useState, type Ref } from "react";
import { consoleFetch } from "@/api/client";
import { readApiError } from "@/api/errors";
import type { ApiOperation, ChannelCapabilityView } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { Button } from "@/components/ui/button";
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { NavigationLink } from "@/components/shared/navigation-link";
import { apiOperationLabel, GENERATION_OPERATIONS, supportsRoute } from "@/lib/permissions";
import { resourceLabels } from "@/lib/resource-labels";
import { usePageOrigin, withReturnTo } from "@/lib/page-navigation";
import { library, useBindings, useScripts, type Schema } from "./api";
import { Choice, JsonField, Parameters, ScriptFailure } from "./fields";
import { parseEvents, parseObject, parseSampleJson, pretty, sampleRequest } from "./samples";
import { PreviewReport } from "./preview-report";

type Props = {
  target: ChannelCapabilityView;
  source: string;
  script?: Schema["ScriptDetail"];
  schema?: Record<string, unknown>;
  position?: number;
  runRef: Ref<HTMLButtonElement>;
  jump: (line: number, column: number) => void;
};
export function PreviewPanel({ target, source, script, schema, position, runRef, jump }: Props) {
  const { t } = useI18n();
  const origin = usePageOrigin();
  const { id, settings } = target;
  const scripts = useScripts();
  const names = resourceLabels(scripts.data ?? []);
  const bindings = useBindings(id);
  const chain = bindings.data?.data.bindings ?? [];
  const location = script?.bindings.find(
    (b) => b.capability_id === id && (position === undefined || position === b.position),
  );
  const [sample, setSample] = useState({
    client: "",
    stream: false,
    operation: settings.operation,
    model: settings.available_models[0] ?? "",
    request: undefined as string | undefined,
    events: "",
    next: "",
    position: location?.position,
    config: pretty(location?.config ?? {}),
  });
  const [running, setRunning] = useState(false);
  const [error, setError] = useState<unknown>();
  const [last, setLast] = useState<{
    sample: typeof sample;
    input: Schema["ScriptSample"];
    report: Schema["ScriptPreview"];
    version?: number | null;
  }>();
  const patch = (value: Partial<typeof sample>) => {
    setSample({ ...sample, ...value });
    setError(null);
  };
  const request = sample.request ?? sampleRequest(sample.operation, sample.model);
  const gemini = sample.operation === "gemini_generate_content";
  async function run() {
    setRunning(true);
    setError(null);
    setLast(undefined);
    try {
      const input: Schema["ScriptSample"] = {
        source,
        sdk_version: 1,
        capability_id: id,
        upstream_model: sample.model,
        operation: sample.operation,
        stream: gemini ? sample.stream : undefined,
        client: sample.client || undefined,
        position: sample.position,
        config: parseObject(sample.config),
        request: parseObject(request),
        events: parseEvents(sample.events),
        next_request: sample.next.trim() ? parseObject(sample.next) : undefined,
      };
      const response = await consoleFetch("/transforms/script-previews", {
        method: "POST",
        body: input,
      });
      if (!response.ok) throw await readApiError(response);
      const report: Schema["ScriptPreview"] = parseSampleJson(await response.text());
      setLast({ sample, input, report, version: script?.active_version });
    } catch (e) {
      setError(e);
    } finally {
      setRunning(false);
    }
  }
  const current = last?.input.source === source ? last : undefined;
  return (
    <FieldGroup className="gap-3">
      <div className="grid min-w-0 gap-3 sm:grid-cols-2">
        <Choice
          label={t("Source operation")}
          value={sample.operation}
          choices={GENERATION_OPERATIONS.filter((op) => supportsRoute(op, settings.operation)).map(
            (op) => [op, apiOperationLabel(op)],
          )}
          onChange={(v) => patch({ operation: v as ApiOperation })}
        />
        <Choice
          label={t("Upstream model")}
          value={sample.model}
          choices={settings.available_models.map((m) => [m, m])}
          onChange={(model) => patch({ model })}
        />
        <Field>
          <FieldLabel htmlFor="sample-client">{t("Client")} · ctx.client</FieldLabel>
          <Input
            id="sample-client"
            placeholder="other"
            value={sample.client}
            onChange={(e) => patch({ client: e.target.value })}
          />
        </Field>
        <Choice
          label={t("Preview position")}
          value={String(sample.position ?? "append")}
          choices={[
            ["append", t("Append")],
            ...chain.map((b, i): [string, string] => [
              String(i),
              `#${i + 1} ${names.get(b.script_id) ?? b.script_id}`,
            ]),
          ]}
          onChange={(v) =>
            patch({
              position: v === "append" ? undefined : Number(v),
              config: pretty(chain[Number(v)]?.config ?? {}),
            })
          }
        />
      </div>
      <ScriptFailure error={bindings.error} />
      {gemini && (
        <Choice
          label={t("Gemini URL method")}
          value={String(sample.stream)}
          choices={[
            ["false", "generateContent"],
            ["true", "streamGenerateContent?alt=sse"],
          ]}
          onChange={(value) => patch({ stream: value === "true" })}
        />
      )}
      <Parameters
        schema={current?.report.config_schema ?? schema}
        raw={sample.config}
        onChange={(config) => patch({ config })}
      />
      <JsonField
        label={t("Sample request")}
        value={request}
        onChange={(request) => patch({ request })}
      />
      <details>
        <summary className="cursor-pointer text-sm">{t("Response and second turn")}</summary>
        <FieldGroup className="mt-3">
          <JsonField
            label={t("Upstream response (JSON or SSE)")}
            value={sample.events}
            onChange={(events) => patch({ events })}
          />
          <JsonField
            label={t("Next full request")}
            value={sample.next}
            onChange={(next) => patch({ next })}
          />
        </FieldGroup>
      </details>
      <div className="flex flex-wrap gap-2">
        <Button ref={runRef} disabled={running || !sample.model} onClick={run}>
          {running ? t("Running…") : t("Run sample")}
        </Button>
        {script?.active_version && (
          <NavigationLink
            to={withReturnTo(`${library}/bindings/${id}?script=${script.id}`, origin)}
          >
            {t("Manage bindings")}
          </NavigationLink>
        )}
      </div>
      <ScriptFailure error={error} jump={jump} />
      {current?.sample === sample && current.version === script?.active_version && (
        <PreviewReport names={names} report={current.report} events={current.input.events} />
      )}
    </FieldGroup>
  );
}
