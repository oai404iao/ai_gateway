import { parseObject, pretty } from "./samples";
import { useId } from "react";
import { z } from "zod";
import { ApiError } from "@/api/errors";
import { useI18n } from "@/app/i18n";
import { Button } from "@/components/ui/button";
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import type { Schema } from "./api";

export function Choice({
  label,
  value,
  choices,
  onChange,
}: {
  label: string;
  value: string;
  choices: [string, string][];
  onChange: (value: string) => void;
}) {
  const id = useId();
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <Select value={value} onValueChange={onChange} disabled={!choices.length}>
        <SelectTrigger id={id} className="w-full min-w-0">
          <SelectValue className="truncate" />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            {choices.map(([key, text]) => (
              <SelectItem key={key} value={key}>
                {text}
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectContent>
      </Select>
    </Field>
  );
}

export function JsonField({
  label,
  value,
  onChange,
}: {
  label: string;
  value: string;
  onChange: (raw: string) => void;
}) {
  const id = useId();
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <Textarea
        id={id}
        spellCheck={false}
        className="max-h-80 min-h-20 font-mono text-xs"
        value={value}
        onChange={(e) => onChange(e.target.value)}
      />
    </Field>
  );
}

const property = z.object({
  type: z.string(),
  enum: z.array(z.union([z.string(), z.number(), z.boolean()])).optional(),
  default: z.unknown().optional(),
});
const properties = z.record(z.string(), property);
export function Parameters({
  schema,
  raw,
  onChange,
}: {
  schema?: Record<string, unknown>;
  raw: string;
  onChange: (raw: string) => void;
}) {
  const { t } = useI18n();
  const id = useId();
  const fields = Object.entries(properties.safeParse(schema?.properties).data ?? {});
  let config: Record<string, unknown> | undefined;
  const json = <JsonField label={t("Parameters (JSON)")} value={raw} onChange={onChange} />;
  if (!fields.length) return json;
  try {
    config = parseObject(raw);
  } catch {
    config = undefined;
  }
  return (
    <FieldGroup className="gap-3">
      {config &&
        fields.map(([name, spec]) => {
          const value = config[name] ?? spec.default;
          const update = (v: unknown) => onChange(pretty({ ...config, [name]: v }));
          const options = spec.enum ?? (spec.type === "boolean" ? [true, false] : null);
          const number = spec.type === "number" || spec.type === "integer";
          return (
            <div key={name} className="flex items-end gap-2">
              {options ? (
                <Choice
                  label={name}
                  value={JSON.stringify(value) ?? ""}
                  choices={options.map((x) => [JSON.stringify(x), String(x)])}
                  onChange={(v) => update(JSON.parse(v))}
                />
              ) : (
                <Field>
                  <FieldLabel htmlFor={`${id}-${name}`}>{name}</FieldLabel>
                  <Input
                    id={`${id}-${name}`}
                    type={number ? "number" : "text"}
                    step={spec.type === "integer" ? 1 : "any"}
                    value={String(value ?? "")}
                    onChange={(e) =>
                      update(
                        number
                          ? e.target.value === ""
                            ? undefined
                            : e.target.valueAsNumber
                          : e.target.value,
                      )
                    }
                  />
                </Field>
              )}
              <Button type="button" variant="outline" size="sm" onClick={() => update(undefined)}>
                {t("Reset")}
              </Button>
            </div>
          );
        })}
      <details>
        <summary className="cursor-pointer text-xs text-muted-foreground">JSON</summary>
        {json}
      </details>
    </FieldGroup>
  );
}

export function ScriptFailure({
  error,
  jump,
}: {
  error: unknown;
  jump?: (line: number, column: number) => void;
}) {
  const { t } = useI18n();
  if (!error) return null;
  const detail =
    error instanceof ApiError ? (error.details as Schema["ScriptError"] | undefined) : undefined;
  const line = detail?.line;
  return (
    <div role="alert" className="text-sm break-words whitespace-pre-wrap text-destructive">
      {[detail?.stage, detail?.path, error instanceof Error ? error.message : String(error)]
        .filter(Boolean)
        .join(" · ")}
      {line && jump ? (
        <Button type="button" variant="link" onClick={() => jump(line, detail?.column || 1)}>
          {t("Line {line}, column {column}", { line, column: detail?.column || 1 })}
        </Button>
      ) : null}
      {error instanceof ApiError && error.isConflict && (
        <p>{t("Configuration changed. Copy your edits before reloading.")}</p>
      )}
    </div>
  );
}
